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
	"github.com/pingcap/tidb-operator/pkg/util"
	httputil "github.com/pingcap/tidb-operator/pkg/util/http"
	"k8s.io/apimachinery/pkg/util/sets"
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
	// drains its tables in a single owner-discovery pass. It returns 0 with
	// retry=false for true single-node clusters or HTTP 404, and retries when
	// ownership transfer is in progress, the API is unavailable (503), or a
	// multi-replica cluster temporarily reports a single capture.
	DrainCapture(tc *v1alpha1.TidbCluster, ordinal int32) (tableCount int, retry bool, err error)
}

// defaultTiCDCControl is default implementation of TiCDCControlInterface.
type defaultTiCDCControl struct {
	httpClient
	// for unit test only
	testURL string
}

// NewDefaultTiCDCControl returns a defaultTiCDCControl instance
func NewDefaultTiCDCControl(secretLister corelisterv1.SecretLister) *defaultTiCDCControl {
	return &defaultTiCDCControl{httpClient: httpClient{secretLister: secretLister}}
}

func (c *defaultTiCDCControl) GetStatus(tc *v1alpha1.TidbCluster, ordinal int32) (*CaptureStatus, error) {
	httpClient, err := c.getHTTPClient(tc)
	if err != nil {
		return nil, err
	}

	return getStatus(httpClient, c.getBaseURL(tc, ordinal))
}

func getStatus(httpClient *http.Client, baseURL string) (*CaptureStatus, error) {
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
	httpClient, err := c.getHTTPClient(tc)
	if err != nil {
		klog.Warningf("ticdc control: drain capture is failed, error: %v", err)
		return 0, false, err
	}

	baseURL, err := c.getOwnerURL(httpClient, tc, ordinal)
	if err != nil {
		return 0, false, err
	}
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
		// An empty list without retry/error denotes the API 404 case.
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
		targetURL := c.getBaseURL(tc, ordinal)
		if baseURL != targetURL {
			klog.Infof("ticdc control: discovered owner %s differs from target %s, retry drain capture", baseURL, targetURL)
			return 0, true, nil
		}
		// TiCDC's /api/v1/owner/resign endpoint uses owner-forwarding middleware
		// without an expected owner ID check, so addressing targetURL reduces
		// unnecessary hops yet cannot eliminate the narrow TOCTOU window if
		// ownership changes right before POST arrives; subsequent reconciles
		// self-heal by observing the new owner.
		res, err := httpClient.Post(targetURL+"/api/v1/owner/resign", "", nil)
		if err != nil {
			return 0, false, fmt.Errorf("ticdc resign owner failed, request error: %v", err)
		}
		defer httputil.DeferClose(res.Body)
		if res.StatusCode == http.StatusNotFound {
			klog.Infof("ticdc control: %s does not support resign owner, skip", this.AdvertiseAddr)
			return 0, false, nil
		}
		if res.StatusCode == http.StatusServiceUnavailable {
			klog.Infof("ticdc control: %s service unavailable resign owner, retry", this.AdvertiseAddr)
			return 0, true, nil
		}
		if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
			return 0, false, fmt.Errorf("ticdc resign owner failed, HTTP status: %d", res.StatusCode)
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
	if res.StatusCode == http.StatusServiceUnavailable {
		// TiCDC is not ready, retry.
		klog.Infof("ticdc control: %s service unavailable drain capture, retry", this.AdvertiseAddr)
		return 0, true, nil
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return 0, false, fmt.Errorf("ticdc drain capture failed, HTTP status: %d", res.StatusCode)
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
	return tc.TiCDCDeployDesiredReplicas() > 1 || len(tc.Status.TiCDC.Captures) > 1 ||
		(tc.Status.TiCDC.StatefulSet != nil && tc.Status.TiCDC.StatefulSet.Replicas > 1)
}

// getOwnerURL refreshes local status rather than relying on the cached owner
// flag, which can be stale immediately after resign. Queries to /status do not
// require coordinator forwarding. Each reconciliation makes a bounded pass.
func (c *defaultTiCDCControl) getOwnerURL(httpClient *http.Client, tc *v1alpha1.TidbCluster, ordinal int32) (string, error) {
	ordinals := sets.NewInt32(ordinal)
	for podName := range tc.Status.TiCDC.Captures {
		id, err := util.GetOrdinalFromPodName(podName)
		if err != nil {
			return "", err
		}
		ordinals.Insert(id)
	}
	var ownerURL string
	var statusErr error
	for _, id := range ordinals.List() {
		url := c.getBaseURL(tc, id)
		status, err := getStatus(httpClient, url)
		if err != nil {
			statusErr = err
			continue
		}
		if !status.IsOwner || status.ID == "" {
			continue
		}
		if ownerURL != "" && ownerURL != url {
			return "", fmt.Errorf("ticdc owner changed during discovery, retry")
		}
		ownerURL = url
	}
	if ownerURL == "" {
		return "", fmt.Errorf("ticdc owner not found, last status error: %v", statusErr)
	}
	return ownerURL, nil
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
	if res.StatusCode == http.StatusServiceUnavailable {
		// TiCDC is not ready, retry.
		return nil, true, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("ticdc get captures failed, HTTP status: %d", res.StatusCode)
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
