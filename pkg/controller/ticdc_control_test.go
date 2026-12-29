// Copyright 2022 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package controller

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
)

type ticdcRoundTripper func(*http.Request) (*http.Response, error)

func (f ticdcRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newTiCDCResponse(code int, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestTiCDCMaintenanceTargetPodForwarding(t *testing.T) {
	t.Run("single-cluster non-owner drain via target pod", func(t *testing.T) {
		tc := getTidbCluster()
		b := getCaptureAdvertiseAddressPrefix(tc, 0)
		// Stale cached owner on target b must not prevent draining via target pod forwarding.
		tc.Status.TiCDC.Captures = map[string]v1alpha1.TiCDCCapture{
			TiCDCMemberName(tc.Name) + "-0": {ID: "b", Ready: true, IsOwner: true},
			TiCDCMemberName(tc.Name) + "-1": {ID: "a", Ready: true},
		}
		var queries, drains int
		cdc := defaultTiCDCControl{transport: ticdcRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != b {
				t.Fatalf("maintenance request sent to %s, want target pod %s", r.URL.Hostname(), b)
			}
			switch r.URL.Path {
			case "/api/v1/captures":
				queries++
				payload, _ := json.Marshal([]captureInfo{
					{ID: "a", AdvertiseAddr: "unreachable.invalid:8301", IsOwner: true},
					{ID: "b", AdvertiseAddr: b + ":8301"},
				})
				return newTiCDCResponse(http.StatusOK, string(payload)), nil
			case "/api/v1/captures/drain":
				drains++
				var payload drainCaptureRequest
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.CaptureID != "b" {
					t.Errorf("drain must target b: %+v, %v", payload, err)
				}
				return newTiCDCResponse(http.StatusAccepted, `{"current_table_count":0}`), nil
			default:
				t.Errorf("unexpected request %s %s", r.URL.Hostname(), r.URL.Path)
				return newTiCDCResponse(http.StatusNotFound, ""), nil
			}
		})}
		if count, retry, err := cdc.DrainCapture(tc, 0); err != nil || retry || count != 0 {
			t.Fatalf("drain failed: %d, %v, %v", count, retry, err)
		}
		if queries != 1 || drains != 1 {
			t.Fatalf("unexpected maintenance requests: queries=%d drains=%d", queries, drains)
		}
	})

	t.Run("across-k8s non-owner drain via local target pod", func(t *testing.T) {
		tc := getTidbClusterWithClusterDomain("cluster.2")
		tc.Spec.TiCDC = &v1alpha1.TiCDCSpec{Replicas: 1}
		localTarget := getCaptureAdvertiseAddressPrefix(tc, 0)
		remoteOwner := getCaptureAdvertiseAddressPrefix(getTidbClusterWithClusterDomain("cluster.1"), 0)
		// Across-k8s status only tracks local pods; the real owner is in cluster.1.
		tc.Status.TiCDC.Captures = map[string]v1alpha1.TiCDCCapture{
			TiCDCMemberName(tc.Name) + "-0": {ID: "b", Ready: true},
		}
		var queries, drains int
		cdc := defaultTiCDCControl{transport: ticdcRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != localTarget {
				t.Fatalf("request sent to %s, want local target pod %s", r.URL.Hostname(), localTarget)
			}
			switch r.URL.Path {
			case "/api/v1/captures":
				queries++
				payload, _ := json.Marshal([]captureInfo{
					{ID: "remote-a", AdvertiseAddr: remoteOwner + ":8301", IsOwner: true},
					{ID: "b", AdvertiseAddr: localTarget + ":8301"},
				})
				return newTiCDCResponse(http.StatusOK, string(payload)), nil
			case "/api/v1/captures/drain":
				drains++
				var payload drainCaptureRequest
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.CaptureID != "b" {
					t.Errorf("drain must target b: %+v, %v", payload, err)
				}
				return newTiCDCResponse(http.StatusAccepted, `{"current_table_count":2}`), nil
			default:
				t.Errorf("unexpected request %s %s", r.URL.Hostname(), r.URL.Path)
				return newTiCDCResponse(http.StatusNotFound, ""), nil
			}
		})}
		if count, retry, err := cdc.DrainCapture(tc, 0); err != nil || retry || count != 2 {
			t.Fatalf("across-k8s drain failed: count=%d retry=%v err=%v", count, retry, err)
		}
		if queries != 1 || drains != 1 {
			t.Fatalf("unexpected across-k8s requests: queries=%d drains=%d", queries, drains)
		}
	})

	t.Run("owner pod resigns via target pod", func(t *testing.T) {
		tc := getTidbCluster()
		a := getCaptureAdvertiseAddressPrefix(tc, 1)
		b := getCaptureAdvertiseAddressPrefix(tc, 0)
		var queries, resigns int
		cdc := defaultTiCDCControl{transport: ticdcRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != b {
				t.Fatalf("request sent to %s, want target pod %s", r.URL.Hostname(), b)
			}
			switch r.URL.Path {
			case "/api/v1/captures":
				queries++
				payload, _ := json.Marshal([]captureInfo{
					{ID: "a", AdvertiseAddr: a + ":8301"},
					{ID: "b", AdvertiseAddr: b + ":8301", IsOwner: true},
				})
				return newTiCDCResponse(http.StatusOK, string(payload)), nil
			case "/api/v1/owner/resign":
				if r.Method != http.MethodPost {
					t.Errorf("resign method = %s, want POST", r.Method)
				}
				resigns++
				return newTiCDCResponse(http.StatusAccepted, ""), nil
			default:
				t.Errorf("unexpected request %s %s", r.URL.Hostname(), r.URL.Path)
				return newTiCDCResponse(http.StatusNotFound, ""), nil
			}
		})}
		if count, retry, err := cdc.DrainCapture(tc, 0); err != nil || !retry || count != 0 {
			t.Fatalf("expected retry after resign, got count=%d retry=%v err=%v", count, retry, err)
		}
		if queries != 1 || resigns != 1 {
			t.Fatalf("unexpected resign requests: queries=%d resigns=%d", queries, resigns)
		}
	})
}

