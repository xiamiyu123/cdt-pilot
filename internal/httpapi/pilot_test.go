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

	"github.com/wang4386/CDT-Monitor/internal/aliyun"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/pilot"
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

	// 1b. Fresh install has pools/ddns/komari disabled by default and routes return 404.
	for _, p := range []string{"/api/v1/pilot/pools", "/api/v1/pilot/ddns", "/api/v1/pilot/komari/config"} {
		reqDis := httptest.NewRequest(http.MethodGet, p, nil)
		reqDis.RemoteAddr = "127.0.0.1:43210"
		reqDis.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
		recDis := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recDis, reqDis)
		if recDis.Code != http.StatusNotFound {
			t.Fatalf("expected 404 when %s extension disabled, got %d %s", p, recDis.Code, recDis.Body.String())
		}
	}

	for _, id := range []string{"pools", "ddns", "komari"} {
		reqEn := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/"+id+"/enable", nil)
		reqEn.RemoteAddr = "127.0.0.1:43210"
		reqEn.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
		recEn := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recEn, reqEn)
		if recEn.Code != http.StatusOK {
			t.Fatalf("enable extension %s failed: %d %s", id, recEn.Code, recEn.Body.String())
		}
	}

	// Test global default Cloudflare API Token config & fallback creation.
	reqCfg := httptest.NewRequest(http.MethodPut, "/api/v1/extensions/ddns/config", strings.NewReader(`{"api_token":"global-cf-token"}`))
	reqCfg.RemoteAddr = "127.0.0.1:43210"
	reqCfg.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	reqCfg.Header.Set("Content-Type", "application/json")
	recCfg := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCfg, reqCfg)
	if recCfg.Code != http.StatusOK {
		t.Fatalf("save ddns global token failed: %d %s", recCfg.Code, recCfg.Body.String())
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

	// Also create a second DDNS record omitting per-record api_token (relying on global key).
	reqDDNSGlobal := httptest.NewRequest(http.MethodPost, "/api/v1/pilot/ddns",
		strings.NewReader(`{"name":"hk-v6.example.com","zone_id":"z1","record_type":"AAAA","ttl":60,"target_type":"pool","target_id":1,"enabled":true}`))
	reqDDNSGlobal.RemoteAddr = "127.0.0.1:43210"
	reqDDNSGlobal.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recDDNSGlobal := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDDNSGlobal, reqDDNSGlobal)
	if recDDNSGlobal.Code != http.StatusOK {
		t.Fatalf("create ddns with global token failed: %d %s", recDDNSGlobal.Code, recDDNSGlobal.Body.String())
	}

	reqList := httptest.NewRequest(http.MethodGet, "/api/v1/pilot/ddns", nil)
	reqList.RemoteAddr = "127.0.0.1:43210"
	reqList.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
	recList := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("list ddns failed: %d", recList.Code)
	}
	if strings.Contains(recList.Body.String(), "cf-secret-123") || strings.Contains(recList.Body.String(), "global-cf-token") {
		t.Fatal("DDNS API token leaked in GET response")
	}
	var ddnsResp struct {
		Records []struct {
			Name            string `json:"name"`
			TokenConfigured bool   `json:"token_configured"`
		} `json:"records"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &ddnsResp); err != nil || len(ddnsResp.Records) != 2 || !ddnsResp.Records[0].TokenConfigured || ddnsResp.Records[1].TokenConfigured {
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

func TestPilotSwitchDryRunAndDebugTrafficOverride(t *testing.T) {
	t.Setenv("CDT_PLUGIN_TOKEN", "super-secret-loopback-token")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := t.Context()
	if err := st.SaveConfig(ctx, domain.Config{
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-1", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-1", MaxTraffic: 200, SiteType: "china", Remark: "HK-1"},
			{AccessKeyID: "LTAI-2", AccessKeySecret: "sec-2", RegionID: "cn-hongkong", InstanceID: "i-2", MaxTraffic: 200, SiteType: "china", Remark: "HK-2"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(st, nil, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)
	ps := pilot.NewService(st, aliyun.NewClient(), logger)
	srv.SetPilotService(ps)

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		var rBody io.Reader
		if body != "" {
			rBody = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rBody)
		req.RemoteAddr = "127.0.0.1:43210"
		req.Header.Set("X-Plugin-Token", "super-secret-loopback-token")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	for _, id := range []string{"pools", "ddns"} {
		if rec := doReq(http.MethodPost, "/api/v1/extensions/"+id+"/enable", ""); rec.Code != http.StatusOK {
			t.Fatalf("enable %s failed: %d %s", id, rec.Code, rec.Body.String())
		}
	}

	if rec := doReq(http.MethodPost, "/api/v1/pilot/pools", `{"name":"P1","mode":"relay","enabled":true,"stop_standby":true,"probe_port":443,"members":[{"account_id":1,"position":0},{"account_id":2,"position":1}]}`); rec.Code != http.StatusOK {
		t.Fatalf("create pool failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, "/api/v1/pilot/ddns", `{"name":"hk.example.com","zone_id":"z1","api_token":"tok","record_type":"A","ttl":60,"target_type":"pool","target_id":1,"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("create ddns failed: %d %s", rec.Code, rec.Body.String())
	}

	// Debug endpoints MUST return 404 when CDT_DEBUG is unset.
	if rec := doReq(http.MethodGet, "/api/v1/pilot/debug/traffic-overrides", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when CDT_DEBUG unset, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(http.MethodPost, "/api/v1/pilot/debug/accounts/2/traffic-override", `{"traffic_used_gb":195,"ttl_seconds":300}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on override POST when CDT_DEBUG unset, got %d", rec.Code)
	}

	// Enable CDT_DEBUG=1 and verify override works in memory without mutating SQLite.
	t.Setenv("CDT_DEBUG", "1")
	if rec := doReq(http.MethodPost, "/api/v1/pilot/debug/accounts/2/traffic-override", `{"traffic_used_gb":195,"ttl_seconds":300}`); rec.Code != http.StatusOK {
		t.Fatalf("override POST failed with CDT_DEBUG=1: %d %s", rec.Code, rec.Body.String())
	}

	recDry := doReq(http.MethodPost, "/api/v1/pilot/pools/1/switch", `{"target_account_id":2,"dry_run":true}`)
	if recDry.Code != http.StatusOK {
		t.Fatalf("dry_run switch failed: %d %s", recDry.Code, recDry.Body.String())
	}
	var dryResp struct {
		DryRun  bool                `json:"dry_run"`
		Preview pilot.SwitchPreview `json:"preview"`
	}
	if err := json.Unmarshal(recDry.Body.Bytes(), &dryResp); err != nil {
		t.Fatal(err)
	}
	if !dryResp.DryRun || dryResp.Preview.TargetAccountID != 2 || !dryResp.Preview.TargetOverThreshold || !dryResp.Preview.DebugOverrideActive {
		t.Fatalf("unexpected dry-run preview: %+v", dryResp)
	}
	if len(dryResp.Preview.BoundDDNS) != 1 || dryResp.Preview.BoundDDNS[0] != "hk.example.com (A)" {
		t.Fatalf("expected bound DDNS in preview, got %+v", dryResp.Preview.BoundDDNS)
	}

	// Stored SQLite traffic_used for account 2 must remain 0.
	cfgAfter, _ := st.GetConfig(ctx)
	if cfgAfter.Accounts[1].TrafficUsed != 0 {
		t.Fatalf("debug override mutated persisted traffic_used: %v", cfgAfter.Accounts[1].TrafficUsed)
	}

	// Switching to non-member returns 400.
	if recBad := doReq(http.MethodPost, "/api/v1/pilot/pools/1/switch", `{"target_account_id":99,"dry_run":true}`); recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-member switch, got %d", recBad.Code)
	}

	// Clearing override works.
	if recClr := doReq(http.MethodDelete, "/api/v1/pilot/debug/accounts/2/traffic-override", ""); recClr.Code != http.StatusOK {
		t.Fatalf("clear override failed: %d %s", recClr.Code, recClr.Body.String())
	}
	listRec := doReq(http.MethodGet, "/api/v1/pilot/debug/traffic-overrides", "")
	if !strings.Contains(listRec.Body.String(), `"overrides":[]`) {
		t.Fatalf("expected empty overrides after clear, got %s", listRec.Body.String())
	}
}
