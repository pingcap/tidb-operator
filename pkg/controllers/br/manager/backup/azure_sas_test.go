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

package backup

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	br "github.com/pingcap/tidb-operator/api/v2/br/v1alpha1"
	"github.com/pingcap/tidb-operator/api/v2/core/v1alpha1"
	"github.com/pingcap/tidb-operator/v2/pkg/client"
	"github.com/pingcap/tidb-operator/v2/pkg/controllers/br/manager/constants"
)

func TestSnapshotSASJobRotation(t *testing.T) {
	meta := metav1.ObjectMeta{Name: "db", Namespace: "test"}
	cluster := &v1alpha1.Cluster{ObjectMeta: meta}
	pd := &v1alpha1.PDGroup{ObjectMeta: meta}
	kv := &v1alpha1.TiKVGroup{ObjectMeta: meta}
	pd.Spec.Cluster.Name = cluster.Name
	kv.Spec.Cluster.Name = cluster.Name
	kv.Spec.Template.Spec.Version = "v8.5.0"
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "auth", Namespace: "test"}}
	cli := client.NewFakeClient(cluster, pd, kv, secret)
	bm := &backupManager{cli: cli}
	for i, token := range []string{"original-private", "rotated-private"} {
		s := &corev1.Secret{}
		require.NoError(t, cli.Get(t.Context(), client.ObjectKeyFromObject(secret), s))
		s.Data = map[string][]byte{constants.AzureSASKey: []byte(token)}
		require.NoError(t, cli.Update(t.Context(), s))
		backup := &br.Backup{ObjectMeta: meta}
		if i > 0 {
			backup.Name = "new-backup"
		}
		backup.Spec.BR = &br.BRConfig{Cluster: cluster.Name}
		backup.Spec.Azblob = &br.AzblobStorageProvider{Container: "data", StorageAccount: "account", SASTokenSecretName: secret.Name}
		job, _, err := bm.makeBRBackupJob(t.Context(), backup)
		require.NoError(t, err)
		payload, err := json.Marshal([]any{backup, job})
		require.NoError(t, err)
		require.NotContains(t, string(payload), "private")
		pod := job.Spec.Template.Spec
		require.Empty(t, pod.InitContainers[0].Env)
		var ref *corev1.SecretKeySelector
		for _, v := range pod.Containers[0].Env {
			if v.Name == constants.AzureSASEnv {
				ref = v.ValueFrom.SecretKeyRef
			}
		}
		require.NotNil(t, ref)
		require.Nil(t, ref.Optional)
		latest := &corev1.Secret{}
		require.NoError(t, cli.Get(t.Context(), client.ObjectKey{Namespace: job.Namespace, Name: ref.Name}, latest))
		require.Equal(t, token, string(latest.Data[ref.Key]))
	}
}