func TestTiCDCGetCaptures(t *testing.T) {
	longBody := strings.Repeat("a", maxErrorBodySnippetBytes+64)
	cases := []struct {
		name      string
		code      int
		body      string
		wantRetry bool
		wantErr   bool
		wantBody  string
		notBody   string
	}{
		{
			name: "404 skips",
			code: http.StatusNotFound,
		},
		{
			name: "401 skips",
			code: http.StatusUnauthorized,
		},
		{
			name: "403 skips",
			code: http.StatusForbidden,
		},
		{
			name:      "503 retries",
			code:      http.StatusServiceUnavailable,
			wantRetry: true,
		},
		{
			name:    "202 rejected",
			code:    http.StatusAccepted,
			wantErr: true,
		},
		{
			name:     "500 truncates body",
			code:     http.StatusInternalServerError,
			body:     longBody,
			wantErr:  true,
			wantBody: strings.Repeat("a", maxErrorBodySnippetBytes),
			notBody:  longBody,
		},
		{
			name:    "500 with empty list",
			code:    http.StatusInternalServerError,
			body:    `[]`,
			wantErr: true,
		},
		{
			name:    "invalid json",
			code:    http.StatusOK,
			body:    `broken`,
			wantErr: true,
		},
		{
			name:      "empty list retries",
			code:      http.StatusOK,
			body:      `[]`,
			wantRetry: true,
		},
		{
			name:      "null",
			code:      http.StatusOK,
			body:      `null`,
			wantRetry: true,
		},
		{
			name:    "missing capture identity",
			code:    http.StatusOK,
			body:    `[{}]`,
			wantErr: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			client := &http.Client{Transport: ticdcRoundTripper(func(*http.Request) (*http.Response, error) {
				return newTiCDCResponse(c.code, c.body), nil
			})}
			captures, retry, err := getCaptures(client, "http://ticdc.test")
			if (err != nil) != c.wantErr || retry != c.wantRetry || len(captures) != 0 {
				t.Fatalf("got captures=%v retry=%v err=%v, want empty retry=%v wantErr=%v", captures, retry, err, c.wantRetry, c.wantErr)
			}
			if c.wantBody != "" && !strings.Contains(err.Error(), c.wantBody) {
				t.Fatalf("expected snippet in error %q", err.Error())
			}
			if c.notBody != "" && strings.Contains(err.Error(), c.notBody) {
				t.Fatalf("expected body to be truncated in error len=%d", len(err.Error()))
			}
		})
	}
}

