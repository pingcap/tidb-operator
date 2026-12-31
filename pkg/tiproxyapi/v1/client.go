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

package tiproxyapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/prometheus/common/expfmt"

	httputil "github.com/pingcap/tidb-operator/v2/pkg/utils/http"
)

const (
	healthPath                   = "api/debug/health"
	configPath                   = "api/admin/config/"
	metricsPath                  = "metrics/"
	tiproxyConnectionsMetricName = "tiproxy_server_connections"
)

type healthOverrideRequest struct {
	Healthy bool   `json:"healthy"`
	Reason  string `json:"reason"`
}

// TiProxyClient is the interface that knows how to control tiproxy clusters.
type TiProxyClient interface {
	// IsHealthy reports whether the health endpoint returns a successful status.
	// 404 and 405 mean this build has no health override API.
	IsHealthy(ctx context.Context) (bool, error)
	// MarkUnhealthy makes the TiProxy health endpoint report unhealthy.
	MarkUnhealthy(ctx context.Context) error
	// ConnectionCount returns the current number of TiProxy SQL client connections.
	ConnectionCount(ctx context.Context) (float64, error)
	// ClearHealthOverride clears the operator health override via DELETE.
	ClearHealthOverride(ctx context.Context) error
	// SetLabels sets the labels for TiProxy.
	SetLabels(ctx context.Context, labels map[string]string) error
}

// tiproxyClient is the default implementation of TiProxyClient.
type tiproxyClient struct {
	url        string
	httpClient *http.Client
}

// NewTiProxyClient returns a new TiProxyClient.
func NewTiProxyClient(addr string, timeout time.Duration, tlsConfig *tls.Config, observers ...httputil.TLSObserver) TiProxyClient {
	var disableKeepalive bool
	if tlsConfig != nil {
		disableKeepalive = true
	}
	scheme := "http://"
	if tlsConfig != nil {
		scheme = "https://"
	}
	return &tiproxyClient{
		url: scheme + addr,
		httpClient: &http.Client{
			CheckRedirect: httputil.RejectRedirect,
			Timeout:       timeout,
			Transport: httputil.NewRotatingTransport(&http.Transport{
				TLSClientConfig:       tlsConfig,
				DisableKeepAlives:     disableKeepalive,
				ResponseHeaderTimeout: 10 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				DialContext: (&net.Dialer{
					Timeout: 10 * time.Second,
				}).DialContext,
			}, observers...),
		},
	}
}

func (c *tiproxyClient) IsHealthy(ctx context.Context) (bool, error) {
	apiURL := fmt.Sprintf("%s/%s", c.url, healthPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return false, err
	}

	//nolint:bodyclose,gosec // bodyclose: has been handled; gosec: URL is constructed from trusted internal config
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer httputil.DeferClose(resp.Body)

	// 404/405 mean the health override API is absent. Other 4xx/5xx statuses are an
	// unhealthy instance, not a missing API: the caller still has to drain it.
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return false, httputil.Errorf(resp.StatusCode, "health override API unsupported")
	}
	// NOTE: we don't check the response body here.
	return resp.StatusCode < http.StatusBadRequest, nil
}

func (c *tiproxyClient) MarkUnhealthy(ctx context.Context) error {
	body := healthOverrideRequest{
		Healthy: false,
		Reason:  "graceful-shutdown",
	}
	var buffer bytes.Buffer
	if err := json.NewEncoder(&buffer).Encode(body); err != nil {
		return fmt.Errorf("encode health override request failed: %w", err)
	}

	apiURL := fmt.Sprintf("%s/%s", c.url, healthPath)
	_, err := httputil.PutBodyOK(ctx, c.httpClient, apiURL, &buffer)
	return err
}

func (c *tiproxyClient) ConnectionCount(ctx context.Context) (float64, error) {
	apiURL := fmt.Sprintf("%s/%s", c.url, metricsPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, http.NoBody)
	if err != nil {
		return 0, err
	}

	//nolint:bodyclose,gosec // bodyclose: has been handled; gosec: URL is constructed from trusted internal config
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer httputil.DeferClose(resp.Body)

	if resp.StatusCode >= http.StatusBadRequest {
		return 0, fmt.Errorf("get TiProxy metrics failed: status %d", resp.StatusCode)
	}

	return parseConnectionCount(resp.Body)
}

func parseConnectionCount(metrics io.Reader) (float64, error) {
	parser := expfmt.TextParser{}
	metricFamilies, err := parser.TextToMetricFamilies(metrics)
	if err != nil {
		return 0, fmt.Errorf("parse TiProxy metrics failed: %w", err)
	}

	mf, ok := metricFamilies[tiproxyConnectionsMetricName]
	if !ok {
		return 0, fmt.Errorf("metric %s not found", tiproxyConnectionsMetricName)
	}

	var count float64
	var found bool
	for _, metric := range mf.GetMetric() {
		if metric.Gauge == nil {
			continue
		}
		count += metric.Gauge.GetValue()
		found = true
	}
	if !found {
		return 0, fmt.Errorf("metric %s has no gauge value", tiproxyConnectionsMetricName)
	}

	return count, nil
}

func (c *tiproxyClient) ClearHealthOverride(ctx context.Context) error {
	apiURL := fmt.Sprintf("%s/%s", c.url, healthPath)
	_, err := httputil.DeleteBodyOK(ctx, c.httpClient, apiURL)
	return err
}

func (c *tiproxyClient) SetLabels(ctx context.Context, labels map[string]string) error {
	type labelConfig struct {
		Labels map[string]string `toml:"labels"`
	}
	cfg := labelConfig{Labels: labels}
	var buffer bytes.Buffer
	if err := toml.NewEncoder(&buffer).Encode(cfg); err != nil {
		return fmt.Errorf("encode labels to toml failed, error: %w", err)
	}

	apiURL := fmt.Sprintf("%s/%s", c.url, configPath)
	_, err := httputil.PutBodyOK(ctx, c.httpClient, apiURL, &buffer)
	return err
}
