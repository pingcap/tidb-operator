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
	"crypto/tls"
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

// TLSObserver receives the endpoint, the leaf selected for a new handshake
// (nil on reuse), and the transport error. HTTP status codes do not affect it.
type TLSObserver func(host string, leaf []byte, err error)

type rotatingTransport struct {
	mu        sync.Mutex
	current   *http.Transport
	expiresAt time.Time
	observers []TLSObserver
}

type leafKey struct{}

// NewRotatingTransport bounds how long a TLS connection pool can serve new
// requests. Frequent polling can keep connections alive indefinitely, so an
// idle timeout alone may prevent GetClientCertificate from seeing renewals.
// Old requests finish normally and IdleConnTimeout reclaims the retired pool.
func NewRotatingTransport(base *http.Transport, observers ...TLSObserver) http.RoundTripper {
	if base.TLSClientConfig == nil {
		return base
	}
	var active []TLSObserver
	for _, observe := range observers {
		if observe != nil {
			active = append(active, observe)
		}
	}
	if base.DisableKeepAlives && len(active) == 0 {
		return base
	}
	if base.IdleConnTimeout <= 0 {
		base.IdleConnTimeout = defaultIdleConnTimeout
	}
	if get := base.TLSClientConfig.GetClientCertificate; get != nil && len(active) > 0 {
		base.TLSClientConfig = base.TLSClientConfig.Clone()
		base.TLSClientConfig.GetClientCertificate = func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cert, err := get(info)
			if err == nil && cert != nil && len(cert.Certificate) > 0 {
				// A dial may outlive the request that initiated it. Keep only
				// the public leaf, never the private key, in request state.
				if leaf, ok := info.Context().Value(leafKey{}).(*atomic.Pointer[[]byte]); ok {
					leaf.Store(&cert.Certificate[0])
				}
			}
			return cert, err
		}
	}
	return &rotatingTransport{current: base, expiresAt: nextExpiration(), observers: active}
}

func nextExpiration() time.Time {
	// Stagger reconnects across clients without exceeding the lifetime.
	const jitterDivisor = 10
	jitter := rand.N(max(time.Nanosecond, MaxTransportLifetime/jitterDivisor)) //nolint:gosec // Non-security jitter.
	return time.Now().Add(MaxTransportLifetime - jitter)
}

func (t *rotatingTransport) transport() *http.Transport {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.current.DisableKeepAlives && !time.Now().Before(t.expiresAt) {
		t.current = t.current.Clone()
		t.expiresAt = nextExpiration()
	}
	return t.current
}

func (t *rotatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr := t.transport()
	if len(t.observers) == 0 {
		return tr.RoundTrip(req)
	}
	var leaf atomic.Pointer[[]byte]
	resp, err := tr.RoundTrip(req.WithContext(context.WithValue(req.Context(), leafKey{}, &leaf)))
	if !errors.Is(err, context.Canceled) {
		var der []byte
		if p := leaf.Load(); p != nil && resp != nil {
			der = *p
		}
		for _, observe := range t.observers {
			observe(req.URL.Host, der, err)
		}
	}
	return resp, err
}
