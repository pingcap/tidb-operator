// Copyright 2018 PingCAP, Inc.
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
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/pingcap/tidb-operator/pkg/apis/pingcap/v1alpha1"
	httputil "github.com/pingcap/tidb-operator/pkg/util/http"
	corelisterv1 "k8s.io/client-go/listers/core/v1"
	"k8s.io/klog/v2"
)

type CaptureStatus struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	IsOwner bool   `json:"is_owner"`
}

type captureInfo struct {
	ID            string `json:"id"`
	IsOwner       bool   `json:"is_owner"`
	AdvertiseAddr string `json:"address"`
}

// drainCaptureRequest is request for manual `DrainCapture`
type drainCaptureRequest struct {
	CaptureID string `json:"capture_id"`
}

// TiCDCControlInterface is the interface that knows how to manage ticdc captures
type TiCDCControlInterface interface {
	// GetStatus returns ticdc's status
	GetStatus(tc *v1alpha1.TidbCluster, ordinal int32) (*CaptureStatus, error)
	// DrainCapture resigns ownership if the target capture is the owner
	// (returning retry=true so the caller waits for ownership transfer) and
	// drains its tables in a single pass via the target Pod. It returns 0 with
	// retry=false when no peer capture is ready, or on HTTP 404/401/403, and
	// retries when ownership transfer is in progress, the API is unavailable
	// (503), or multiple ready captures exist while only one is visible.
	DrainCapture(tc *v1alpha1.TidbCluster, ordinal int32) (tableCount int, retry bool, err error)
}

// defaultTiCDCControl is default implementation of TiCDCControlInterface.
type defaultTiCDCControl struct {
	httpClient
	// for unit test only
	testURL   string
	transport http.RoundTripper
}

func (c *defaultTiCDCControl) getClient(tc *v1alpha1.TidbCluster) (*http.Client, error) {
	client, err := c.getHTTPClient(tc)
	if err != nil {
		return nil, err
	}
	if c.transport != nil {
		client.Transport = c.transport
	}
	return client, nil
}

// NewDefaultTiCDCControl returns a defaultTiCDCControl instance
func NewDefaultTiCDCControl(secretLister corelisterv1.SecretLister) *defaultTiCDCControl {
	return &defaultTiCDCControl{httpClient: httpClient{secretLister: secretLister}}
}

func (c *defaultTiCDCControl) GetStatus(tc *v1alpha1.TidbCluster, ordinal int32) (*CaptureStatus, error) {
	httpClient, err := c.getClient(tc)
	if err != nil {
		return nil, err
	}

	baseURL := c.getBaseURL(tc, ordinal)
	url := fmt.Sprintf("%s/status", baseURL)
	body, err := getBodyOK(httpClient, url)
	if err != nil {
		return nil, err
	}

	status := CaptureStatus{}
	err = json.Unmarshal(body, &status)
	return &status, err
}

