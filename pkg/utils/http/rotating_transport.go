// Copyright 2024 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httputil

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// MaxTransportLifetime is configured at startup, before creating any clients.
var MaxTransportLifetime = 30 * time.Minute

const defaultIdleConnTimeout = 90 * time.Second

// RotationObserver receives failures after initial connectivity and the first 2xx
// response from each replacement pool. Callbacks may run concurrently.
type RotationObserver interface {
	RequestFailed(error)
	RotationSucceeded()
}

type rotatingTransport struct {
	mu        sync.Mutex
	current   *http.Transport
	expiresAt time.Time
	pending   *sync.Once
	observer  RotationObserver
	connected atomic.Bool
}

// NewRotatingTransport bounds how long a TLS connection pool can serve new
// requests. GetClientCertificate only runs during a handshake. Frequent polling
// can keep a connection busy indefinitely, so an idle timeout alone may leave
// a cached client using its old certificate after the Secret has changed.
//
// The first request after expiry gets a fresh pool. Requests already assigned
// to the old pool can finish, then IdleConnTimeout reclaims idle connections
// for both HTTP/1.1 and HTTP/2 without a background rotation loop.
func NewRotatingTransport(base *http.Transport) http.RoundTripper {
	return NewObservedTransport(base, nil)
}

// NewObservedTransport adds optional reporting to NewRotatingTransport.
func NewObservedTransport(base *http.Transport, observer RotationObserver) http.RoundTripper {
	if base.TLSClientConfig == nil || base.DisableKeepAlives {
		return base
	}
	if base.IdleConnTimeout <= 0 {
		base.IdleConnTimeout = defaultIdleConnTimeout
	}
	return &rotatingTransport{current: base, expiresAt: nextExpiration(), observer: observer}
}

func nextExpiration() time.Time {
	// Stagger reconnects across clients without exceeding the lifetime.
	const jitterDivisor = 10
	jitter := rand.N(max(time.Nanosecond, MaxTransportLifetime/jitterDivisor)) //nolint:gosec // Non-security jitter.
	return time.Now().Add(MaxTransportLifetime - jitter)
}

func (t *rotatingTransport) transport() (*http.Transport, *sync.Once) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !time.Now().Before(t.expiresAt) {
		t.current = t.current.Clone()
		t.expiresAt = nextExpiration()
		t.pending = &sync.Once{}
	}
	return t.current, t.pending
}

func (t *rotatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr, pending := t.transport()
	resp, err := tr.RoundTrip(req)
	if t.observer != nil {
		switch {
		// A service can still be starting when the client is registered. Report
		// connection loss only after a response has established connectivity.
		case err != nil && t.connected.Load() && !errors.Is(err, context.Canceled):
			t.observer.RequestFailed(err)
		case resp != nil:
			t.connected.Store(true)
			if pending != nil && resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
				pending.Do(t.observer.RotationSucceeded)
			}
		}
	}
	return resp, err
}
