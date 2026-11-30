package ddns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultCloudflareAPI = "https://api.cloudflare.com/client/v4"

type RecordConfig struct {
	ID              int64     `json:"id"`
	Name            string    `json:"name"`
	ZoneID          string    `json:"zone_id"`
	APIToken        string    `json:"api_token,omitempty"`
	TokenConfigured bool      `json:"token_configured"`
	RecordType      string    `json:"record_type"` // "A" or "AAAA"
	Proxied         bool      `json:"proxied"`
	TTL             int       `json:"ttl"`
	ProbePort       int       `json:"probe_port"`
	TargetType      string    `json:"target_type"` // "account" or "pool"
	TargetID        int64     `json:"target_id"`
	Enabled         bool      `json:"enabled"`
	LastIP          string    `json:"last_ip,omitempty"`
	LastSyncAt      time.Time `json:"last_sync_at,omitempty"`
	LastError       string    `json:"last_error,omitempty"`
}

type CloudflareClient struct {
	baseURL    string
	httpClient *http.Client
}

type Option func(*CloudflareClient)

func WithBaseURL(u string) Option {
	return func(c *CloudflareClient) {
		c.baseURL = strings.TrimRight(u, "/")
	}
}

func WithHTTPClient(hc *http.Client) Option {
	return func(c *CloudflareClient) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

func NewCloudflareClient(opts ...Option) *CloudflareClient {
	c := &CloudflareClient{
		baseURL:    defaultCloudflareAPI,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

type cfRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

type cfListResponse struct {
	Success bool       `json:"success"`
	Errors  []cfError  `json:"errors"`
	Result  []cfRecord `json:"result"`
}

type cfSingleResponse struct {
	Success bool      `json:"success"`
	Errors  []cfError `json:"errors"`
	Result  cfRecord  `json:"result"`
}

type cfError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *CloudflareClient) SyncRecord(ctx context.Context, token, zoneID, name, recordType, ip string, ttl int, proxied bool) (bool, error) {
	token = strings.TrimSpace(token)
	zoneID = strings.TrimSpace(zoneID)
	name = strings.TrimSpace(name)
	recordType = strings.ToUpper(strings.TrimSpace(recordType))
	ip = strings.TrimSpace(ip)
	if token == "" || zoneID == "" || name == "" || ip == "" {
		return false, errors.New("missing required cloudflare dns parameters")
	}
	if recordType != "A" && recordType != "AAAA" {
		return false, fmt.Errorf("unsupported record type: %s", recordType)
	}
	if ttl <= 0 {
		ttl = 60
	}

	existing, err := c.findRecord(ctx, token, zoneID, name, recordType)
	if err != nil {
		return false, err
	}

	payload := map[string]any{
		"type":    recordType,
		"name":    name,
		"content": ip,
		"ttl":     ttl,
		"proxied": proxied,
	}

	if existing != nil {
		if equalIP(existing.Content, ip) && existing.Proxied == proxied && (existing.TTL == ttl || (proxied && existing.TTL == 1)) {
			return false, nil
		}
		endpoint := fmt.Sprintf("%s/zones/%s/dns_records/%s", c.baseURL, url.PathEscape(zoneID), url.PathEscape(existing.ID))
		if err := c.writeRecord(ctx, http.MethodPut, endpoint, token, payload); err != nil {
			return false, err
		}
		return true, nil
	}

	endpoint := fmt.Sprintf("%s/zones/%s/dns_records", c.baseURL, url.PathEscape(zoneID))
	if err := c.writeRecord(ctx, http.MethodPost, endpoint, token, payload); err != nil {
		return false, err
	}
	return true, nil
}

func (c *CloudflareClient) findRecord(ctx context.Context, token, zoneID, name, recordType string) (*cfRecord, error) {
	endpoint := fmt.Sprintf("%s/zones/%s/dns_records?type=%s&name=%s",
		c.baseURL, url.PathEscape(zoneID), url.QueryEscape(recordType), url.QueryEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("cloudflare list dns failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed cfListResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	if !parsed.Success {
		return nil, formatCFErrors(parsed.Errors)
	}
	if len(parsed.Result) == 0 {
		return nil, nil
	}
	rec := parsed.Result[0]
	return &rec, nil
}

func (c *CloudflareClient) writeRecord(ctx context.Context, method, endpoint, token string, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("cloudflare %s dns failed (HTTP %d): %s", method, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed cfSingleResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return err
	}
	if !parsed.Success {
		return formatCFErrors(parsed.Errors)
	}
	return nil
}

func formatCFErrors(errs []cfError) error {
	if len(errs) == 0 {
		return errors.New("cloudflare api returned success=false")
	}
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, fmt.Sprintf("[%d] %s", e.Code, e.Message))
	}
	return errors.New("cloudflare api error: " + strings.Join(parts, "; "))
}

func equalIP(a, b string) bool {
	pa, pb := net.ParseIP(strings.TrimSpace(a)), net.ParseIP(strings.TrimSpace(b))
	if pa != nil && pb != nil {
		return pa.Equal(pb)
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func ProbeTCP(ctx context.Context, ip string, port int, timeout time.Duration) error {
	if port <= 0 || port > 65535 {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(strings.TrimSpace(ip), strconv.Itoa(port)))
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}
