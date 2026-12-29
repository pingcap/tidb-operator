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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"
	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
)

type ticdcRoundTripper func(*http.Request) (*http.Response, error)

func (f ticdcRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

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
			code, body := http.StatusOK, ""
			switch r.URL.Path {
			case "/api/v1/captures":
				queries++
				payload, _ := json.Marshal([]captureInfo{
					{ID: "a", AdvertiseAddr: "unreachable.invalid:8301", IsOwner: true},
					{ID: "b", AdvertiseAddr: b + ":8301"},
				})
				body = string(payload)
			case "/api/v1/captures/drain":
				drains++
				var payload drainCaptureRequest
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.CaptureID != "b" {
					t.Errorf("drain must target b: %+v, %v", payload, err)
				}
				code, body = http.StatusAccepted, `{"current_table_count":0}`
			default:
				t.Errorf("unexpected request %s %s", r.URL.Hostname(), r.URL.Path)
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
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
			code, body := http.StatusOK, ""
			switch r.URL.Path {
			case "/api/v1/captures":
				queries++
				payload, _ := json.Marshal([]captureInfo{
					{ID: "remote-a", AdvertiseAddr: remoteOwner + ":8301", IsOwner: true},
					{ID: "b", AdvertiseAddr: localTarget + ":8301"},
				})
				body = string(payload)
			case "/api/v1/captures/drain":
				drains++
				var payload drainCaptureRequest
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.CaptureID != "b" {
					t.Errorf("drain must target b: %+v, %v", payload, err)
				}
				code, body = http.StatusAccepted, `{"current_table_count":2}`
			default:
				t.Errorf("unexpected request %s %s", r.URL.Hostname(), r.URL.Path)
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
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
			code, body := http.StatusOK, ""
			switch r.URL.Path {
			case "/api/v1/captures":
				queries++
				payload, _ := json.Marshal([]captureInfo{
					{ID: "a", AdvertiseAddr: a + ":8301"},
					{ID: "b", AdvertiseAddr: b + ":8301", IsOwner: true},
				})
				body = string(payload)
			case "/api/v1/owner/resign":
				if r.Method != http.MethodPost {
					t.Errorf("resign method = %s, want POST", r.Method)
				}
				resigns++
				code = http.StatusAccepted
			default:
				t.Errorf("unexpected request %s %s", r.URL.Hostname(), r.URL.Path)
			}
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
		})}
		if count, retry, err := cdc.DrainCapture(tc, 0); err != nil || !retry || count != 0 {
			t.Fatalf("expected retry after resign, got count=%d retry=%v err=%v", count, retry, err)
		}
		if queries != 1 || resigns != 1 {
			t.Fatalf("unexpected resign requests: queries=%d resigns=%d", queries, resigns)
		}
	})
}

func TestTiCDCGetCapturesHTTPStatusHandling(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			}))
			defer svr.Close()
			captures, retry, err := getCaptures(svr.Client(), svr.URL)
			if err != nil || len(captures) != 0 || retry != (code == http.StatusServiceUnavailable) {
				t.Fatalf("unexpected HTTP status handling: %v, %v, %v", captures, retry, err)
			}
		})
	}

	t.Run("non-200 error includes truncated body snippet", func(t *testing.T) {
		longBody := strings.Repeat("a", maxErrorBodySnippetBytes+64)
		svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, longBody)
		}))
		defer svr.Close()
		_, retry, err := getCaptures(svr.Client(), svr.URL)
		if err == nil || retry {
			t.Fatalf("expected error without retry, got retry=%v err=%v", retry, err)
		}
		wantSnippet := strings.Repeat("a", maxErrorBodySnippetBytes)
		if !strings.Contains(err.Error(), wantSnippet) || strings.Contains(err.Error(), longBody) {
			t.Fatalf("expected truncated body snippet of length %d in error, got len=%d err=%q", maxErrorBodySnippetBytes, len(err.Error()), err.Error())
		}
	})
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
			svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/captures":
					json.NewEncoder(w).Encode([]captureInfo{{ID: "b", AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 0), IsOwner: true}})
				default:
					t.Errorf("single capture must not call %s", r.URL.Path)
				}
			}))
			defer svr.Close()
			cdc := defaultTiCDCControl{testURL: svr.URL}
			if count, retry, err := cdc.DrainCapture(tc, 0); count != 0 || retry != c.wantRetry || err != nil {
				t.Fatalf("got count=%d retry=%v err=%v, want count=0 retry=%v err=nil", count, retry, err, c.wantRetry)
			}
		})
	}
}

