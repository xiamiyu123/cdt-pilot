package komari

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Config struct {
	Enabled         bool   `json:"enabled"`
	BaseURL         string `json:"base_url"`
	APIKey          string `json:"api_key,omitempty"`
	APIKeyConfigured bool  `json:"api_key_configured"`
}

type Binding struct {
	AccountID    int64     `json:"account_id"`
	NodeUUID     string    `json:"node_uuid"`
	NodeName     string    `json:"node_name,omitempty"`
	SyncLimit    bool      `json:"sync_limit"`
	Enabled      bool      `json:"enabled"`
	LastSyncedGB float64   `json:"last_synced_gb"`
	LastSyncAt   time.Time `json:"last_sync_at,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
}

type NodeInfo struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

type Client struct {
	httpClient *http.Client
}

func NewClient(hc ...*http.Client) *Client {
	client := &http.Client{Timeout: 10 * time.Second}
	if len(hc) > 0 && hc[0] != nil {
		client = hc[0]
	}
	return &Client{httpClient: client}
}

func (c *Client) ListNodes(ctx context.Context, baseURL, apiKey string) ([]NodeInfo, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, errors.New("komari base_url is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/admin/client/list", nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("komari list nodes failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var envelope struct {
		Status  string     `json:"status"`
		Message string     `json:"message"`
		Data    []NodeInfo `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Status != "" {
		if strings.EqualFold(envelope.Status, "error") {
			return nil, fmt.Errorf("komari list nodes error: %s", envelope.Message)
		}
		if envelope.Data == nil {
			return []NodeInfo{}, nil
		}
		return envelope.Data, nil
	}
	var direct []NodeInfo
	if err := json.Unmarshal(body, &direct); err == nil {
		return direct, nil
	}
	return nil, errors.New("unexpected komari node list response")
}

// CalibrateTraffic sets a Komari node's outbound traffic (target_up in bytes) using Aliyun CDT's exact reading.
func (c *Client) CalibrateTraffic(ctx context.Context, baseURL, apiKey, nodeUUID string, usedBytes int64, note string) error {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	nodeUUID = strings.TrimSpace(nodeUUID)
	if baseURL == "" || nodeUUID == "" {
		return errors.New("komari base_url and node_uuid are required")
	}
	if usedBytes < 0 {
		usedBytes = 0
	}
	if strings.TrimSpace(note) == "" {
		note = "Calibrated from Aliyun CDT by cdt-pilot"
	}
	payload := map[string]any{
		"target_up":      usedBytes,
		"suppress_alert": true,
		"note":           note,
	}
	endpoint := fmt.Sprintf("%s/api/admin/client/%s/traffic/calibrate", baseURL, url.PathEscape(nodeUUID))
	return c.postJSON(ctx, endpoint, apiKey, payload)
}

// SyncTrafficLimit optionally aligns Komari's monthly outbound traffic limit with the account's CDT quota.
func (c *Client) SyncTrafficLimit(ctx context.Context, baseURL, apiKey, nodeUUID, timezone string, limitBytes int64) error {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	nodeUUID = strings.TrimSpace(nodeUUID)
	if baseURL == "" || nodeUUID == "" || limitBytes <= 0 {
		return nil
	}
	if strings.TrimSpace(timezone) == "" {
		timezone = "Asia/Shanghai"
	}
	payload := map[string]any{
		"mode":                   "monthly",
		"reset_day":              1,
		"timezone":               timezone,
		"traffic_limit":          limitBytes,
		"traffic_limit_type":     "up",
		"preserve_current_usage": true,
	}
	endpoint := fmt.Sprintf("%s/api/admin/client/%s/traffic/config", baseURL, url.PathEscape(nodeUUID))
	return c.postJSON(ctx, endpoint, apiKey, payload)
}

func (c *Client) postJSON(ctx context.Context, endpoint, apiKey string, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("komari endpoint %s returned 404 (requires Komari traffic-ledger Snapshot/v1.7+; Komari 1.6.2 does not expose /traffic/calibrate)", endpoint)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("komari API failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &env) == nil && strings.EqualFold(env.Status, "error") {
		return fmt.Errorf("komari API error: %s", env.Message)
	}
	return nil
}
