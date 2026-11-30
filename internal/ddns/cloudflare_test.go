package ddns

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSyncRecordCreatesUpdatesAndSkipsUnchanged(t *testing.T) {
	var created, updated int
	current := map[string]any{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cf-test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method {
		case http.MethodGet:
			var list []any
			if len(current) > 0 {
				list = append(list, current)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": list})
		case http.MethodPost:
			created++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "rec-1"
			current = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": current})
		case http.MethodPut:
			updated++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["id"] = "rec-1"
			current = body
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": current})
		}
	}))
	defer srv.Close()

	client := NewCloudflareClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))

	// 1. Creates new A record when none exists.
	changed, err := client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "1.2.3.4", 60, false)
	if err != nil || !changed || created != 1 {
		t.Fatalf("create failed: changed=%v err=%v created=%d", changed, err, created)
	}

	// 2. Skips update when IP, TTL, and Proxied are unchanged.
	changed, err = client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "1.2.3.4", 60, false)
	if err != nil || changed || updated != 0 {
		t.Fatalf("expected no-op: changed=%v err=%v updated=%d", changed, err, updated)
	}

	// 3. Updates record when IP changes.
	changed, err = client.SyncRecord(context.Background(), "cf-test-token", "zone-1", "hk.example.com", "A", "5.6.7.8", 60, false)
	if err != nil || !changed || updated != 1 {
		t.Fatalf("update failed: changed=%v err=%v updated=%d", changed, err, updated)
	}
	if current["content"] != "5.6.7.8" {
		t.Fatalf("unexpected content: %#v", current["content"])
	}
}

func TestProbeTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	if err := ProbeTCP(context.Background(), "127.0.0.1", port, time.Second); err != nil {
		t.Fatalf("expected open port to succeed, got %v", err)
	}

	ln.Close()
	if err := ProbeTCP(context.Background(), "127.0.0.1", port, 200*time.Millisecond); err == nil {
		t.Fatal("expected closed port to fail")
	}
}
