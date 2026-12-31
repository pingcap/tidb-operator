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
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/record"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
)

func TestTLSEvents(t *testing.T) {
	events := record.NewFakeRecorder(100)
	c := WithTLSEvents(client.NewFakeClient(), events)
	cluster := &v1alpha1.Cluster{}
	cluster.UID = "cluster"
	failure := errors.New("connection failed")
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
		require.Contains(t, <-events.Events, "Warning "+TLSConnectionFailed+" "+component)
		observe("host", []byte("b"), nil)
		observe("host", []byte("b"), nil)
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "Normal "+TLSClientCertificateRotated+" "+component)
		observe("host", nil, failure)
		observe("another-host", nil, failure)
		require.Len(t, events.Events, 1)
		require.Contains(t, <-events.Events, "Warning "+TLSConnectionFailed)
	}
}
