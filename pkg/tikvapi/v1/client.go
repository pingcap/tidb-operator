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
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/prom2json"

	httputil "github.com/pingcap/tidb-operator/v2/pkg/utils/http"
)

const (
	metricsPath                = "metrics"
	configReloadPath           = "config/reload"
	metricNameRegionCount      = "tikv_raftstore_region_count"
	metricLabelNameLeaderCount = "leader"

	metricChanSize          = 1024
	maxReloadResponseBytes  = 1 << 20
	expectedSHA256HexLength = 64

	reloadCodeReloaded              = "reloaded"
	reloadCodeUnchanged             = "unchanged"
	reloadCodeInvalidRequest        = "invalid_request"
	reloadCodeInvalidConfig         = "invalid_config"
	reloadCodeRestartRequired       = "restart_required"
	reloadCodeRuntimeStateUncertain = "runtime_state_uncertain"
	reloadCodeConfigContentMismatch = "config_content_mismatch"
	reloadCodeConfigReadFailed      = "config_read_failed"
	reloadCodeApplyFailed           = "apply_failed"
)

var (
	// ErrConfigContentMismatch indicates the mounted config file does not yet match the expected SHA256.
	ErrConfigContentMismatch = errors.New("config content mismatch")
	// ErrRestartRequired indicates one or more changed config fields require a TiKV restart.
	ErrRestartRequired = errors.New("restart required")
	// ErrRuntimeStateUncertain indicates TiKV's runtime config state is uncertain and requires restart or proven reconciliation.
	ErrRuntimeStateUncertain = errors.New("runtime state uncertain")
	// ErrInvalidConfig indicates TiKV rejected the config file due to parsing, unknown field, validation, or compatibility failure.
	ErrInvalidConfig = errors.New("invalid config")
	// ErrInvalidRequest indicates TiKV rejected the config reload request.
	ErrInvalidRequest = errors.New("invalid request")
	// ErrConfigReadFailed indicates TiKV could not read the startup config file.
	ErrConfigReadFailed = errors.New("config read failed")
	// ErrApplyFailed indicates TiKV failed while applying config changes and partial changes are possible.
	ErrApplyFailed = errors.New("apply failed")
	// ErrReloadUnsupported indicates the TiKV server does not support config hot reload.
	ErrReloadUnsupported = errors.New("config reload unsupported")
)

// OverriddenField describes a config field overridden by startup command-line flags or environment variables.
type OverriddenField struct {
	Field  string `json:"field"`
	Source string `json:"source"`
}

// ReloadConfigResult describes a successful TiKV config hot reload outcome.
type ReloadConfigResult struct {
	AppliedSHA256    string
	ChangedFields    []string
	OverriddenFields []OverriddenField
}

// ConfigContentMismatchError is returned when the mounted config file digest differs from expectedSHA256.
type ConfigContentMismatchError struct {
	ExpectedSHA256 string
	ObservedSHA256 string
	Reason         string
}

func (e *ConfigContentMismatchError) Error() string {
	msg := fmt.Sprintf("expected_sha256=%s, observed_sha256=%s", e.ExpectedSHA256, e.ObservedSHA256)
	if e.Reason != "" {
		msg += fmt.Sprintf(" (%s)", e.Reason)
	}
	return msg
}

func (*ConfigContentMismatchError) Unwrap() error {
	return ErrConfigContentMismatch
}

// RestartRequiredError is returned when one or more changed config fields require restarting TiKV.
type RestartRequiredError struct {
	Fields []string
	Reason string
}

func (e *RestartRequiredError) Error() string {
	var parts []string
	if len(e.Fields) > 0 {
		parts = append(parts, fmt.Sprintf("fields=[%s]", strings.Join(e.Fields, ", ")))
	}
	if e.Reason != "" {
		parts = append(parts, e.Reason)
	}
	if len(parts) == 0 {
		return ErrRestartRequired.Error()
	}
	return strings.Join(parts, "; ")
}

func (*RestartRequiredError) Unwrap() error {
	return ErrRestartRequired
}

type reloadConfigRequest struct {
	ExpectedSHA256 string `json:"expected_sha256"`
}

type reloadConfigResponse struct {
	Code             string            `json:"code"`
	AppliedSHA256    string            `json:"applied_sha256,omitempty"`
	ExpectedSHA256   string            `json:"expected_sha256,omitempty"`
	ObservedSHA256   string            `json:"observed_sha256,omitempty"`
	ChangedFields    []string          `json:"changed_fields,omitempty"`
	OverriddenFields []OverriddenField `json:"overridden_fields,omitempty"`
	Fields           []string          `json:"fields,omitempty"`
	Reason           string            `json:"reason,omitempty"`
	Message          string            `json:"message,omitempty"`
}

