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
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"
	watchtools "k8s.io/client-go/tools/watch"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/runtime/scope"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/data"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/framework"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/label"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/utils/cert"
	"github.com/pingcap/tidb-operator/v2/tests/e2e/utils/waiter"
)

var _ = ginkgo.Describe("PD client TLS rotation", label.PD, label.FeatureTLS, label.P0, func() {
	const secretName = "operator-client"
	f := framework.New()
	f.Setup()
	f.SetupCluster(data.WithClusterTLSEnabled(), func(c *v1alpha1.Cluster) {
		c.Spec.Security = &v1alpha1.ClusterSecurity{TLS: &v1alpha1.ClusterTLSConfig{
			Client: &v1alpha1.InternalClientTLS{TLSSecret: v1alpha1.TLSSecret{
				CertKeyPair: &v1alpha1.CertKeyPairReference{Name: secretName},
			}},
		}}
	})

	ginkgo.It("keeps polling PD across client certificate renewal and expiry without restarting either side", func(ctx context.Context) {
		ns, cluster := f.Namespace.Name, f.Cluster.Name
		ginkgo.By("Issuing a short-lived operator identity and a replacement from the same CA")
		f.Must(cert.InstallTiDBIssuer(ctx, f.Client, ns, cluster))
		f.Must(cert.InstallTiDBComponentsCertificates(ctx, f.Client, ns, cluster, "pdg", "kvg", "dbg", "fg", "cg", "pg"))
		next := waitForIdentity(ctx, f, cluster+"-cluster-client-secret")
		issuer := waitForIdentity(ctx, f, cluster+"-ca-secret")
		first, expires := issueIdentity(f, issuer, 4*time.Minute)
		// Only the test writes this Secret. The CA stays in the original cert-manager Secret.
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secretName},
			Type:       corev1.SecretTypeTLS,
			Data:       first,
		}
		f.Must(f.Client.Create(ctx, secret))
		pdg := f.MustCreatePD(ctx, data.WithReplicas[scope.PDGroup](1))
		f.WaitForPDGroupReady(ctx, pdg)
		before := runningContainers(ctx, f, pdg)

		// Watch from the pre-update resource version so even a short failure
		// between the Secret update and the watch connection is observable.
		events := &corev1.EventList{}
		f.Must(f.Client.List(ctx, events, client.InNamespace(ns)))
		ginkgo.By(fmt.Sprintf("Replacing the client pair before the original expires at %s", expires))
		secret.Data = next
		f.Must(f.Client.Update(ctx, secret))
		gomega.Expect(time.Now()).To(gomega.BeTemporally("<", expires))

		ginkgo.By("Watching for connection failures and a fresh client identity after expiry")
		f.Must(watchPDRotation(ctx, f, events.ResourceVersion, expires, func() string {
			secret.Data, _ = issueIdentity(f, issuer, time.Hour)
			f.Must(f.Client.Update(ctx, secret))
			block, _ := pem.Decode(secret.Data[corev1.TLSCertKey])
			return fmt.Sprintf("%x", sha256.Sum256(block.Bytes))
		}))
		gomega.Expect(time.Now()).To(gomega.BeTemporally(">", expires))
		f.WaitForPDGroupReady(ctx, pdg)
		gomega.Expect(runningContainers(ctx, f, pdg)).To(gomega.Equal(before), "PD and the operator must not restart")
	})
})