func (c *defaultTiCDCControl) DrainCapture(tc *v1alpha1.TidbCluster, ordinal int32) (int, bool, error) {
	httpClient, err := c.getClient(tc)
	if err != nil {
		klog.Warningf("ticdc control: drain capture is failed, error: %v", err)
		return 0, false, err
	}

	baseURL := c.getBaseURL(tc, ordinal)
	captures, retry, err := getCaptures(httpClient, baseURL)
	if err != nil {
		klog.Warningf("ticdc control: drain capture is failed, error: %v", err)
		return 0, false, err
	}
	if retry {
		// Let caller retry drain capture.
		return 0, true, nil
	}
	if len(captures) == 0 {
		// An empty list without retry/error denotes a skip case (HTTP 404/401/403).
		return 0, false, nil
	}
	if len(captures) == 1 {
		if expectsMultipleCaptures(tc) {
			klog.Infof("ticdc control: only 1 capture visible in multi-replica cluster %s/%s, retry drain capture", tc.GetNamespace(), tc.GetName())
			return 0, true, nil
		}
		// No way to drain a single node TiCDC cluster, ignore.
		return 0, false, nil
	}

	this, owner := getOrdinalAndOwnerCaptureInfo(tc, ordinal, captures)
	if this == nil {
		addr := getCaptureAdvertiseAddressPrefix(tc, ordinal)
		return 0, false, fmt.Errorf("capture not found, address: %s, captures: %+v", addr, captures)
	}
	if owner == nil {
		return 0, false, fmt.Errorf("owner not found, captures: %+v", captures)
	}

	if owner.ID == this.ID {
		// TiCDC's /api/v1/owner/resign endpoint uses owner-forwarding middleware
		// without an expected owner ID check, so addressing baseURL reduces
		// unnecessary hops yet cannot eliminate the narrow TOCTOU window if
		// ownership changes right before POST arrives; subsequent reconciles
		// self-heal by observing the new owner.
		res, err := httpClient.Post(baseURL+"/api/v1/owner/resign", "", nil)
		if err != nil {
			return 0, false, fmt.Errorf("ticdc resign owner failed, request error: %v", err)
		}
		defer httputil.DeferClose(res.Body)
		if res.StatusCode == http.StatusNotFound {
			klog.Infof("ticdc control: %s does not support resign owner, skip", this.AdvertiseAddr)
			return 0, false, nil
		}
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			klog.Warningf("ticdc control: resign owner returned HTTP %d for %s (TiCDC authentication is enabled and HTTP BasicAuth is not supported by tidb-operator), skip graceful drain", res.StatusCode, this.AdvertiseAddr)
			return 0, false, nil
		}
		if res.StatusCode == http.StatusServiceUnavailable {
			klog.Infof("ticdc control: %s service unavailable resign owner, retry", this.AdvertiseAddr)
			return 0, true, nil
		}
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
			return 0, false, formatHTTPError("ticdc resign owner failed", res.StatusCode, res.Body)
		}
		klog.Infof("ticdc control: %s resign owner accepted, wait for ownership transfer", this.AdvertiseAddr)
		return 0, true, nil
	}

	payload := drainCaptureRequest{
		CaptureID: this.ID,
	}
	payloadBody, err := json.Marshal(payload)
	if err != nil {
		return 0, false, fmt.Errorf("ticdc drain capture failed, marshal request error: %v", err)
	}
	req, err := http.NewRequest("PUT", baseURL+"/api/v1/captures/drain", bytes.NewReader(payloadBody))
	if err != nil {
		return 0, false, fmt.Errorf("ticdc drain capture failed, new request error: %v", err)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, false, fmt.Errorf("ticdc drain capture failed, request error: %v", err)
	}
	defer httputil.DeferClose(res.Body)
	if res.StatusCode == http.StatusNotFound {
		// It is likely the TiCDC does not support the API, ignore.
		klog.Infof("ticdc control: %s does not support drain capture, skip", this.AdvertiseAddr)
		return 0, false, nil
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		klog.Warningf("ticdc control: drain capture returned HTTP %d for %s (TiCDC authentication is enabled and HTTP BasicAuth is not supported by tidb-operator), skip graceful drain", res.StatusCode, this.AdvertiseAddr)
		return 0, false, nil
	}
	if res.StatusCode == http.StatusServiceUnavailable {
		// TiCDC is not ready, retry.
		klog.Infof("ticdc control: %s service unavailable drain capture, retry", this.AdvertiseAddr)
		return 0, true, nil
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return 0, false, formatHTTPError("ticdc drain capture failed", res.StatusCode, res.Body)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, false, fmt.Errorf("ticdc drain capture failed, read response error: %v", err)
	}

	// A missing or null count must not be interpreted as a completed drain.
	var resp struct {
		CurrentTableCount *int `json:"current_table_count"`
	}
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return 0, false, fmt.Errorf("ticdc drain capture failed, invalid response: %v", err)
	}
	if resp.CurrentTableCount == nil || *resp.CurrentTableCount < 0 {
		return 0, false, fmt.Errorf("ticdc drain capture failed, missing or invalid current_table_count")
	}
	return *resp.CurrentTableCount, false, nil
}

func expectsMultipleCaptures(tc *v1alpha1.TidbCluster) bool {
	readyCaptures := 0
	for _, capture := range tc.Status.TiCDC.Captures {
		if capture.Ready && capture.ID != "" {
			readyCaptures++
			if readyCaptures > 1 {
				return true
			}
		}
	}
	return false
}

const maxErrorBodySnippetBytes = 512

func formatHTTPError(op string, statusCode int, body io.Reader) error {
	snippet := ""
	if body != nil {
		if b, err := io.ReadAll(io.LimitReader(body, maxErrorBodySnippetBytes)); err == nil {
			snippet = strings.TrimSpace(string(b))
		}
	}
	if snippet != "" {
		return fmt.Errorf("%s, HTTP status: %d, body: %s", op, statusCode, snippet)
	}
	return fmt.Errorf("%s, HTTP status: %d", op, statusCode)
}