func TestTiCDCGetCapturesInvalidResponse(t *testing.T) {
	for _, tt := range []struct {
		name string
		code int
		body string
	}{
		{"internal error", 500, `{"error":"no such host"}`},
		{"error with empty list", 500, `[]`},
		{"invalid json", 200, `broken`},
		{"empty list", 200, `[]`},
		{"null", 200, `null`},
		{"missing capture identity", 200, `[{}]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.code)
				fmt.Fprint(w, tt.body)
			}))
			defer svr.Close()
			_, retry, err := getCaptures(svr.Client(), svr.URL)
			if err == nil && !retry {
				t.Fatal("failed capture query must prevent maintenance from proceeding")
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
			svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/captures":
					json.NewEncoder(w).Encode([]captureInfo{
						{ID: "target", AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1)},
						{ID: "owner", AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 0), IsOwner: true},
					})
				case "/api/v1/captures/drain":
					w.WriteHeader(tt.code)
					fmt.Fprint(w, tt.body)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer svr.Close()
			cdc := defaultTiCDCControl{testURL: svr.URL}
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

	cdc := defaultTiCDCControl{}
	tc := getTidbCluster()

	cases := []struct {
		caseName      string
		handlers      map[string]func(http.ResponseWriter, *http.Request)
		ordinal       int32
		expectedCount types.GomegaMatcher
		expectedErr   types.GomegaMatcher
		expectedRetry types.GomegaMatcher
	}{
		{
			caseName: "2 captures, no self",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
			},
			ordinal:       3,
			expectedCount: BeZero(),
			expectedErr:   Not(BeNil()),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, no owner",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   Not(BeNil()),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture ok 0 (202)",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusAccepted)
					fmt.Fprint(w, `{"current_table_count":0}`)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture ok 0 (200)",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, `{"current_table_count":0}`)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture ok 1 (202)",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					body, err := io.ReadAll(req.Body)
					g.Expect(err).Should(BeNil())
					var reqPayload drainCaptureRequest
					err = json.Unmarshal(body, &reqPayload)
					g.Expect(err).Should(BeNil())
					g.Expect(reqPayload.CaptureID).Should(Equal("1"))

					w.WriteHeader(http.StatusAccepted)
					fmt.Fprint(w, `{"current_table_count":1}`)
				},
			},
			ordinal:       1,
			expectedCount: Equal(1),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture 404",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture 401",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture 403",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusForbidden)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, drain capture 503",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/captures/drain": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeTrue(),
		},
		{
			caseName: "2 captures, resign owner 202",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/owner/resign": func(w http.ResponseWriter, req *http.Request) {
					g.Expect(req.Method).To(Equal(http.MethodPost))
					w.WriteHeader(http.StatusAccepted)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeTrue(),
		},
		{
			caseName: "2 captures, resign owner 404",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/owner/resign": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, resign owner 401",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/owner/resign": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusUnauthorized)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, resign owner 403",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/owner/resign": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusForbidden)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeFalse(),
		},
		{
			caseName: "2 captures, resign owner 503",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/owner/resign": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   BeNil(),
			expectedRetry: BeTrue(),
		},
		{
			caseName: "2 captures, resign owner 500",
			handlers: map[string]func(http.ResponseWriter, *http.Request){
				"/api/v1/captures": func(w http.ResponseWriter, req *http.Request) {
					cp := []captureInfo{{
						ID:            "1",
						IsOwner:       true,
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 1),
					}, {
						ID:            "2",
						AdvertiseAddr: getCaptureAdvertiseAddressPrefix(tc, 2),
					}}
					payload, err := json.Marshal(cp)
					g.Expect(err).Should(BeNil())
					fmt.Fprint(w, string(payload))
				},
				"/api/v1/owner/resign": func(w http.ResponseWriter, req *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"error":"coordinator unavailable"}`)
				},
			},
			ordinal:       1,
			expectedCount: BeZero(),
			expectedErr:   MatchError(ContainSubstring("coordinator unavailable")),
			expectedRetry: BeFalse(),
		},
	}

	for _, c := range cases {
		mux := http.NewServeMux()
		svr := httptest.NewServer(mux)
		for p, h := range c.handlers {
			mux.HandleFunc(p, h)
		}
		cdc.testURL = svr.URL
		count, retry, err := cdc.DrainCapture(tc, c.ordinal)
		g.Expect(count).Should(c.expectedCount, c.caseName)
		g.Expect(err).Should(c.expectedErr, c.caseName)
		g.Expect(retry).Should(c.expectedRetry, c.caseName)
		svr.Close()
	}
}
