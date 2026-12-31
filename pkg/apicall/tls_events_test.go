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

package apicall

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/record"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	tidbapi "github.com/pingcap/tidb-operator/v2/pkg/tidbapi/v1"
)

func TestTLSEvents(t *testing.T) {
	events := record.NewFakeRecorder(100)
	c := WithTLSEvents(client.NewFakeClient(), events)
	cluster := &v1alpha1.Cluster{}
	cluster.UID = "cluster"
	failure := tls.RecordHeaderError{Msg: "bad record"}
	for _, component := range []string{"PD", "TiKV", "TiFlash", "TSO", "ResourceManager", "TiCDC", "TiDB", "TiProxy", "DM-Master", "DM-Worker"} {
		observe := TLSObserver(c, cluster, component)
		observe("host", nil, failure)
		for range 10 {
			TLSObserver(c, cluster, component)("host", []byte("a"), nil)
			observe("host", nil, nil)
		}
		require.Empty(t, events.Events)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { observe("host", nil, failure) })
		}
		wg.Wait()
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "Warning "+TLSFailed+" "+component)
		observe("host", []byte("b"), nil)
		observe("host", []byte("b"), nil)
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "Normal "+TLSRotated+" "+component)
		observe("host", nil, failure)
		observe("another-host", nil, failure)
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "Warning "+TLSFailed)
	}
}

func TestTLSRestart(t *testing.T) {
	events := record.NewFakeRecorder(10)
	c := WithTLSEvents(client.NewFakeClient(), events)
	observe := TLSObserver(c, &v1alpha1.Cluster{}, "TiDB")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	cfg := srv.Client().Transport.(*http.Transport).TLSClientConfig
	db := tidbapi.NewTiDBClient(srv.URL, 5*time.Second, cfg, observe)
	_, err := db.GetHealth(t.Context())
	require.NoError(t, err)
	srv.Close()
	_, err = db.GetHealth(t.Context())
	require.Error(t, err)
	host := srv.Listener.Addr().String()
	observe(host, nil, io.EOF)
	observe(host, nil, &net.OpError{Op: "read", Err: syscall.ECONNRESET})
	require.Empty(t, events.Events)
	observe(host, nil, &tls.CertificateVerificationError{Err: tls.RecordHeaderError{Msg: "invalid certificate"}})
	require.Len(t, events.Events, 1)
	require.Contains(t, <-events.Events, "Warning "+TLSFailed)
}