func TestTiCDCSingleCaptureSkipsMaintenance(t *testing.T) {
	cases := []struct {
		name      string
		replicas  int32
		captures  map[string]v1alpha1.TiCDCCapture
		wantRetry bool
	}{
		{
			name:     "true single node cluster skips",
			replicas: 1,
		},
		{
			name:     "degraded multi-replica cluster with unready peer skips",
			replicas: 2,
			captures: map[string]v1alpha1.TiCDCCapture{
				"0": {ID: "b", Ready: true, IsOwner: true},
				"1": {ID: "", Ready: false},
			},
		},
		{
			name:     "multi-replica cluster with empty peer ID skips",
			replicas: 2,
			captures: map[string]v1alpha1.TiCDCCapture{
				"0": {ID: "b", Ready: true, IsOwner: true},
				"1": {ID: "", Ready: true},
			},
		},
		{
			name:     "healthy multi-replica scale-in retries",
			replicas: 1,
			captures: map[string]v1alpha1.TiCDCCapture{
				"0": {ID: "b", Ready: true, IsOwner: true},
				"1": {ID: "a", Ready: true},
			},
			wantRetry: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tc := getTidbCluster()
			tc.Spec.TiCDC = &v1alpha1.TiCDCSpec{Replicas: c.replicas}
			if c.captures != nil {
				tc.Status.TiCDC.Captures = make(map[string]v1alpha1.TiCDCCapture, len(c.captures))
				for suffix, capInfo := range c.captures {
					tc.Status.TiCDC.Captures[TiCDCMemberName(tc.Name)+"-"+suffix] = capInfo
				}
			}
			cdc := defaultTiCDCControl{transport: ticdcRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/api/v1/captures" {
					t.Errorf("single capture must not call %s", r.URL.Path)
				}
				payload, _ := json.Marshal([]captureInfo{{ID: "b", AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 0), IsOwner: true}})
				return newTiCDCResponse(http.StatusOK, string(payload)), nil
			})}
			if count, retry, err := cdc.DrainCapture(tc, 0); count != 0 || retry != c.wantRetry || err != nil {
				t.Fatalf("got count=%d retry=%v err=%v, want count=0 retry=%v err=nil", count, retry, err, c.wantRetry)
			}
		})
	}
}