// TiKVClient provides TiKV server's APIs used by TiDB Operator.
type TiKVClient interface {
	// GetLeaderCount gets region leader count of this TiKV store.
	GetLeaderCount() (int, error)
	// ReloadConfig triggers TiKV to reload its startup configuration file.
	ReloadConfig(ctx context.Context, expectedSHA256 string) (*ReloadConfigResult, error)
}

// tikvClient is the default implementation of TiKVClient.
type tikvClient struct {
	url        string
	httpClient *http.Client
}

// NewTiKVClient returns a new TiKVClient
func NewTiKVClient(
	url string, timeout time.Duration, tlsConfig *tls.Config, disableKeepalive bool, observers ...httputil.TLSObserver,
) TiKVClient {
	return &tikvClient{
		url: url,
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

func (c *tikvClient) GetLeaderCount() (int, error) {
	// we need to get the region leader count via the metrics API.
	apiURL := fmt.Sprintf("%s/%s", c.url, metricsPath)
	mfChan := make(chan *dto.MetricFamily, metricChanSize)
	errChan := make(chan error, 1)

	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, apiURL, http.NoBody)
		if err != nil {
			close(mfChan)
			errChan <- fmt.Errorf("fail to fetch metric families from %s, error: %w", apiURL, err)
			return
		}
		req.Header.Set("Accept", "application/vnd.google.protobuf;proto=io.prometheus.client.MetricFamily;"+
			"encoding=delimited;q=0.7,text/plain;version=0.0.4;q=0.3")
		// Use the configured client so its redirect policy applies to metrics requests.
		//nolint:bodyclose,gosec // bodyclose: handled by DeferClose; gosec: URL is constructed from internal config
		resp, err := c.httpClient.Do(req)
		if err != nil {
			close(mfChan)
			errChan <- fmt.Errorf("fail to fetch metric families from %s, error: %w", apiURL, err)
			return
		}
		defer httputil.DeferClose(resp.Body)
		if resp.StatusCode != http.StatusOK {
			close(mfChan)
			errChan <- fmt.Errorf("fail to fetch metric families from %s: status %d", apiURL, resp.StatusCode)
			return
		}
		// ParseResponse closes mfChan on both success and failure.
		if err := prom2json.ParseResponse(resp, mfChan); err != nil {
			errChan <- fmt.Errorf("fail to fetch metric families from %s, error: %w", apiURL, err)
			return
		}
		errChan <- nil
	}()

	fms := []*prom2json.Family{}
	for mfc := range mfChan {
		fm := prom2json.NewFamily(mfc)
		fms = append(fms, fm)
	}
	if fetchErr := <-errChan; fetchErr != nil {
		return 0, fetchErr
	}
	for _, fm := range fms {
		if fm.Name == metricNameRegionCount {
			for _, m := range fm.Metrics {
				if m, ok := m.(prom2json.Metric); ok && m.Labels["type"] == metricLabelNameLeaderCount {
					return strconv.Atoi(m.Value)
				}
			}
		}
	}

	return 0, fmt.Errorf("metric %s{type=\"%s\"} not found for %s", metricNameRegionCount, metricLabelNameLeaderCount, apiURL)
}

func (c *tikvClient) ReloadConfig(ctx context.Context, expectedSHA256 string) (*ReloadConfigResult, error) {
	if !isLowercaseSHA256Hex(expectedSHA256) {
		return nil, fmt.Errorf("invalid expected_sha256 %q: must be 64 lowercase hexadecimal characters", expectedSHA256)
	}

	payload, err := json.Marshal(reloadConfigRequest{
		ExpectedSHA256: expectedSHA256,
	})
	if err != nil {
		return nil, fmt.Errorf("encode config reload request failed: %w", err)
	}

	apiURL := fmt.Sprintf("%s/%s", strings.TrimRight(c.url, "/"), configReloadPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, apiURL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create config reload request failed: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	//nolint:bodyclose,gosec // bodyclose: handled by DeferClose; gosec: URL is constructed from trusted internal config
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request %s failed: %w", apiURL, err)
	}
	defer httputil.DeferClose(resp.Body)

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReloadResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read response from %s failed: %w", apiURL, err)
	}

	return parseReloadConfigResponse(apiURL, expectedSHA256, resp.StatusCode, body)
}

