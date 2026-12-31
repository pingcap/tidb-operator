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
	"crypto/sha256"
	"encoding/hex"
	"sync"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/lru"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	httputil "github.com/pingcap/tidb-operator/v2/pkg/utils/http"
)

const (
	TLSConnectionFailed         = "TLSConnectionFailed"
	TLSCertificateAnnotation    = "pingcap.com/tls-client-certificate-sha256"
	TLSClientCertificateRotated = "TLSClientCertificateRotated"
)

type tlsEventClient struct {
	client.Client
	recorder  record.EventRecorder
	mu        sync.Mutex
	endpoints *lru.Cache
}

type endpointKey struct {
	uid             types.UID
	component, host string
}

type endpointState struct {
	fingerprint       [sha256.Size]byte
	connected, failed bool
}

// WithTLSEvents shares observations across reconciles, including components
// that create a new HTTP client for every probe. Bound memory for deleted pods.
func WithTLSEvents(c client.Client, recorder record.EventRecorder) client.Client {
	const maxEndpoints = 16384
	return &tlsEventClient{Client: c, recorder: recorder, endpoints: lru.New(maxEndpoints)}
}

// TLSObserver scopes connection and certificate transitions to a Cluster and component.
func TLSObserver(c client.Client, cluster *v1alpha1.Cluster, component string) httputil.TLSObserver {
	events, ok := c.(*tlsEventClient)
	if !ok || cluster == nil || events.recorder == nil {
		return nil
	}
	ref := &v1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: cluster.Name, Namespace: cluster.Namespace, UID: cluster.UID}}
	return func(host string, leaf []byte, err error) {
		key := endpointKey{uid: ref.UID, component: component, host: host}
		events.mu.Lock()
		defer events.mu.Unlock()
		raw, _ := events.endpoints.Get(key)
		state, _ := raw.(endpointState)
		if err != nil {
			// Components can be unreachable during startup. Only report
			// the first loss of an established connection until it recovers.
			if !state.connected || state.failed {
				return
			}
			state.failed = true
			events.recorder.Eventf(ref, corev1.EventTypeWarning, TLSConnectionFailed,
				"%s HTTPS request to %s failed: %v", component, host, err)
		} else {
			state.connected = true
			state.failed = false
			if len(leaf) > 0 {
				fingerprint := sha256.Sum256(leaf)
				if state.fingerprint != [sha256.Size]byte{} && state.fingerprint != fingerprint {
					digest := hex.EncodeToString(fingerprint[:])
					events.recorder.AnnotatedEventf(ref, map[string]string{TLSCertificateAnnotation: digest},
						corev1.EventTypeNormal, TLSClientCertificateRotated,
						"%s HTTPS response from %s with renewed client certificate (SHA-256 %s)", component, host, digest)
				}
				state.fingerprint = fingerprint
			}
		}
		events.endpoints.Add(key, state)
	}
}
