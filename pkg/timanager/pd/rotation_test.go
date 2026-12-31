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

package pd

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	httputil "github.com/pingcap/tidb-operator/v2/pkg/utils/http"
)

func clientIdentity(t *testing.T, serial int64, roots *x509.CertPool) (certificate, privateKey []byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	require.NoError(t, err)
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	require.True(t, roots.AppendCertsFromPEM(crt))
	private, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return crt, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
}

func TestCachedPDClientRotation(t *testing.T) {
	roots := x509.NewCertPool()
	first, key := clientIdentity(t, 1, roots)
	second, newKey := clientIdentity(t, 2, roots)
	other, otherKey := clientIdentity(t, 3, roots)
	var retireFirst atomic.Bool
	seen := make(chan int64, 8)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.TLS.PeerCertificates[0].SerialNumber.Int64()
		_, _ = w.Write([]byte("[]"))
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS12}
	srv.TLS.VerifyConnection = func(cs tls.ConnectionState) error {
		if retireFirst.Load() && cs.PeerCertificates[0].SerialNumber.Int64() == 1 {
			return x509.CertificateInvalidError{Cert: cs.PeerCertificates[0], Reason: x509.Expired}
		}
		return nil
	}
	srv.StartTLS()
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "a"}}
	cluster.Spec.TLSCluster = &v1alpha1.TLSCluster{Enabled: true}
	cluster.Status.PD = srv.URL
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db-cluster-client-secret", Namespace: "a"}, Data: map[string][]byte{"ca.crt": ca, "tls.crt": first, "tls.key": key}}
	isolated := secret.DeepCopy()
	isolated.Namespace = "b"
	isolated.Data["tls.crt"], isolated.Data["tls.key"] = other, otherKey
	c := client.NewFakeClient(secret, isolated)
	events := record.NewFakeRecorder(10)
	newClient := NewUnderlayClientFunc(apicall.WithTLSEvents(c, events))
	cluster.UID = "a"
	pd, err := newClient(cluster)
	require.NoError(t, err)
	cluster.Namespace = "b"
	cluster.UID = "b"
	peer, err := newClient(cluster)
	require.NoError(t, err)
	ctx := t.Context()
	_, err = pd.GetHealth(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, <-seen)

	update := func(crt, k []byte) {
		s := &corev1.Secret{}
		require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(secret), s))
		s.Data["tls.crt"], s.Data["tls.key"] = crt, k
		if k == nil {
			delete(s.Data, "tls.key")
		}
		require.NoError(t, c.Update(ctx, s))
	}
	// Force a new handshake to exercise invalid Secret updates with keep-alive enabled.
	srv.CloseClientConnections()
	for i, bad := range [][]byte{nil, []byte("synthetic-invalid-key"), key} {
		update(second, bad)
		_, err = pd.GetHealth(ctx)
		require.ErrorContains(t, err, "a/db-cluster-client-secret")
		require.ErrorContains(t, err, "tls.crt")
		require.ErrorContains(t, err, "tls.key")
		if bad != nil {
			_, cause := tls.X509KeyPair(second, bad)
			require.Error(t, cause)
			require.ErrorContains(t, err, cause.Error())
		}
		require.NotContains(t, err.Error(), "synthetic-invalid-key")
		select {
		case event := <-events.Events:
			require.Zero(t, i, "duplicate failure event")
			require.Contains(t, event, "Warning "+apicall.TLSFailed)
			require.NotContains(t, event, "synthetic-invalid-key")
		default:
			require.NotZero(t, i, "missing PD connection failure event")
		}
		_, err = peer.GetHealth(ctx)
		require.NoError(t, err)
		require.EqualValues(t, 3, <-seen)
	}
	retireFirst.Store(true)
	update(first, key)
	_, err = pd.GetHealth(ctx)
	require.Error(t, err)
	update(second, newKey)
	_, err = pd.GetHealth(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 2, <-seen)
	require.Len(t, events.Events, 1)
	require.Contains(t, <-events.Events, "Normal "+apicall.TLSRotated)
}

func TestCachedPDClientAutomaticRotation(t *testing.T) {
	old := httputil.MaxTransportLifetime
	httputil.MaxTransportLifetime = 250 * time.Millisecond
	t.Cleanup(func() { httputil.MaxTransportLifetime = old })

	roots := x509.NewCertPool()
	first, key := clientIdentity(t, 1, roots)
	next, nextKey := clientIdentity(t, 2, roots)
	var serial atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serial.Store(r.TLS.PeerCertificates[0].SerialNumber.Int64())
		_, _ = w.Write([]byte("[]"))
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	cluster := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "a", UID: "a"}}
	cluster.Spec.TLSCluster = &v1alpha1.TLSCluster{Enabled: true}
	cluster.Status.PD = srv.URL
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "db-cluster-client-secret", Namespace: "a"},
		Data: map[string][]byte{
			"ca.crt":  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}),
			"tls.crt": first, "tls.key": key,
		},
	}
	c := client.NewFakeClient(secret)
	events := record.NewFakeRecorder(10)
	pd, err := NewUnderlayClientFunc(apicall.WithTLSEvents(c, events))(cluster)
	require.NoError(t, err)
	ctx := t.Context()
	_, err = pd.GetHealth(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, serial.Load())
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(secret), secret))
	secret.Data["tls.crt"], secret.Data["tls.key"] = next, nextKey
	require.NoError(t, c.Update(ctx, secret))

	// Poll faster than the idle timeout. Only pool expiry should replace
	// the live connection while the cached PD client keeps serving requests.
	deadline := time.Now().Add(5 * time.Second)
	for serial.Load() == 1 {
		require.True(t, time.Now().Before(deadline), "PD kept using the original identity")
		time.Sleep(20 * time.Millisecond)
		_, err = pd.GetHealth(ctx)
		require.NoError(t, err)
	}
	require.EqualValues(t, 2, serial.Load())
	require.Len(t, events.Events, 1)
	require.Contains(t, <-events.Events, "Normal "+apicall.TLSRotated)

	// A peer rejecting the renewed identity must still produce a TLS Warning.
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(secret), secret))
	secret.Data["tls.crt"], secret.Data["tls.key"] = clientIdentity(t, 3, x509.NewCertPool())
	require.NoError(t, c.Update(ctx, secret))
	time.Sleep(httputil.MaxTransportLifetime)
	_, err = pd.GetHealth(ctx)
	require.Error(t, err)
	require.Len(t, events.Events, 1)
	require.Contains(t, <-events.Events, "Warning "+apicall.TLSFailed)
}