func parseReloadConfigResponse(apiURL, expectedSHA256 string, statusCode int, body []byte) (*ReloadConfigResult, error) {
	var wire reloadConfigResponse
	if len(body) > 0 {
		if err := json.Unmarshal(body, &wire); err != nil && statusCode == http.StatusOK {
			return nil, fmt.Errorf("decode response from %s failed: %w", apiURL, err)
		}
	}

	rawBody := strings.TrimSpace(string(body))
	switch statusCode {
	case http.StatusOK:
		return parseReloadConfigOK(expectedSHA256, &wire, rawBody)
	case http.StatusPreconditionFailed:
		if wire.Code == reloadCodeConfigContentMismatch {
			expected := wire.ExpectedSHA256
			if expected == "" {
				expected = expectedSHA256
			}
			return nil, &ConfigContentMismatchError{
				ExpectedSHA256: expected,
				ObservedSHA256: wire.ObservedSHA256,
				Reason:         reloadResponseDetail(&wire, rawBody),
			}
		}
	case http.StatusBadRequest:
		if err := parseReloadConfigBadRequest(&wire, rawBody); err != nil {
			return nil, err
		}
	case http.StatusConflict:
		if err := parseReloadConfigConflict(&wire, rawBody); err != nil {
			return nil, err
		}
	case http.StatusInternalServerError:
		if err := parseReloadConfigServerError(&wire, rawBody); err != nil {
			return nil, err
		}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return nil, fmt.Errorf("%w (status %d)", ErrReloadUnsupported, statusCode)
	}

	return nil, unexpectedReloadResponseError(statusCode, &wire, rawBody)
}

func parseReloadConfigOK(expectedSHA256 string, wire *reloadConfigResponse, rawBody string) (*ReloadConfigResult, error) {
	if wire.Code != reloadCodeReloaded && wire.Code != reloadCodeUnchanged {
		return nil, unexpectedReloadResponseError(http.StatusOK, wire, rawBody)
	}
	if wire.AppliedSHA256 != expectedSHA256 {
		return nil, fmt.Errorf("tikv config reload returned mismatched applied_sha256: expected %s, got %s",
			expectedSHA256, wire.AppliedSHA256)
	}
	return &ReloadConfigResult{
		AppliedSHA256:    wire.AppliedSHA256,
		ChangedFields:    wire.ChangedFields,
		OverriddenFields: wire.OverriddenFields,
	}, nil
}

func parseReloadConfigBadRequest(wire *reloadConfigResponse, rawBody string) error {
	detail := reloadResponseDetail(wire, rawBody)
	switch wire.Code {
	case reloadCodeInvalidConfig:
		return wrapReloadSentinelError(ErrInvalidConfig, detail)
	case reloadCodeInvalidRequest:
		return wrapReloadSentinelError(ErrInvalidRequest, detail)
	default:
		return nil
	}
}

func parseReloadConfigConflict(wire *reloadConfigResponse, rawBody string) error {
	detail := reloadResponseDetail(wire, rawBody)
	switch wire.Code {
	case reloadCodeRestartRequired:
		return &RestartRequiredError{
			Fields: wire.Fields,
			Reason: detail,
		}
	case reloadCodeRuntimeStateUncertain:
		return wrapReloadSentinelError(ErrRuntimeStateUncertain, detail)
	default:
		return nil
	}
}

func parseReloadConfigServerError(wire *reloadConfigResponse, rawBody string) error {
	detail := reloadResponseDetail(wire, rawBody)
	switch wire.Code {
	case reloadCodeConfigReadFailed:
		return wrapReloadSentinelError(ErrConfigReadFailed, detail)
	case reloadCodeApplyFailed:
		return wrapReloadSentinelError(ErrApplyFailed, detail)
	default:
		return nil
	}
}

func wrapReloadSentinelError(sentinel error, detail string) error {
	if detail == "" {
		return sentinel
	}
	return fmt.Errorf("%w: %s", sentinel, detail)
}

func unexpectedReloadResponseError(statusCode int, wire *reloadConfigResponse, rawBody string) error {
	msg := fmt.Sprintf("unexpected tikv config reload response (status %d, code %q)", statusCode, wire.Code)
	if detail := reloadResponseDetail(wire, rawBody); detail != "" {
		msg += ": " + detail
	}
	return errors.New(msg)
}

func reloadResponseDetail(wire *reloadConfigResponse, rawBody string) string {
	switch {
	case wire.Reason != "":
		return wire.Reason
	case wire.Message != "":
		return wire.Message
	case wire.Code == "" && rawBody != "":
		return rawBody
	default:
		return ""
	}
}

func isLowercaseSHA256Hex(s string) bool {
	if len(s) != expectedSHA256HexLength {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