func (c *defaultTiCDCControl) getBaseURL(tc *v1alpha1.TidbCluster, ordinal int32) string {
	if c.testURL != "" {
		return c.testURL
	}

	scheme := tc.Scheme()
	addr := getCaptureAdvertiseAddressPrefix(tc, ordinal)
	return fmt.Sprintf("%s://%s:%d", scheme, addr, v1alpha1.DefaultTiCDCPort)
}

// getCaptureAdvertiseAddressPrefix is the prefix of TiCDC advertiseAddress
// which is composed by ${POD_NAME}.${HEADLESS_SERVICE_NAME}.${NAMESPACE}.svc.${ClusterDomain}:8301
// this function return a string "${POD_NAME}.${HEADLESS_SERVICE_NAME}.${NAMESPACE}"
func getCaptureAdvertiseAddressPrefix(tc *v1alpha1.TidbCluster, ordinal int32) string {
	tcName := tc.GetName()
	ns := tc.GetNamespace()
	hostName := fmt.Sprintf("%s-%d", TiCDCMemberName(tcName), ordinal)

	prefix := fmt.Sprintf("%s.%s.%s", hostName, TiCDCPeerMemberName(tcName), ns)
	if len(tc.Spec.ClusterDomain) > 0 {
		// When setting up TiCDC across multiple Kubernetes clusters,
		// it is important to consider the cluster domain if two CDC pods
		// share the same in-cluster dns name (without cluster domain).
		prefix = fmt.Sprintf("%s.svc.%s", prefix, tc.Spec.ClusterDomain)
	}
	return prefix
}

func getCaptures(httpClient *http.Client, baseURL string) ([]captureInfo, bool, error) {
	res, err := httpClient.Get(baseURL + "/api/v1/captures")
	if err != nil {
		return nil, false, fmt.Errorf("ticdc get captures failed, request error: %v", err)
	}
	defer httputil.DeferClose(res.Body)
	if res.StatusCode == http.StatusNotFound {
		// It is likely the TiCDC does not support the API, ignore.
		return nil, false, nil
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		klog.Warningf("ticdc control: get captures returned HTTP %d from %s (TiCDC authentication is enabled and HTTP BasicAuth is not supported by tidb-operator), skip graceful drain", res.StatusCode, baseURL)
		return nil, false, nil
	}
	if res.StatusCode == http.StatusServiceUnavailable {
		// TiCDC is not ready, retry.
		return nil, true, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, false, formatHTTPError("ticdc get captures failed", res.StatusCode, res.Body)
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, false, fmt.Errorf("ticdc get captures failed, read response error: %v", err)
	}
	var resp []captureInfo
	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, false, fmt.Errorf("ticdc get captures failed, invalid response: %v", err)
	}
	if len(resp) == 0 {
		return nil, true, nil
	}
	for _, capture := range resp {
		if capture.ID == "" || capture.AdvertiseAddr == "" {
			return nil, false, fmt.Errorf("ticdc get captures failed, missing capture ID or address")
		}
	}
	return resp, false, nil
}

func getOrdinalAndOwnerCaptureInfo(
	tc *v1alpha1.TidbCluster, ordinal int32, captures []captureInfo,
) (this, owner *captureInfo) {
	addrPrefix := getCaptureAdvertiseAddressPrefix(tc, ordinal)
	for i := range captures {
		cp := &captures[i]
		if strings.Contains(cp.AdvertiseAddr, addrPrefix) {
			this = cp
		}
		if cp.IsOwner {
			owner = cp
		}
	}
	return
}

// FakeTiCDCControl is a fake implementation of TiCDCControlInterface.
type FakeTiCDCControl struct {
	GetStatusFn    func(tc *v1alpha1.TidbCluster, ordinal int32) (*CaptureStatus, error)
	DrainCaptureFn func(tc *v1alpha1.TidbCluster, ordinal int32) (tableCount int, retry bool, err error)
}

// NewFakeTiCDCControl returns a FakeTiCDCControl instance
func NewFakeTiCDCControl() *FakeTiCDCControl {
	return &FakeTiCDCControl{}
}

func (c *FakeTiCDCControl) GetStatus(tc *v1alpha1.TidbCluster, ordinal int32) (*CaptureStatus, error) {
	if c.GetStatusFn == nil {
		return nil, fmt.Errorf("undefined GetStatus")
	}
	return c.GetStatusFn(tc, ordinal)
}

func (c *FakeTiCDCControl) DrainCapture(tc *v1alpha1.TidbCluster, ordinal int32) (tableCount int, retry bool, err error) {
	if c.DrainCaptureFn == nil {
		return 0, false, fmt.Errorf("undefined DrainCapture")
	}
	return c.DrainCaptureFn(tc, ordinal)
}
