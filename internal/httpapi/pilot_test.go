package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestPilotPluginAuthAndCRUD(t *testing.T) {
	t.Setenv("CDT_PLUGIN_TOKEN", "super-secret-loopback-token")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(st, nil, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)

	// 1. Reject X-Plugin-Token from non-loopback peer
	reqRemote := httptest.NewRequest(http.MethodGet, "/api/v1/pilot/pools", nil)
	reqRemote.RemoteAddr = "203.0.113.5:5555"
	reqRemote.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recRemote := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recRemote, reqRemote)
	if recRemote.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from non-loopback, got %d", recRemote.Code)
	}

	// 2. Accept X-Plugin-Token from 127.0.0.1 and create a pool (POST without CSRF cookie)
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/v1/pilot/pools",
		strings.NewReader(`{"name":"HK-Pool","mode":"relay","enabled":true,"stop_standby":true,"members":[{"account_id":1,"position":0},{"account_id":2,"position":1}]}`))
	reqCreate.RemoteAddr = "127.0.0.1:43210"
	reqCreate.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recCreate := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusOK {
		t.Fatalf("create pool failed: %d %s", recCreate.Code, recCreate.Body.String())
	}

	// 3. Create DDNS record and verify api_token is NOT returned in GET list
	reqDDNS := httptest.NewRequest(http.MethodPost, "/api/v1/pilot/ddns",
		strings.NewReader(`{"name":"hk.example.com","zone_id":"z1","api_token":"cf-secret-123","record_type":"A","ttl":60,"target_type":"pool","target_id":1,"enabled":true}`))
	reqDDNS.RemoteAddr = "127.0.0.1:43210"
	reqDDNS.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recDDNS := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDDNS, reqDDNS)
	if recDDNS.Code != http.StatusOK {
		t.Fatalf("create ddns failed: %d %s", recDDNS.Code, recDDNS.Body.String())
	}

	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/pilot/ddns", nil)
	reqList.RemoteAddr = "127.0.0.1:43210"
	reqList.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recList := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("list ddns failed: %d", recList.Code)
	}
	if strings.Contains(recList.Body.String(), "cf-secret-123") {
		t.Fatal("DDNS API token leaked in GET response")
	}
	var ddnsResp struct {
		Records []struct {
			Name            string `json:"name"`
			TokenConfigured bool   `json:"token_configured"`
		} `json:"records"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &ddnsResp); err != nil || len(ddnsResp.Records) != 1 || !ddnsResp.Records[0].TokenConfigured {
		t.Fatalf("unexpected ddns list: %s", recList.Body.String())
	}

	// 4. Verify strict DENY frame header (Komari plugin uses full-width redirect, not iframe)
	if got := recList.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("expected X-Frame-Options DENY, got %q", got)
	}

	// 5. Reject adding the same account to a second pool (cross-pool exclusivity)
	reqDup := httptest.NewRequest(http.MethodPost, "/api/v1/pilot/pools",
		strings.NewReader(`{"name":"Pool-2","mode":"relay","enabled":true,"members":[{"account_id":1,"position":0}]}`))
	reqDup.RemoteAddr = "127.0.0.1:43210"
	reqDup.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recDup := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate account across pools, got %d %s", recDup.Code, recDup.Body.String())
	}

	// 6. Reject PUT /api/v1/pilot/pools/0
	reqBadID := httptest.NewRequest(http.MethodPut, "/api/v1/pilot/pools/0",
		strings.NewReader(`{"name":"Bad","mode":"relay","enabled":true,"members":[]}`))
	reqBadID.RemoteAddr = "127.0.0.1:43210"
	reqBadID.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recBadID := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBadID, reqBadID)
	if recBadID.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for id=0, got %d", recBadID.Code)
	}

	// 7. Verify continuous_fuse=false is preserved when a subsequent SaveConfig omits it
	falseVal := false
	cfg, _ := st.GetConfig(t.Context())
	cfg.ContinuousFuse = &falseVal
	if err := st.SaveConfig(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	cfg.ContinuousFuse = nil
	if err := st.SaveConfig(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := st.GetConfig(t.Context())
	if reloaded.ContinuousFuse == nil || *reloaded.ContinuousFuse {
		t.Fatalf("continuous_fuse=false was clobbered when omitted: %+v", reloaded.ContinuousFuse)
	}
}
