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

package tikvapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/proto"
)

func TestTiKVClient_GetLeaderCount(t *testing.T) {
	jsonStr := `
# HELP tikv_raftstore_region_count Number of regions collected in region_collector
# TYPE tikv_raftstore_region_count gauge
tikv_raftstore_region_count{type="buckets"} 50
tikv_raftstore_region_count{type="leader"} 20
tikv_raftstore_region_count{type="region"} 50
`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/metrics", r.URL.Path)
		assert.Equal(t, http.MethodGet, r.Method)
		_, err := w.Write([]byte(jsonStr))
		assert.NoError(t, err)
	}))
	defer server.Close()

	client := NewTiKVClient(server.URL, 5*time.Second, nil, false)
	count, err := client.GetLeaderCount()
	require.NoError(t, err)
	assert.Equal(t, 20, count)
}

func TestTiKVClient_GetLeaderCountPartialResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited")
		_, err := protodelim.MarshalTo(w, &dto.MetricFamily{
			Name: proto.String("tikv_raftstore_region_count"),
			Type: dto.MetricType_GAUGE.Enum(),
			Metric: []*dto.Metric{{
				Label: []*dto.LabelPair{{Name: proto.String("type"), Value: proto.String("leader")}},
				Gauge: &dto.Gauge{Value: proto.Float64(0)},
			}},
		})
		assert.NoError(t, err)
		// Start another metric family but truncate its payload. The parsed zero
		// above must not make the caller consider leader eviction complete.
		_, err = w.Write([]byte{10, 1})
		assert.NoError(t, err)
	}))
	defer server.Close()

	client := NewTiKVClient(server.URL, 5*time.Second, nil, false)
	_, err := client.GetLeaderCount()
	require.ErrorContains(t, err, "reading metric family protocol buffer failed")
}

func TestTiKVClient_GetLeaderCountFetchError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, err := w.Write([]byte("boom"))
		assert.NoError(t, err)
	}))
	defer server.Close()

	client := NewTiKVClient(server.URL, 5*time.Second, nil, false)
	count, err := client.GetLeaderCount()
	require.Error(t, err)
	assert.Equal(t, 0, count)
	assert.Contains(t, err.Error(), "fail to fetch metric families")
}

