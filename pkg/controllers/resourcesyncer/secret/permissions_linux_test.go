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

package secret

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
)

func TestNonRootAccess(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires changing child process credentials")
	}
	root, err := os.MkdirTemp("", "sync-access-")
	require.NoError(t, err)
	defer func() { require.NoError(t, os.RemoveAll(root)) }()
	require.NoError(t, os.Chmod(root, 0o711)) //nolint:gosec // Allow test UIDs to traverse the empty parent.
	for _, group := range []int{0, 2000} {
		dir, err := os.MkdirTemp(root, "secrets-")
		require.NoError(t, err)
		r := Reconciler{BaseDirFS: afero.NewBasePathFs(afero.NewOsFs(), dir), SecretGroup: group}
		require.NoError(t, r.ensureDir("."))
		s := &corev1.Secret{Data: map[string][]byte{"key": []byte("value")}}
		s.Name, s.ResourceVersion = "s", "1"
		require.NoError(t, r.syncSecret(t.Context(), s))
		path := filepath.Join(dir, "s", "key")
		for _, p := range []string{dir, filepath.Join(dir, "s"), path, filepath.Join(dir, "s", resourceVersionFile)} {
			require.NoError(t, os.Chown(p, 1000, -1))
		}
		for _, tc := range []struct {
			uid, gid uint32
			allowed  bool
		}{{1000, 2000, true}, {1001, 2000, group != 0}, {1002, 3000, false}} {
			cmd := exec.CommandContext(t.Context(), "cat", path)
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: tc.uid, Gid: tc.gid}}
			data, err := cmd.Output()
			if tc.allowed {
				require.NoError(t, err)
				require.Equal(t, "value", string(data))
			} else {
				require.Error(t, err)
			}
		}
	}
}
