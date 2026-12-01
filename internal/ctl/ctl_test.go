package ctl_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/wang4386/CDT-Monitor/internal/aliyun"
	"github.com/wang4386/CDT-Monitor/internal/ctl"
	"github.com/wang4386/CDT-Monitor/internal/engine"
	"github.com/wang4386/CDT-Monitor/internal/httpapi"
	"github.com/wang4386/CDT-Monitor/internal/notify"
	"github.com/wang4386/CDT-Monitor/internal/pilot"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestCtlFullWorkflowAgainstRealServer(t *testing.T) {
	t.Setenv("CDT_PLUGIN_TOKEN", "cli-test-secret-token")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := aliyun.NewClient()
	eng := engine.New(st, provider, notify.New(), logger, 1)
	apiSrv := httpapi.New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)
	apiSrv.SetPilotService(pilot.NewService(st, provider, logger))
	for _, id := range []string{"pools", "ddns", "komari"} {
		if err := apiSrv.Extensions().SetEnabled(context.Background(), id, true); err != nil {
			t.Fatal(err)
		}
	}

	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	// Write a temp env file to verify automatic env-file loading (CDT_LISTEN + CDT_PLUGIN_TOKEN)
	envFile := filepath.Join(t.TempDir(), "cdt-pilot.env")
	listenAddr := strings.TrimPrefix(ts.URL, "http://")
	if err := os.WriteFile(envFile, []byte("CDT_LISTEN="+listenAddr+"\nCDT_PLUGIN_TOKEN=cli-test-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		full := append([]string{"--env-file", envFile}, args...)
		err := ctl.Run(context.Background(), full, ctl.Options{
			HTTPClient: ts.Client(),
			Stdout:     &out,
			Stderr:     &errOut,
		})
		if err != nil {
			t.Fatalf("ctl %v failed: %v (stderr=%s)", args, err, errOut.String())
		}
		return out.String()
	}

	// 1. config set & get
	run("config", "set", "--threshold", "90", "--continuous-fuse", "false", "--shutdown-mode", "StopCharging")
	cfgOut := run("config", "get")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(cfgOut), &cfg); err != nil {
		t.Fatalf("config get invalid json: %v", err)
	}
	if cfg["traffic_threshold"] != float64(90) || cfg["continuous_fuse"] != false {
		t.Fatalf("unexpected config: threshold=%v continuous_fuse=%v", cfg["traffic_threshold"], cfg["continuous_fuse"])
	}

	// 2. account add (2 accounts) & list & status
	run("account", "add", "--ak", "LTAI-A", "--sk", "secret-a", "--region", "cn-hongkong", "--instance", "i-hk-1", "--max-traffic", "200", "--site", "china", "--remark", "HK-1")
	run("account", "add", "--ak", "LTAI-B", "--sk", "secret-b", "--region", "ap-southeast-1", "--instance", "i-sg-2", "--max-traffic", "200", "--site", "international", "--remark", "SG-2")
	acctList := run("account", "list")
	if !strings.Contains(acctList, "HK-1") || !strings.Contains(acctList, "SG-2") {
		t.Fatalf("account list missing accounts:\n%s", acctList)
	}
	statusOut := run("status")
	if !strings.Contains(statusOut, "HK-1") || !strings.Contains(statusOut, "cn-hongkong") {
		t.Fatalf("status output missing account:\n%s", statusOut)
	}

	// 3. pool create, list, eval, delete
	createPoolOut := run("pool", "create", "--name", "HK-Shift", "--mode", "shift", "--shift-period", "daily", "--members", "1:12,2:12", "--probe-port", "443")
	if !strings.Contains(createPoolOut, "id=1") {
		t.Fatalf("unexpected pool create output: %s", createPoolOut)
	}
	poolList := run("pool", "list")
	if !strings.Contains(poolList, "HK-Shift") || !strings.Contains(poolList, "#1(12) -> #2(12)") {
		t.Fatalf("unexpected pool list:\n%s", poolList)
	}
	evalOut := run("pool", "eval", "1")
	if !strings.Contains(evalOut, "queued") {
		t.Fatalf("unexpected pool eval output: %s", evalOut)
	}

	// 4. ddns add, list (no secret leak), delete
	ddnsAdd := run("ddns", "add", "--name", "hk.example.com", "--zone", "zone-1", "--token", "cf-super-secret", "--target", "pool:1", "--type", "A", "--ttl", "60")
	if !strings.Contains(ddnsAdd, "id=1") {
		t.Fatalf("unexpected ddns add output: %s", ddnsAdd)
	}
	ddnsList := run("--json", "ddns", "list")
	if strings.Contains(ddnsList, "cf-super-secret") || !strings.Contains(ddnsList, "hk.example.com") {
		t.Fatalf("ddns list leaked secret or missing record: %s", ddnsList)
	}
	run("ddns", "delete", "1")
	run("pool", "delete", "1")

	// 5. komari config, bind, bindings, unbind
	run("komari", "config", "--url", "http://127.0.0.1:25774", "--api-key", "komari-secret-key", "--enabled", "true")
	kCfgOut := run("komari", "config")
	if strings.Contains(kCfgOut, "komari-secret-key") || !strings.Contains(kCfgOut, `"api_key_configured": true`) {
		t.Fatalf("unexpected komari config output: %s", kCfgOut)
	}
	run("komari", "bind", "--account", "1", "--node", "uuid-hk-1", "--name", "HK-Node")
	bOut := run("komari", "bindings")
	if !strings.Contains(bOut, "uuid-hk-1") || !strings.Contains(bOut, "HK-Node") {
		t.Fatalf("unexpected komari bindings:\n%s", bOut)
	}
	run("komari", "unbind", "1")

	// 6. notify email & logs
	run("notify", "email", "--enabled", "true", "--host", "smtp.163.com", "--port", "465", "--to", "admin@example.com", "--user", "bot@163.com", "--pass", "smtp-pass", "--security", "ssl")
	run("logs", "list", "--tab", "action", "--limit", "10")
	run("logs", "clear")

	// 7. account delete
	run("account", "delete", "2")
	acctAfter := run("account", "list")
	if strings.Contains(acctAfter, "SG-2") || !strings.Contains(acctAfter, "HK-1") {
		t.Fatalf("account delete failed:\n%s", acctAfter)
	}

	// 8. Verify explicit --api-key does NOT leak implicit local CDT_PLUGIN_TOKEN
	var gotPluginToken, gotAuth string
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPluginToken = r.Header.Get("X-Plugin-Token")
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"accounts":[]}`))
	}))
	defer remoteSrv.Close()
	var buf bytes.Buffer
	if err := ctl.Run(context.Background(), []string{"--url", remoteSrv.URL, "--api-key", "cdt_explicit_key", "--env-file", envFile, "status"}, ctl.Options{
		HTTPClient: remoteSrv.Client(),
		Stdout:     &buf,
		Stderr:     &buf,
	}); err != nil {
		t.Fatalf("explicit api-key call failed: %v", err)
	}
	if gotPluginToken != "" || gotAuth != "Bearer cdt_explicit_key" {
		t.Fatalf("implicit plugin token leaked! gotPluginToken=%q gotAuth=%q", gotPluginToken, gotAuth)
	}
}

func TestCtlSetupAndStatusHint(t *testing.T) {
	t.Setenv("CDT_PLUGIN_TOKEN", "cli-test-secret-token")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := aliyun.NewClient()
	eng := engine.New(st, provider, notify.New(), logger, 1)
	apiSrv := httpapi.New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)
	apiSrv.SetPilotService(pilot.NewService(st, provider, logger))
	for _, id := range []string{"pools", "ddns", "komari"} {
		if err := apiSrv.Extensions().SetEnabled(context.Background(), id, true); err != nil {
			t.Fatal(err)
		}
	}

	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	envFile := filepath.Join(t.TempDir(), "cdt-pilot.env")
	listenAddr := strings.TrimPrefix(ts.URL, "http://")
	if err := os.WriteFile(envFile, []byte("CDT_LISTEN="+listenAddr+"\nCDT_PLUGIN_TOKEN=cli-test-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(stdin string, args ...string) (string, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		full := append([]string{"--env-file", envFile}, args...)
		err := ctl.Run(context.Background(), full, ctl.Options{
			HTTPClient: ts.Client(),
			Stdin:      strings.NewReader(stdin),
			Stdout:     &out,
			Stderr:     &errOut,
		})
		if err != nil {
			t.Fatalf("ctl %v failed: %v (stdout=%s stderr=%s)", args, err, out.String(), errOut.String())
		}
		return out.String(), errOut.String()
	}

	// Pre-add account & 60s interval before setup.
	run("", "config", "set", "--api-interval", "60")
	run("", "account", "add", "--ak", "LTAI-PRE", "--sk", "secret-pre", "--region", "cn-hongkong", "--instance", "i-pre", "--remark", "HK-Pre")

	// Before setup: setup status reports false and status prints hint to stderr.
	setupBefore, _ := run("", "setup", "status")
	if !strings.Contains(setupBefore, "initialized: false") {
		t.Fatalf("expected initialized: false, got %q", setupBefore)
	}
	statusOut, statusErr := run("", "status")
	if !strings.Contains(statusOut, "HK-Pre") {
		t.Fatalf("expected HK-Pre in status, got %q", statusOut)
	}
	if !strings.Contains(statusErr, "cdt-pilot ctl setup") {
		t.Fatalf("expected uninitialized hint on stderr, got %q", statusErr)
	}

	// Initialize via --password-stdin and verify pre-existing account + settings remain intact.
	setupOut, _ := run("Strong-Stdin-Pass-99!\n", "setup", "--password-stdin")
	if !strings.Contains(setupOut, "System initialized.") {
		t.Fatalf("unexpected setup output: %q", setupOut)
	}

	setupAfter, _ := run("", "setup", "status")
	if !strings.Contains(setupAfter, "initialized: true") {
		t.Fatalf("expected initialized: true, got %q", setupAfter)
	}
	_, statusErrAfter := run("", "status")
	if strings.Contains(statusErrAfter, "not initialized") {
		t.Fatalf("did not expect uninitialized hint after setup, got %q", statusErrAfter)
	}
	cfgOut, _ := run("", "config", "get")
	if !strings.Contains(cfgOut, `"api_interval": 60`) || !strings.Contains(cfgOut, "i-pre") {
		t.Fatalf("pre-existing config/account lost after setup:\n%s", cfgOut)
	}
}

func TestCtlSetupGeneratePassword(t *testing.T) {
	t.Setenv("CDT_PLUGIN_TOKEN", "cli-test-secret-token")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := aliyun.NewClient()
	eng := engine.New(st, provider, notify.New(), logger, 1)
	apiSrv := httpapi.New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)

	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	envFile := filepath.Join(t.TempDir(), "cdt-pilot.env")
	listenAddr := strings.TrimPrefix(ts.URL, "http://")
	if err := os.WriteFile(envFile, []byte("CDT_LISTEN="+listenAddr+"\nCDT_PLUGIN_TOKEN=cli-test-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if err := ctl.Run(context.Background(), []string{"--env-file", envFile, "setup", "--generate"}, ctl.Options{
		HTTPClient: ts.Client(),
		Stdout:     &out,
		Stderr:     &errOut,
	}); err != nil {
		t.Fatalf("ctl setup --generate failed: %v (stderr=%s)", err, errOut.String())
	}
	if !strings.Contains(out.String(), "Generated admin password:") {
		t.Fatalf("expected generated password in output, got %q", out.String())
	}
	initialized, err := st.IsInitialized(context.Background())
	if err != nil || !initialized {
		t.Fatalf("expected initialized=true after --generate, got %v (err=%v)", initialized, err)
	}
}

func TestCtlPoolSwitchDryRunAndDebugOverride(t *testing.T) {
	t.Setenv("CDT_PLUGIN_TOKEN", "cli-test-secret-token")
	t.Setenv("CDT_DEBUG", "1")

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	provider := aliyun.NewClient()
	eng := engine.New(st, provider, notify.New(), logger, 1)
	apiSrv := httpapi.New(st, eng, fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}, logger)
	apiSrv.SetPilotService(pilot.NewService(st, provider, logger))
	for _, id := range []string{"pools", "ddns", "komari"} {
		if err := apiSrv.Extensions().SetEnabled(context.Background(), id, true); err != nil {
			t.Fatal(err)
		}
	}

	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	envFile := filepath.Join(t.TempDir(), "cdt-pilot.env")
	listenAddr := strings.TrimPrefix(ts.URL, "http://")
	if err := os.WriteFile(envFile, []byte("CDT_LISTEN="+listenAddr+"\nCDT_PLUGIN_TOKEN=cli-test-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		full := append([]string{"--env-file", envFile}, args...)
		if err := ctl.Run(context.Background(), full, ctl.Options{
			HTTPClient: ts.Client(),
			Stdout:     &out,
			Stderr:     &errOut,
		}); err != nil {
			t.Fatalf("ctl %v failed: %v (stdout=%s stderr=%s)", args, err, out.String(), errOut.String())
		}
		return out.String()
	}

	run("account", "add", "--ak", "LTAI-1", "--sk", "sec-1", "--region", "cn-hongkong", "--instance", "i-1", "--remark", "HK-1")
	run("account", "add", "--ak", "LTAI-2", "--sk", "sec-2", "--region", "cn-hongkong", "--instance", "i-2", "--remark", "HK-2")
	run("pool", "create", "--name", "HK-Test", "--mode", "relay", "--members", "1,2", "--probe-port", "22")

	ovOut := run("debug", "traffic-override", "2", "--gb", "195", "--ttl", "300")
	if !strings.Contains(ovOut, "195.00 GB") {
		t.Fatalf("unexpected override output: %q", ovOut)
	}
	listOut := run("debug", "list")
	if !strings.Contains(listOut, "#2") || !strings.Contains(listOut, "195.00") {
		t.Fatalf("unexpected debug list output: %q", listOut)
	}

	swOut := run("pool", "switch", "1", "--to", "2", "--dry-run")
	if !strings.Contains(swOut, "dry-run preview") || !strings.Contains(swOut, "over=true") || !strings.Contains(swOut, "debug_override=true") {
		t.Fatalf("unexpected dry-run output: %q", swOut)
	}

	clrOut := run("debug", "clear", "2")
	if !strings.Contains(clrOut, "Cleared debug traffic override for account #2") {
		t.Fatalf("unexpected clear output: %q", clrOut)
	}
}
