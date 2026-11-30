package komari

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCalibrateTrafficAndListNodes(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotTargetUp float64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/api/admin/client/list" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   []map[string]any{{"uuid": "u-1", "name": "HK-CDT-1"}},
			})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotTargetUp, _ = body["target_up"].(float64)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success"})
	}))
	defer srv.Close()

	client := NewClient(srv.Client())
	nodes, err := client.ListNodes(context.Background(), srv.URL, "komari-secret-key")
	if err != nil || len(nodes) != 1 || nodes[0].UUID != "u-1" {
		t.Fatalf("ListNodes failed: nodes=%+v err=%v", nodes, err)
	}

	if err := client.CalibrateTraffic(context.Background(), srv.URL, "komari-secret-key", "u-1", 50_000_000_000, "test"); err != nil {
		t.Fatalf("CalibrateTraffic error: %v", err)
	}
	if gotPath != "/api/admin/client/u-1/traffic/calibrate" || gotAuth != "Bearer komari-secret-key" || int64(gotTargetUp) != 50_000_000_000 {
		t.Fatalf("unexpected call: path=%s auth=%s target_up=%.0f", gotPath, gotAuth, gotTargetUp)
	}
}