func TestTiCDCDrainInvalidResponse(t *testing.T) {
	for _, tt := range []struct {
		name string
		code int
		body string
	}{
		{"internal error", 500, `{"current_table_count":0}`},
		{"bad request", 400, `{"error":"cannot drain the owner"}`},
		{"invalid json 200", 200, `broken`},
		{"invalid json 202", 202, `broken`},
		{"missing count", 202, `{}`},
		{"null count", 202, `{"current_table_count":null}`},
		{"negative count", 202, `{"current_table_count":-1}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc := getTidbCluster()
			cdc := defaultTiCDCControl{transport: ticdcRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/v1/captures":
					payload, _ := json.Marshal([]captureInfo{
						{ID: "target", AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1)},
						{ID: "owner", AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 0), IsOwner: true},
					})
					return newTiCDCResponse(http.StatusOK, string(payload)), nil
				case "/api/v1/captures/drain":
					return newTiCDCResponse(tt.code, tt.body), nil
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					return newTiCDCResponse(http.StatusNotFound, ""), nil
				}
			})}
			_, retry, err := cdc.DrainCapture(tc, 1)
			if err == nil && !retry {
				t.Fatal("invalid drain response must not report completion")
			}
			if (tt.code == http.StatusInternalServerError || tt.code == http.StatusBadRequest) && !strings.Contains(err.Error(), tt.body) {
				t.Fatalf("expected error body snippet %q in error %q", tt.body, err.Error())
			}
		})
	}
}

func TestTiCDCControllerDrainCapture(t *testing.T) {
	g := NewGomegaWithT(t)
	tc := getTidbCluster()
	addr := func(ordinal int32) string { return getCaptureAdvertiseAddressPrefix(tc, ordinal) }

	noOwner := []captureInfo{
		{ID: "1", AdvertiseAddr: addr(1)},
		{ID: "2", AdvertiseAddr: addr(2)},
	}
	nonOwnerTarget := []captureInfo{
		{ID: "1", AdvertiseAddr: addr(1)},
		{ID: "2", IsOwner: true, AdvertiseAddr: addr(2)},
	}
	ownerTarget := []captureInfo{
		{ID: "1", IsOwner: true, AdvertiseAddr: addr(1)},
		{ID: "2", AdvertiseAddr: addr(2)},
	}

	cases := []struct {
		caseName      string
		captures      []captureInfo
		ordinal       int32
		actionPath    string
		actionMethod  string
		actionCode    int
		actionBody    string
		wantCaptureID string
		expectedCount types.GomegaMatcher
		expectedErr   types.GomegaMatcher
		expectedRetry types.GomegaMatcher
	}{
		{
			caseName:      "2 captures, no self",
			captures:      noOwner,
			ordinal:       3,
			expectedCount: BeZero(),
			expectedErr:   Not(BeNil()),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, no owner",
			captures:      noOwner,
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   Not(BeNil()),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture ok 0 (202)",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusAccepted,
			actionBody:    `{"current_table_count":0}`,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture ok 0 (200)",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusOK,
			actionBody:    `{"current_table_count":0}`,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture ok 1 (202)",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusAccepted,
			actionBody:    `{"current_table_count":1}`,
			wantCaptureID: "1",
			expectedCount: Equal(1),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture 404",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusNotFound,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture 401",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusUnauthorized,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture 403",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusForbidden,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, drain capture 503",
			captures:      nonOwnerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/captures/drain",
			actionCode:    http.StatusServiceUnavailable,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeTrue(),
		},
		{
			caseName:      "2 captures, resign owner 202",
			captures:      ownerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/owner/resign",
			actionMethod:  http.MethodPost,
			actionCode:    http.StatusAccepted,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeTrue(),
		},
		{
			caseName:      "2 captures, resign owner 404",
			captures:      ownerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/owner/resign",
			actionCode:    http.StatusNotFound,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, resign owner 401",
			captures:      ownerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/owner/resign",
			actionCode:    http.StatusUnauthorized,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, resign owner 403",
			captures:      ownerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/owner/resign",
			actionCode:    http.StatusForbidden,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName:      "2 captures, resign owner 503",
			captures:      ownerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/owner/resign",
			actionCode:    http.StatusServiceUnavailable,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeTrue(),
		},
		{
			caseName:      "2 captures, resign owner 500",
			captures:      ownerTarget,
			ordinal:       1,
			actionPath:    "/api/v1/owner/resign",
			actionCode:    http.StatusInternalServerError,
			actionBody:    `{"error":"coordinator unavailable"}`,
			expectedCount: BeZero(),
			expectedErr:   MatchError(ContainSubstring("coordinator unavailable")),
			expectedRetry: BeFalse(),
		},
	}

	for _, c := range cases {
		cdc := defaultTiCDCControl{transport: ticdcRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/v1/captures" {
				payload, err := json.Marshal(c.captures)
				g.Expect(err).Should(BeNil(), c.caseName)
				return newTiCDCResponse(http.StatusOK, string(payload)), nil
			}
			g.Expect(r.URL.Path).To(Equal(c.actionPath), c.caseName)
			if c.actionMethod != "" {
				g.Expect(r.Method).To(Equal(c.actionMethod), c.caseName)
			}
			if c.wantCaptureID != "" {
				var reqPayload drainCaptureRequest
				g.Expect(json.NewDecoder(r.Body).Decode(&reqPayload)).Should(Succeed(), c.caseName)
				g.Expect(reqPayload.CaptureID).Should(Equal(c.wantCaptureID), c.caseName)
			}
			return newTiCDCResponse(c.actionCode, c.actionBody), nil
		})}
		count, retry, err := cdc.DrainCapture(tc, c.ordinal)
		g.Expect(count).Should(c.expectedCount, c.caseName)
		g.Expect(err).Should(c.expectedErr, c.caseName)
		g.Expect(retry).Should(c.expectedRetry, c.caseName)
	}
}