func watchPDRotation(ctx context.Context, f *framework.Framework, rv string, expires time.Time, renew func() string) error {
	ctx, cancel := context.WithTimeout(ctx, waiter.LongTaskTimeout)
	defer cancel()
	lw := &cache.ListWatch{WatchFunc: func(opts metav1.ListOptions) (watch.Interface, error) {
		return f.Client.Watch(ctx, &corev1.EventList{}, client.InNamespace(f.Namespace.Name),
			client.MatchingFields{"involvedObject.uid": string(f.Cluster.UID)}, &client.ListOptions{Raw: &opts})
	}}
	w, err := watchtools.NewRetryWatcher(rv, lw)
	if err != nil {
		return err
	}
	defer w.Stop()
	// A response on a previously established connection cannot prove a new
	// handshake. Publish a distinct identity only after the original expires.
	timer := time.NewTimer(time.Until(expires) + time.Second)
	defer timer.Stop()
	var expected string
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for PD to use the post-expiry certificate: %w", ctx.Err())
		case <-timer.C:
			expected = renew()
		case event, ok := <-w.ResultChan():
			if !ok || event.Type == watch.Error {
				return fmt.Errorf("cluster event watch stopped: %v", event.Object)
			}
			if event.Type != watch.Added && event.Type != watch.Modified {
				continue
			}
			ev, ok := event.Object.(*corev1.Event)
			if !ok || ev.InvolvedObject.UID != f.Cluster.UID {
				continue
			}
			switch ev.Reason {
			case apicall.TLSConnectionFailed:
				return fmt.Errorf("operator connection failed during rotation: %s", ev.Message)
			case apicall.TLSClientCertificateRotated:
				if expected != "" && ev.Annotations[apicall.TLSCertificateAnnotation] == expected {
					return nil
				}
			}
		}
	}
}

func runningContainers(ctx context.Context, f *framework.Framework, pdg *v1alpha1.PDGroup) map[string]string {
	pods, err := apicall.ListPods[scope.PDGroup](ctx, f.Client, pdg)
	f.Must(err)
	gomega.Expect(pods).To(gomega.HaveLen(1))
	operators := &corev1.PodList{}
	f.Must(f.Client.List(ctx, operators, client.InNamespace("tidb-admin"),
		client.MatchingLabels{"app.kubernetes.io/component": "tidb-operator"}))
	gomega.Expect(operators.Items).NotTo(gomega.BeEmpty())
	for i := range operators.Items {
		pods = append(pods, &operators.Items[i])
	}
	ids := map[string]string{}
	for _, pod := range pods {
		gomega.Expect(pod.Status.ContainerStatuses).NotTo(gomega.BeEmpty())
		for _, s := range pod.Status.ContainerStatuses {
			gomega.Expect(s.State.Running).NotTo(gomega.BeNil())
			ids[string(pod.UID)+"/"+s.Name] = s.ContainerID
		}
	}
	return ids
}

func waitForIdentity(ctx context.Context, f *framework.Framework, name string) map[string][]byte {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: f.Namespace.Name, Name: name}}
	f.Must(waiter.WaitForObject(ctx, f.Client, secret, func() error {
		if len(secret.Data[corev1.TLSCertKey]) == 0 || len(secret.Data[corev1.TLSPrivateKeyKey]) == 0 {
			return fmt.Errorf("waiting for certificate and key in %s", name)
		}
		return nil
	}, waiter.ShortTaskTimeout))
	return map[string][]byte{
		corev1.TLSCertKey:       secret.Data[corev1.TLSCertKey],
		corev1.TLSPrivateKeyKey: secret.Data[corev1.TLSPrivateKeyKey],
	}
}

// Sign test leaves locally as cert-manager's minimum certificate
// duration is longer than the test. The issuer belongs to this test namespace.
func issueIdentity(f *framework.Framework, issuer map[string][]byte, lifetime time.Duration) (map[string][]byte, time.Time) {
	ca, err := tls.X509KeyPair(issuer[corev1.TLSCertKey], issuer[corev1.TLSPrivateKeyKey])
	f.Must(err)
	parent, err := x509.ParseCertificate(ca.Certificate[0])
	f.Must(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	f.Must(err)
	now := time.Now().UTC().Truncate(time.Second)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: "TiDB"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(lifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, parent, &key.PublicKey, ca.PrivateKey)
	f.Must(err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	f.Must(err)
	return map[string][]byte{
		corev1.TLSCertKey:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
	}, leaf.NotAfter
}