func TestTiKVClient_ReloadConfig(t *testing.T) {
	validSHA := strings.Repeat("a", 64)
	observedSHA := strings.Repeat("b", 64)

	t.Run("rejects invalid expected_sha256", func(t *testing.T) {
		client := NewTiKVClient("http://127.0.0.1:20180", 5*time.Second, nil, false)
		for _, invalid := range []string{
			"",
			"abc",
			strings.Repeat("A", 64),
			strings.Repeat("g", 64),
			strings.Repeat("a", 63),
			strings.Repeat("a", 65),
		} {
			resp, err := client.ReloadConfig(context.Background(), invalid)
			require.Error(t, err)
			assert.Nil(t, resp)
		}
	})

	cases := []struct {
		name           string
		statusCode     int
		body           string
		expectedResult *ReloadConfigResult
		expectedErrIs  error
		checkErr       func(t *testing.T, err error)
	}{
		{
			name:       "200 reloaded",
			statusCode: http.StatusOK,
			body: `{"code":"reloaded","applied_sha256":"` + validSHA + `","changed_fields":["log.level"],` +
				`"overridden_fields":[{"field":"server.addr","source":"command_line"}]}`,
			expectedResult: &ReloadConfigResult{
				Unchanged:     false,
				AppliedSHA256: validSHA,
				ChangedFields: []string{"log.level"},
				OverriddenFields: []OverriddenField{
					{Field: "server.addr", Source: "command_line"},
				},
			},
		},
		{
			name:       "200 unchanged",
			statusCode: http.StatusOK,
			body:       `{"code":"unchanged","applied_sha256":"` + validSHA + `"}`,
			expectedResult: &ReloadConfigResult{
				Unchanged:     true,
				AppliedSHA256: validSHA,
			},
		},
		{
			name:       "200 invalid json",
			statusCode: http.StatusOK,
			body:       `not-json`,
			checkErr: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "decode response")
			},
		},
		{
			name:       "200 mismatched applied_sha256",
			statusCode: http.StatusOK,
			body:       `{"code":"reloaded","applied_sha256":"` + observedSHA + `"}`,
			checkErr: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "mismatched applied_sha256")
			},
		},
		{
			name:       "200 unexpected code",
			statusCode: http.StatusOK,
			body:       `{"code":"unknown"}`,
			checkErr: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "unexpected tikv config reload response")
			},
		},
		{
			name:          "400 invalid_request",
			statusCode:    http.StatusBadRequest,
			body:          `{"code":"invalid_request","reason":"unknown field"}`,
			expectedErrIs: ErrInvalidRequest,
			checkErr: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "unknown field")
			},
		},
		{
			name:          "400 invalid_config",
			statusCode:    http.StatusBadRequest,
			body:          `{"code":"invalid_config","reason":"unknown field foo.bar"}`,
			expectedErrIs: ErrInvalidConfig,
			checkErr: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "unknown field foo.bar")
			},
		},
		{
			name:          "409 restart_required",
			statusCode:    http.StatusConflict,
			body:          `{"code":"restart_required","fields":["server.grpc-concurrency"],"reason":"restart required"}`,
			expectedErrIs: ErrRestartRequired,
			checkErr: func(t *testing.T, err error) {
				var restartErr *RestartRequiredError
				require.ErrorAs(t, err, &restartErr)
				assert.Equal(t, []string{"server.grpc-concurrency"}, restartErr.Fields)
				assert.Equal(t, "restart required", restartErr.Reason)
				assert.Contains(t, err.Error(), "fields=[server.grpc-concurrency]")
			},
		},
		{
			name:          "409 runtime_state_uncertain",
			statusCode:    http.StatusConflict,
			body:          `{"code":"runtime_state_uncertain","reason":"previous apply failed"}`,
			expectedErrIs: ErrRuntimeStateUncertain,
			checkErr: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "previous apply failed")
			},
		},
		{
			name:          "412 config_content_mismatch",
			statusCode:    http.StatusPreconditionFailed,
			body:          `{"code":"config_content_mismatch","expected_sha256":"` + validSHA + `","observed_sha256":"` + observedSHA + `"}`,
			expectedErrIs: ErrConfigContentMismatch,
			checkErr: func(t *testing.T, err error) {
				var mismatchErr *ConfigContentMismatchError
				require.ErrorAs(t, err, &mismatchErr)
				assert.Equal(t, validSHA, mismatchErr.ExpectedSHA256)
				assert.Equal(t, observedSHA, mismatchErr.ObservedSHA256)
				assert.Contains(t, err.Error(), "observed_sha256="+observedSHA)
			},
		},
		{
			name:          "500 config_read_failed",
			statusCode:    http.StatusInternalServerError,
			body:          `{"code":"config_read_failed","reason":"permission denied"}`,
			expectedErrIs: ErrConfigReadFailed,
			checkErr: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "permission denied")
			},
		},
		{
			name:          "500 apply_failed",
			statusCode:    http.StatusInternalServerError,
			body:          `{"code":"apply_failed","reason":"partial apply failure"}`,
			expectedErrIs: ErrApplyFailed,
			checkErr: func(t *testing.T, err error) {
				assert.Contains(t, err.Error(), "partial apply failure")
			},
		},
		{
			name:          "404 plain text unsupported",
			statusCode:    http.StatusNotFound,
			body:          "404 page not found\n",
			expectedErrIs: ErrReloadUnsupported,
		},
		{
			name:          "405 method not allowed unsupported",
			statusCode:    http.StatusMethodNotAllowed,
			body:          "method not allowed\n",
			expectedErrIs: ErrReloadUnsupported,
		},
		{
			name:       "503 unexpected status",
			statusCode: http.StatusServiceUnavailable,
			body:       "service unavailable",
			checkErr: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "unexpected tikv config reload response")
				assert.Contains(t, err.Error(), "service unavailable")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/config/reload", r.URL.Path)
				assert.Equal(t, http.MethodPut, r.Method)
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"))

				rawBody, err := io.ReadAll(r.Body)
				if assert.NoError(t, err) {
					var reqMap map[string]any
					if assert.NoError(t, json.Unmarshal(rawBody, &reqMap)) {
						assert.Equal(t, map[string]any{"expected_sha256": validSHA}, reqMap)
					}
				}

				w.WriteHeader(tc.statusCode)
				_, err = w.Write([]byte(tc.body))
				assert.NoError(t, err)
			}))
			defer server.Close()

			client := NewTiKVClient(server.URL+"/", 5*time.Second, nil, false)
			res, err := client.ReloadConfig(context.Background(), validSHA)
			if tc.expectedErrIs != nil || tc.checkErr != nil {
				require.Error(t, err)
				assert.Nil(t, res)
				if tc.expectedErrIs != nil {
					require.ErrorIs(t, err, tc.expectedErrIs)
				}
				if tc.checkErr != nil {
					tc.checkErr(t, err)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedResult, res)
		})
	}
}
