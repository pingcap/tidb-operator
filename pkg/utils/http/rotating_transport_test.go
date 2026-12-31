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
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type testObserver struct {
	rotations atomic.Int32
	failures  atomic.Int32
}

func (o *testObserver) RequestFailed(error) { o.failures.Add(1) }
func (o *testObserver) RotationSucceeded()  { o.rotations.Add(1) }

func TestRotatingTransport(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		for _, status := range []int{http.StatusNoContent, http.StatusInternalServerError} {
			t.Run(proto+"/"+strconv.Itoa(status), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					testRotation(t, proto, status)
				})
			})
		}
	}
}

func testRotation(t *testing.T, proto string, status int) {
	var handshakes, closed atomic.Int32
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	srv.EnableHTTP2 = proto == "HTTP/2.0"
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS12}
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed.Add(1)
		}
	}
	client := srv.Client()
	base := client.Transport.(*http.Transport)
	base.TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		handshakes.Add(1)
		return &srv.TLS.Certificates[0], nil
	}
	observer := &testObserver{}
	client.Transport = NewObservedTransport(base, observer)
	require.Equal(t, defaultIdleConnTimeout, base.IdleConnTimeout)

	poll := func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com", http.NoBody)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, proto, resp.Proto)
		require.Equal(t, status, resp.StatusCode)
		synctest.Wait()
	}

	// Poll frequently enough that the idle timeout alone cannot trigger a handshake.
	poll()
	for range 26 {
		time.Sleep(time.Minute)
		poll()
	}
	require.EqualValues(t, 1, handshakes.Load())
	require.Zero(t, observer.rotations.Load())
	for range 4 {
		time.Sleep(time.Minute)
		poll()
	}
	require.EqualValues(t, 2, handshakes.Load())
	poll()
	require.EqualValues(t, 1, observer.rotations.Load())
	require.Zero(t, observer.failures.Load())
	time.Sleep(defaultIdleConnTimeout + time.Second)
	synctest.Wait()
	require.EqualValues(t, 2, closed.Load())
}

func TestSkipRotation(t *testing.T) {
	for _, base := range []*http.Transport{
		{},
		{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, DisableKeepAlives: true},
	} {
		require.Same(t, base, NewRotatingTransport(base))
	}
}

func TestConcurrentRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
		rt := NewRotatingTransport(base).(*rotatingTransport)
		time.Sleep(MaxTransportLifetime)
		pools := make(chan *http.Transport, 16)
		for range cap(pools) {
			go func() {
				pool, _ := rt.transport()
				pools <- pool
			}()
		}
		synctest.Wait()
		close(pools)
		current := <-pools
		require.NotSame(t, base, current)
		for pool := range pools {
			require.Same(t, current, pool)
		}
	})
}
