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
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/apicall"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/pdapi/v1"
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

	ginkgo.It("rejects a mismatched key and resumes polling after in-place client certificate renewal", func(ctx context.Context) {
		ns, cluster := f.Namespace.Name, f.Cluster.Name
		ginkgo.By("Issuing two client identities from the same CA")
		f.Must(cert.InstallTiDBIssuer(ctx, f.Client, ns, cluster))
		f.Must(cert.InstallTiDBComponentsCertificates(ctx, f.Client, ns, cluster, "pdg", "kvg", "dbg", "fg", "cg", "pg"))
		f.Must(cert.InstallTiDBCertificates(ctx, f.Client, ns, cluster, "dbg"))
		first := waitForIdentity(ctx, f, cluster+"-cluster-client-secret")
		next := waitForIdentity(ctx, f, "dbg-tidb-client-secret")
		gomega.Expect(bytes.Equal(first[corev1.TLSPrivateKeyKey], next[corev1.TLSPrivateKeyKey])).To(gomega.BeFalse())

		// Keep the operator's copy outside cert-manager reconciliation. The CA
		// and both source identities remain valid throughout the test.
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: secretName},
			Data:       first,
		}
		f.Must(f.Client.Create(ctx, secret))
		pdg := f.MustCreatePD(ctx, data.WithReplicas[scope.PDGroup](1))
		f.WaitForPDGroupReady(ctx, pdg)

		ginkgo.By("Publishing a mismatched pair and restarting only the PD pod to force a new handshake")
		// Restore a working identity before cluster teardown if an assertion fails.
		ginkgo.DeferCleanup(func(ctx context.Context) {
			if ginkgo.CurrentSpecReport().Failed() {
				secret.Data = next
				f.Must(f.Client.Update(ctx, secret))
			}
		})
		secret.Data[corev1.TLSCertKey] = next[corev1.TLSCertKey]
		f.Must(f.Client.Update(ctx, secret))
		pods, err := apicall.ListPods[scope.PDGroup](ctx, f.Client, pdg)
		f.Must(err)
		gomega.Expect(pods).To(gomega.HaveLen(1))
		pod := pods[0]
		oldUID := pod.UID
		f.Must(f.Client.Delete(ctx, pod))
		f.Must(waiter.WaitForObject(ctx, f.Client, pod, func() error {
			if pod.UID == oldUID {
				return fmt.Errorf("waiting for PD pod %s to be replaced", pod.Name)
			}
			return nil
		}, waiter.LongTaskTimeout))
		f.Must(waiter.WaitForPodReadyInNamespace(ctx, f.Client, pod, waiter.LongTaskTimeout))
		replacementUID := pod.UID

		ginkgo.By("Checking that PD serves the original identity but the operator cannot poll it")
		checkPDServing(ctx, f, pod)
		unhealthy := waiter.AssertInstanceCondition[scope.PD](v1alpha1.CondReady, metav1.ConditionFalse,
			waiter.WithConditionReasons(v1alpha1.ReasonInstanceNotHealthy))
		pds, err := apicall.ListInstances[scope.PDGroup](ctx, f.Client, pdg)
		f.Must(err)
		gomega.Expect(pds).To(gomega.HaveLen(1))
		pd := pds[0]
		f.Must(waiter.WaitForObject(ctx, f.Client, pd, func() error { return unhealthy(pd) }, waiter.ShortTaskTimeout))
		// Cover two 30s poll intervals so a transient startup failure cannot
		// make a client still using the original certificate pass the test.
		gomega.Consistently(ctx, func() error {
			if err := f.Client.Get(ctx, client.ObjectKeyFromObject(pd), pd); err != nil {
				return err
			}
			return unhealthy(pd)
		}, 70*time.Second, waiter.Poll).Should(gomega.Succeed())

		ginkgo.By("Publishing the complete replacement pair in the same Secret and waiting for polling to recover")
		secret.Data = next
		f.Must(f.Client.Update(ctx, secret))
		f.WaitForPDGroupReady(ctx, pdg)
		f.Must(f.Client.Get(ctx, client.ObjectKeyFromObject(pod), pod))
		gomega.Expect(pod.UID).To(gomega.Equal(replacementUID), "PD should recover without another restart")
	})
})

func waitForIdentity(ctx context.Context, f *framework.Framework, name string) map[string][]byte {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: f.Namespace.Name, Name: name}}
	f.Must(waiter.WaitForObject(ctx, f.Client, secret, func() error {
		if len(secret.Data[corev1.TLSCertKey]) == 0 || len(secret.Data[corev1.TLSPrivateKeyKey]) == 0 {
			return fmt.Errorf("waiting for client identity in %s", name)
		}
		return nil
	}, waiter.ShortTaskTimeout))
	return map[string][]byte{
		corev1.TLSCertKey:       secret.Data[corev1.TLSCertKey],
		corev1.TLSPrivateKeyKey: secret.Data[corev1.TLSPrivateKeyKey],
	}
}

func checkPDServing(ctx context.Context, f *framework.Framework, pod *corev1.Pod) {
	cluster := f.Cluster.DeepCopy()
	cluster.Spec.Security = nil // Use the original cert-manager Secret for the control request.
	cfg, err := apicall.GetClientTLSConfig(ctx, f.Client, cluster)
	f.Must(err)
	forwardCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ports, err := f.TryPortForwardPod(forwardCtx, pod, []string{fmt.Sprintf(":%d", v1alpha1.DefaultPDPortClient)})
	f.Must(err)
	pc := pdapi.NewPDClient(fmt.Sprintf("https://127.0.0.1:%d", ports[0].Local), pdapi.DefaultTimeout, cfg)
	gomega.Eventually(ctx, func(g gomega.Gomega) {
		health, err := pc.GetHealth(ctx)
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(health.Healths).To(gomega.HaveLen(1))
		g.Expect(health.Healths[0].Health).To(gomega.BeTrue())
	}, waiter.ShortTaskTimeout, waiter.Poll).Should(gomega.Succeed())
}
