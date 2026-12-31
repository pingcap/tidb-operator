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
	"math/rand/v2"
	"net/http"
	"sync"
	"time"
)

const (
	maxTransportLifetime   = 30 * time.Minute
	maxJitter              = maxTransportLifetime / 10
	defaultIdleConnTimeout = 90 * time.Second
)

type rotatingTransport struct {
	mu        sync.Mutex
	current   *http.Transport
	expiresAt time.Time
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
	if base.TLSClientConfig == nil || base.DisableKeepAlives {
		return base
	}
	if base.IdleConnTimeout <= 0 {
		base.IdleConnTimeout = defaultIdleConnTimeout
	}
	return &rotatingTransport{current: base, expiresAt: nextExpiration()}
}

func nextExpiration() time.Time {
	// Stagger reconnects across clients without exceeding the lifetime.
	jitter := rand.N(maxJitter) //nolint:gosec // Jitter does not require cryptographic randomness.
	return time.Now().Add(maxTransportLifetime - jitter)
}

func (t *rotatingTransport) transport() *http.Transport {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !time.Now().Before(t.expiresAt) {
		t.current = t.current.Clone()
		t.expiresAt = nextExpiration()
	}
	return t.current
}

func (t *rotatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.transport().RoundTrip(req)
}
