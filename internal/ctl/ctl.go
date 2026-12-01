package ctl

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

type Options struct {
	BaseURL     string
	PluginToken string
	APIKey      string
	EnvFile     string
	JSON        bool
	HTTPClient  *http.Client
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
}

type Client struct {
	baseURL     string
	pluginToken string
	apiKey      string
	jsonOut     bool
	httpClient  *http.Client
	in          io.Reader
	out         io.Writer
	errOut      io.Writer
}

// Run executes `cdt-pilot ctl [global-flags] <group> [action] [flags]`.
func Run(ctx context.Context, args []string, opts ...Options) error {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.Stdin == nil {
		o.Stdin = os.Stdin
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// Never forward credentials across origins on redirect.
				if len(via) > 0 && req.URL.Host != via[0].URL.Host {
					return http.ErrUseLastResponse
				}
				if len(via) >= 5 {
					return errors.New("stopped after 5 redirects")
				}
				return nil
			},
		}
	}

	fs := flag.NewFlagSet("ctl", flag.ContinueOnError)
	fs.SetOutput(o.Stderr)
	urlFlag := fs.String("url", o.BaseURL, "CDT-Pilot API base URL (default: from env/CDT_LISTEN or http://127.0.0.1:43210)")
	tokenFlag := fs.String("token", o.PluginToken, "Loopback X-Plugin-Token (default: CDT_PLUGIN_TOKEN or /etc/cdt-pilot.env)")
	apiKeyFlag := fs.String("api-key", o.APIKey, "Bearer API Key (default: CDT_API_KEY)")
	envFileFlag := fs.String("env-file", defaultEnvFile(o.EnvFile), "Optional env file to load CDT_LISTEN / CDT_PLUGIN_TOKEN from")
	jsonFlag := fs.Bool("json", o.JSON, "Print raw JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	fileEnv := loadEnvFile(*envFileFlag)
	baseURL := strings.TrimSpace(*urlFlag)
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("CDT_API_URL"))
	}
	if baseURL == "" {
		listen := strings.TrimSpace(os.Getenv("CDT_LISTEN"))
		if listen == "" {
			listen = strings.TrimSpace(fileEnv["CDT_LISTEN"])
		}
		baseURL = listenToBaseURL(listen)
	}
	explicitToken := strings.TrimSpace(*tokenFlag)
	explicitAPIKey := strings.TrimSpace(*apiKeyFlag)
	apiKey := explicitAPIKey
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("CDT_API_KEY"))
	}

	// Never send implicit local CDT_PLUGIN_TOKEN to a non-loopback remote URL,
	// and always honor an explicit --api-key over implicit env/file plugin tokens.
	pluginToken := explicitToken
	if pluginToken == "" && explicitAPIKey == "" && isLoopbackURL(baseURL) {
		pluginToken = strings.TrimSpace(os.Getenv("CDT_PLUGIN_TOKEN"))
		if pluginToken == "" {
			pluginToken = strings.TrimSpace(fileEnv["CDT_PLUGIN_TOKEN"])
		}
	}

	c := &Client{
		baseURL:     strings.TrimRight(baseURL, "/"),
		pluginToken: pluginToken,
		apiKey:      apiKey,
		jsonOut:     *jsonFlag,
		httpClient:  o.HTTPClient,
		in:          o.Stdin,
		out:         o.Stdout,
		errOut:      o.Stderr,
	}

	rest := fs.Args()
	if len(rest) == 0 || rest[0] == "help" || rest[0] == "-h" || rest[0] == "--help" {
		c.printUsage()
		return nil
	}

	switch rest[0] {
	case "status":
		return c.cmdStatus(ctx, rest[1:])
	case "setup", "init":
		return c.cmdSetup(ctx, rest[1:])
	case "config":
		return c.cmdConfig(ctx, rest[1:])
	case "account", "accounts":
		return c.cmdAccount(ctx, rest[1:])
	case "pool", "pools":
		return c.cmdPool(ctx, rest[1:])
	case "debug":
		return c.cmdDebug(ctx, rest[1:])
	case "ddns":
		return c.cmdDDNS(ctx, rest[1:])
	case "komari":
		return c.cmdKomari(ctx, rest[1:])
	case "logs", "log":
		return c.cmdLogs(ctx, rest[1:])
	case "notify":
		return c.cmdNotify(ctx, rest[1:])
	default:
		c.printUsage()
		return fmt.Errorf("unknown ctl command: %s", rest[0])
	}
}

func (c *Client) printUsage() {
	fmt.Fprint(c.out, `Usage:
  cdt-pilot ctl [--url URL] [--token TOKEN] [--api-key KEY] [--json] <command> [subcommand] [flags]

Commands:
  status                         Show all accounts, CDT traffic usage, status & public IPs
  setup    status | --password ... | --password-stdin | --generate
                                 Check or complete initial admin password setup
  config   get | set             Read or update global monitor/fuse/schedule settings
  account  list|add|delete|start|stop|refresh
  pool     list|create|eval|switch|delete
  debug    list|traffic-override|clear (requires CDT_DEBUG=1 on server)
  ddns     list|add|sync|delete
  komari   config|nodes|bindings|bind|unbind|sync
  notify   email|telegram|test
  logs     list|clear
`)
}

// --- HTTP helpers ---

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, out any) ([]byte, error) {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.pluginToken != "" {
		req.Header.Set("X-Plugin-Token", c.pluginToken)
	} else if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		var errEnv struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &errEnv) == nil && errEnv.Error.Message != "" {
			return raw, fmt.Errorf("HTTP %d (%s): %s", resp.StatusCode, errEnv.Error.Code, errEnv.Error.Message)
		}
		return raw, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return raw, err
		}
	}
	return raw, nil
}

func (c *Client) printRawJSON(raw []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		_, wErr := fmt.Fprintln(c.out, string(raw))
		return wErr
	}
	_, err := fmt.Fprintln(c.out, buf.String())
	return err
}

func (c *Client) printJSONVal(v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.out, string(raw))
	return err
}

// --- status ---

func (c *Client) cmdStatus(ctx context.Context, _ []string) error {
	var resp struct {
		SystemLastRun string `json:"system_last_run"`
		Accounts      []struct {
			ID             int64   `json:"id"`
			Remark         string  `json:"remark"`
			Region         string  `json:"region"`
			FlowUsed       float64 `json:"flow_used"`
			FlowTotal      float64 `json:"flow_total"`
			Percentage     float64 `json:"percentage"`
			InstanceStatus string  `json:"instance_status"`
			PublicIP       string  `json:"public_ip"`
			OverThreshold  bool    `json:"over_threshold"`
		} `json:"accounts"`
	}
	raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/status", nil, &resp)
	if err != nil {
		return err
	}
	if c.jsonOut {
		return c.printRawJSON(raw)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tREMARK\tREGION\tSTATUS\tUSED/TOTAL(GB)\tPCT\tPUBLIC_IP")
	for _, a := range resp.Accounts {
		mark := ""
		if a.OverThreshold {
			mark = " [OVER]"
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%.2f/%.0f\t%.1f%%%s\t%s\n",
			a.ID, dashIfEmpty(a.Remark), a.Region, a.InstanceStatus, a.FlowUsed, a.FlowTotal, a.Percentage, mark, dashIfEmpty(a.PublicIP))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	var initResp struct {
		Initialized bool `json:"initialized"`
	}
	if _, initErr := c.doJSON(ctx, http.MethodGet, "/api/v1/system/init-status", nil, &initResp); initErr == nil && !initResp.Initialized {
		fmt.Fprintln(c.errOut, `Hint: Web admin password is not initialized yet. Run "cdt-pilot ctl setup --password <pwd>" (or "--generate") to initialize.`)
	}
	return nil
}

// --- setup ---

func (c *Client) cmdSetup(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "status" {
		var resp struct {
			Initialized bool `json:"initialized"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/system/init-status", nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "initialized: %t\n", resp.Initialized)
		return nil
	}

	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(c.errOut)
	passwordFlag := fs.String("password", "", "Administrator password (>=10 chars)")
	passwordStdin := fs.Bool("password-stdin", false, "Read administrator password from stdin")
	generate := fs.Bool("generate", false, "Generate a random 20-character administrator password")
	threshold := fs.Int("threshold", 0, "Optional traffic threshold percentage (1-100)")
	apiInterval := fs.Int("api-interval", 0, "Optional API poll interval seconds (>=30)")
	shutdownMode := fs.String("shutdown-mode", "", "Optional shutdown mode: StopCharging or KeepCharging")
	tz := fs.String("timezone", "", "Optional timezone e.g. Asia/Shanghai")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sources := 0
	if *passwordFlag != "" {
		sources++
	}
	if *passwordStdin {
		sources++
	}
	if *generate {
		sources++
	}
	if sources == 0 {
		return errors.New("one of --password, --password-stdin, or --generate is required (or use: setup status)")
	}
	if sources > 1 {
		return errors.New("--password, --password-stdin, and --generate are mutually exclusive")
	}

	password := *passwordFlag
	generated := false
	if *passwordStdin {
		line, err := bufio.NewReader(c.in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read password from stdin: %w", err)
		}
		password = strings.TrimRight(line, "\r\n")
	} else if *generate {
		var err error
		password, err = generateRandomPassword(20)
		if err != nil {
			return err
		}
		generated = true
	}
	if len(password) < 10 {
		return errors.New("administrator password must be at least 10 characters")
	}

	payload := map[string]any{
		"admin_password": password,
	}
	if *threshold > 0 {
		payload["traffic_threshold"] = *threshold
	}
	if *apiInterval >= 30 {
		payload["api_interval"] = *apiInterval
	}
	if strings.TrimSpace(*shutdownMode) != "" {
		payload["shutdown_mode"] = strings.TrimSpace(*shutdownMode)
	}
	if strings.TrimSpace(*tz) != "" {
		payload["timezone"] = strings.TrimSpace(*tz)
	}

	raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/setup", payload, nil)
	if err != nil {
		return err
	}
	if c.jsonOut {
		if generated {
			var parsed map[string]any
			if json.Unmarshal(raw, &parsed) == nil && parsed != nil {
				parsed["generated_password"] = password
				return c.printJSONVal(parsed)
			}
		}
		return c.printRawJSON(raw)
	}
	fmt.Fprintln(c.out, "System initialized.")
	if generated {
		fmt.Fprintf(c.out, "Generated admin password: %s\n", password)
	}
	return nil
}

func generateRandomPassword(length int) (string, error) {
	const charset = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#$%^&*-_"
	maxIdx := big.NewInt(int64(len(charset)))
	out := make([]byte, length)
	for i := range out {
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", err
		}
		out[i] = charset[n.Int64()]
	}
	return string(out), nil
}

// --- config ---

func (c *Client) cmdConfig(ctx context.Context, args []string) error {
	sub := "get"
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}
	switch sub {
	case "get":
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, nil)
		if err != nil {
			return err
		}
		return c.printRawJSON(raw)
	case "set":
		fs := flag.NewFlagSet("config set", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		threshold := fs.Int("threshold", -1, "Traffic threshold percentage (1-100)")
		shutdownMode := fs.String("shutdown-mode", "", "StopCharging or KeepCharging")
		thresholdAction := fs.String("threshold-action", "", "stop_and_notify, isolate_network, or notify_only")
		continuousFuse := fs.String("continuous-fuse", "", "true or false")
		keepAlive := fs.String("keep-alive", "", "true or false")
		apiInterval := fs.Int("api-interval", -1, "API poll interval seconds (>=30)")
		tz := fs.String("timezone", "", "Timezone e.g. Asia/Shanghai")
		billing := fs.String("enable-billing", "", "true or false")
		dailyReport := fs.String("enable-daily-report", "", "true or false")
		dailyReportTime := fs.String("daily-report-time", "", "HH:MM")
		if err := fs.Parse(args); err != nil {
			return err
		}
		var cfg map[string]any
		if _, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
			return err
		}
		if *threshold > 0 {
			cfg["traffic_threshold"] = *threshold
		}
		if *shutdownMode != "" {
			cfg["shutdown_mode"] = *shutdownMode
		}
		if *thresholdAction != "" {
			cfg["threshold_action"] = *thresholdAction
		}
		if b, ok := parseOptionalBool(*continuousFuse); ok {
			cfg["continuous_fuse"] = b
		}
		if b, ok := parseOptionalBool(*keepAlive); ok {
			cfg["keep_alive"] = b
		}
		if *apiInterval >= 30 {
			cfg["api_interval"] = *apiInterval
		}
		if *tz != "" {
			cfg["timezone"] = *tz
		}
		if b, ok := parseOptionalBool(*billing); ok {
			cfg["enable_billing"] = b
		}
		if b, ok := parseOptionalBool(*dailyReport); ok {
			cfg["enable_daily_report"] = b
		}
		if *dailyReportTime != "" {
			cfg["daily_report_time"] = *dailyReportTime
		}
		raw, err := c.doJSON(ctx, http.MethodPut, "/api/v1/config", cfg, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, "Config updated.")
		return nil
	default:
		return fmt.Errorf("unknown config subcommand: %s (expected get|set)", sub)
	}
}

// --- account ---

func (c *Client) cmdAccount(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var cfg struct {
			Accounts []struct {
				ID             int64   `json:"id"`
				AccessKeyID    string  `json:"access_key_id"`
				RegionID       string  `json:"region_id"`
				InstanceID     string  `json:"instance_id"`
				SiteType       string  `json:"site_type"`
				MaxTraffic     float64 `json:"max_traffic"`
				TrafficUsed    float64 `json:"traffic_used"`
				InstanceStatus string  `json:"instance_status"`
				Remark         string  `json:"remark"`
			} `json:"accounts"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, &cfg)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tREMARK\tSITE\tREGION\tINSTANCE\tUSED/MAX(GB)\tSTATUS")
		for _, a := range cfg.Accounts {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%.2f/%.0f\t%s\n",
				a.ID, dashIfEmpty(a.Remark), a.SiteType, a.RegionID, dashIfEmpty(a.InstanceID), a.TrafficUsed, a.MaxTraffic, a.InstanceStatus)
		}
		return tw.Flush()

	case "add":
		fs := flag.NewFlagSet("account add", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		ak := fs.String("ak", "", "Aliyun AccessKey ID (required)")
		sk := fs.String("sk", "", "Aliyun AccessKey Secret (required)")
		region := fs.String("region", "cn-hongkong", "Region ID")
		instance := fs.String("instance", "", "ECS Instance ID")
		maxTraffic := fs.Float64("max-traffic", 200, "Monthly traffic quota in GB")
		site := fs.String("site", "china", "Aliyun site: china or international")
		remark := fs.String("remark", "", "Display remark")
		shutdownMode := fs.String("shutdown-mode", "", "Optional override: StopCharging or KeepCharging")
		keepAlive := fs.String("keep-alive", "", "Optional override: true or false")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if strings.TrimSpace(*ak) == "" || strings.TrimSpace(*sk) == "" {
			return errors.New("--ak and --sk are required")
		}
		var cfg map[string]any
		if _, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
			return err
		}
		accts, _ := cfg["accounts"].([]any)
		newAcct := map[string]any{
			"id":                0,
			"access_key_id":     strings.TrimSpace(*ak),
			"access_key_secret": strings.TrimSpace(*sk),
			"region_id":         strings.TrimSpace(*region),
			"instance_id":       strings.TrimSpace(*instance),
			"max_traffic":       *maxTraffic,
			"site_type":         strings.TrimSpace(*site),
			"remark":            strings.TrimSpace(*remark),
			"shutdown_mode":     strings.TrimSpace(*shutdownMode),
		}
		if b, ok := parseOptionalBool(*keepAlive); ok {
			newAcct["keep_alive"] = b
		}
		cfg["accounts"] = append(accts, newAcct)
		raw, err := c.doJSON(ctx, http.MethodPut, "/api/v1/config", cfg, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Account added (%s / %s).\n", *region, dashIfEmpty(*instance))
		return nil

	case "delete", "rm":
		if len(rest) < 1 {
			return errors.New("usage: account delete <id>")
		}
		targetID, err := strconv.ParseInt(rest[0], 10, 64)
		if err != nil || targetID <= 0 {
			return errors.New("invalid account id")
		}
		var cfg map[string]any
		if _, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
			return err
		}
		accts, _ := cfg["accounts"].([]any)
		filtered := make([]any, 0, len(accts))
		removed := false
		for _, item := range accts {
			m, ok := item.(map[string]any)
			if ok && int64(asFloat(m["id"])) == targetID {
				removed = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !removed {
			return fmt.Errorf("account #%d not found", targetID)
		}
		cfg["accounts"] = filtered
		raw, err := c.doJSON(ctx, http.MethodPut, "/api/v1/config", cfg, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Account #%d deleted.\n", targetID)
		return nil

	case "start", "stop":
		if len(rest) < 1 {
			return fmt.Errorf("usage: account %s <id>", sub)
		}
		raw, err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/accounts/%s/actions/%s", rest[0], sub), map[string]any{}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Queued %s for account #%s.\n", sub, rest[0])
		return nil

	case "refresh":
		endpoint := "/api/v1/accounts/refresh"
		if len(rest) > 0 && rest[0] != "all" {
			endpoint = fmt.Sprintf("/api/v1/accounts/%s/refresh", rest[0])
		}
		raw, err := c.doJSON(ctx, http.MethodPost, endpoint, map[string]any{}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, "Refresh queued.")
		return nil

	default:
		return fmt.Errorf("unknown account subcommand: %s", sub)
	}
}

// --- pool ---

func (c *Client) cmdPool(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var resp struct {
			Pools []struct {
				ID              int64  `json:"id"`
				Name            string `json:"name"`
				Mode            string `json:"mode"`
				Enabled         bool   `json:"enabled"`
				ActiveAccountID int64  `json:"active_account_id"`
				GlobalFused     bool   `json:"global_fused"`
				Members         []struct {
					AccountID  int64 `json:"account_id"`
					ShiftValue int   `json:"shift_value"`
				} `json:"members"`
			} `json:"pools"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/pilot/pools", nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tMODE\tENABLED\tACTIVE\tFUSED\tMEMBERS")
		for _, p := range resp.Pools {
			ids := make([]string, 0, len(p.Members))
			for _, m := range p.Members {
				if p.Mode == "shift" {
					ids = append(ids, fmt.Sprintf("#%d(%d)", m.AccountID, m.ShiftValue))
				} else {
					ids = append(ids, fmt.Sprintf("#%d", m.AccountID))
				}
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%v\t#%d\t%v\t%s\n",
				p.ID, p.Name, p.Mode, p.Enabled, p.ActiveAccountID, p.GlobalFused, strings.Join(ids, " -> "))
		}
		return tw.Flush()

	case "create":
		fs := flag.NewFlagSet("pool create", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		name := fs.String("name", "", "Pool name (required)")
		mode := fs.String("mode", "relay", "relay | balance | shift")
		membersSpec := fs.String("members", "", "Comma-separated account IDs, optionally id:shiftValue (e.g. 1:12,2:12)")
		balInterval := fs.Int("balance-interval", 3, "Balance eval interval in hours (1/3/6/12/24)")
		balDelta := fs.Float64("balance-delta", 10, "Balance switch delta in GB")
		shiftPeriod := fs.String("shift-period", "daily", "daily | monthly")
		probePort := fs.Int("probe-port", 0, "Optional TCP readiness probe port")
		maxFail := fs.Int("max-failures", 3, "Consecutive start failures before failover")
		stopStandby := fs.Bool("stop-standby", true, "Stop standby instances after switch")
		enabled := fs.Bool("enabled", true, "Enable pool scheduling")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		members, err := parsePoolMembers(*membersSpec)
		if err != nil {
			return err
		}
		payload := map[string]any{
			"name":                   strings.TrimSpace(*name),
			"mode":                   strings.TrimSpace(*mode),
			"enabled":                *enabled,
			"balance_interval_hours": *balInterval,
			"balance_delta_gb":       *balDelta,
			"shift_period":           strings.TrimSpace(*shiftPeriod),
			"stop_standby":           *stopStandby,
			"max_start_failures":     *maxFail,
			"probe_port":             *probePort,
			"members":                members,
		}
		var out struct {
			ID int64 `json:"id"`
		}
		raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/pilot/pools", payload, &out)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Pool created (id=%d).\n", out.ID)
		return nil

	case "eval", "evaluate":
		if len(rest) < 1 {
			return errors.New("usage: pool eval <id>")
		}
		raw, err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/pilot/pools/%s/evaluate", rest[0]), map[string]any{}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Pool #%s evaluation queued.\n", rest[0])
		return nil

	case "switch":
		if len(rest) < 1 || strings.HasPrefix(rest[0], "-") {
			return errors.New("usage: pool switch <pool_id> --to <account_id> [--dry-run]")
		}
		poolID := rest[0]
		fs := flag.NewFlagSet("pool switch", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		toAcct := fs.Int64("to", 0, "Target account ID in pool (required)")
		dryRun := fs.Bool("dry-run", false, "Preview cutover readiness without starting/stopping VMs or writing DNS")
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		if *toAcct <= 0 {
			return errors.New("--to <account_id> is required")
		}
		var out struct {
			DryRun  bool `json:"dry_run"`
			Preview struct {
				PoolID              int64    `json:"pool_id"`
				PoolName            string   `json:"pool_name"`
				CurrentActiveID     int64    `json:"current_active_id"`
				TargetAccountID     int64    `json:"target_account_id"`
				TargetStatus        string   `json:"target_status"`
				TargetTrafficUsedGB float64  `json:"target_traffic_used_gb"`
				TargetMaxTrafficGB  float64  `json:"target_max_traffic_gb"`
				TargetOverThreshold bool     `json:"target_over_threshold"`
				ProbePort           int      `json:"probe_port"`
				StopStandby         bool     `json:"stop_standby"`
				DebugOverrideActive bool     `json:"debug_override_active"`
				BoundDDNS           []string `json:"bound_ddns"`
				Warnings            []string `json:"warnings"`
			} `json:"preview"`
		}
		raw, err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/pilot/pools/%s/switch", poolID), map[string]any{
			"target_account_id": *toAcct,
			"dry_run":           *dryRun,
		}, &out)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		p := out.Preview
		mode := "queued"
		if out.DryRun {
			mode = "dry-run preview"
		}
		fmt.Fprintf(c.out, "Pool #%d (%s) switch #%d -> #%d (%s): target_status=%s traffic=%.2f/%.0fGB over=%v probe_port=%d stop_standby=%v debug_override=%v\n",
			p.PoolID, p.PoolName, p.CurrentActiveID, p.TargetAccountID, mode, p.TargetStatus, p.TargetTrafficUsedGB, p.TargetMaxTrafficGB, p.TargetOverThreshold, p.ProbePort, p.StopStandby, p.DebugOverrideActive)
		if len(p.BoundDDNS) > 0 {
			fmt.Fprintf(c.out, "  DDNS: %s\n", strings.Join(p.BoundDDNS, ", "))
		}
		for _, w := range p.Warnings {
			fmt.Fprintf(c.out, "  Warning: %s\n", w)
		}
		return nil

	case "delete", "rm":
		if len(rest) < 1 {
			return errors.New("usage: pool delete <id>")
		}
		raw, err := c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/pilot/pools/%s", rest[0]), nil, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Pool #%s deleted.\n", rest[0])
		return nil

	default:
		return fmt.Errorf("unknown pool subcommand: %s", sub)
	}
}

// --- debug (requires CDT_DEBUG=1 on server) ---

func (c *Client) cmdDebug(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var resp struct {
			Overrides []struct {
				AccountID     int64     `json:"account_id"`
				TrafficUsedGB float64   `json:"traffic_used_gb"`
				ExpiresAt     time.Time `json:"expires_at"`
			} `json:"overrides"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/pilot/debug/traffic-overrides", nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ACCOUNT\tOVERRIDE_USED(GB)\tEXPIRES_AT")
		for _, o := range resp.Overrides {
			fmt.Fprintf(tw, "#%d\t%.2f\t%s\n", o.AccountID, o.TrafficUsedGB, o.ExpiresAt.Local().Format("15:04:05"))
		}
		return tw.Flush()

	case "traffic-override":
		if len(rest) < 1 || strings.HasPrefix(rest[0], "-") {
			return errors.New("usage: debug traffic-override <account_id> --gb <float> [--ttl 600]")
		}
		acctID := rest[0]
		fs := flag.NewFlagSet("debug traffic-override", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		gb := fs.Float64("gb", -1, "Simulated traffic_used in GB (>= 0, required)")
		ttl := fs.Int("ttl", 600, "Override TTL in seconds (default 600, max 3600)")
		if err := fs.Parse(rest[1:]); err != nil {
			return err
		}
		if *gb < 0 {
			return errors.New("--gb >= 0 is required")
		}
		raw, err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/pilot/debug/accounts/%s/traffic-override", acctID), map[string]any{
			"traffic_used_gb": *gb,
			"ttl_seconds":     *ttl,
		}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Debug traffic override set for account #%s (%.2f GB, ttl=%ds).\n", acctID, *gb, *ttl)
		return nil

	case "clear":
		endpoint := "/api/v1/pilot/debug/traffic-overrides"
		msg := "Cleared all debug traffic overrides."
		if len(rest) > 0 && rest[0] != "all" {
			endpoint = fmt.Sprintf("/api/v1/pilot/debug/accounts/%s/traffic-override", rest[0])
			msg = fmt.Sprintf("Cleared debug traffic override for account #%s.", rest[0])
		}
		raw, err := c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, msg)
		return nil

	default:
		return fmt.Errorf("unknown debug subcommand: %s (expected list|traffic-override|clear)", sub)
	}
}

// --- ddns ---

func (c *Client) cmdDDNS(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var resp struct {
			Records []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				RecordType string `json:"record_type"`
				TargetType string `json:"target_type"`
				TargetID   int64  `json:"target_id"`
				TTL        int    `json:"ttl"`
				Proxied    bool   `json:"proxied"`
				Enabled    bool   `json:"enabled"`
				LastIP     string `json:"last_ip"`
				LastError  string `json:"last_error"`
			} `json:"records"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/pilot/ddns", nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tTYPE\tTARGET\tENABLED\tLAST_IP\tERROR")
		for _, r := range resp.Records {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s:#%d\t%v\t%s\t%s\n",
				r.ID, r.Name, r.RecordType, r.TargetType, r.TargetID, r.Enabled, dashIfEmpty(r.LastIP), dashIfEmpty(r.LastError))
		}
		return tw.Flush()

	case "add":
		fs := flag.NewFlagSet("ddns add", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		name := fs.String("name", "", "DNS record FQDN (required)")
		zone := fs.String("zone", "", "Cloudflare Zone ID (required)")
		cfToken := fs.String("token", "", "Cloudflare API Token (required)")
		target := fs.String("target", "", "Binding target: pool:<id> or account:<id> (required)")
		recType := fs.String("type", "A", "A or AAAA")
		ttl := fs.Int("ttl", 60, "DNS TTL in seconds")
		proxied := fs.Bool("proxied", false, "Cloudflare orange cloud proxy")
		probePort := fs.Int("probe-port", 0, "Optional TCP readiness probe port")
		enabled := fs.Bool("enabled", true, "Enable DDNS sync")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		tType, tID, err := parseTargetSpec(*target)
		if err != nil {
			return err
		}
		payload := map[string]any{
			"name":        strings.TrimSpace(*name),
			"zone_id":     strings.TrimSpace(*zone),
			"api_token":   strings.TrimSpace(*cfToken),
			"record_type": strings.ToUpper(strings.TrimSpace(*recType)),
			"ttl":         *ttl,
			"proxied":     *proxied,
			"probe_port":  *probePort,
			"target_type": tType,
			"target_id":   tID,
			"enabled":     *enabled,
		}
		var out struct {
			ID int64 `json:"id"`
		}
		raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/pilot/ddns", payload, &out)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "DDNS record created (id=%d).\n", out.ID)
		return nil

	case "sync":
		if len(rest) < 1 {
			return errors.New("usage: ddns sync <id>")
		}
		raw, err := c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/v1/pilot/ddns/%s/sync", rest[0]), map[string]any{}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "DDNS record #%s synced.\n", rest[0])
		return nil

	case "delete", "rm":
		if len(rest) < 1 {
			return errors.New("usage: ddns delete <id>")
		}
		raw, err := c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/pilot/ddns/%s", rest[0]), nil, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "DDNS record #%s deleted.\n", rest[0])
		return nil

	default:
		return fmt.Errorf("unknown ddns subcommand: %s", sub)
	}
}

// --- komari ---

func (c *Client) cmdKomari(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"config"}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "config":
		fs := flag.NewFlagSet("komari config", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		baseURL := fs.String("url", "", "Komari base URL e.g. http://127.0.0.1:25774")
		apiKey := fs.String("api-key", "", "Komari Admin API Key")
		enabled := fs.String("enabled", "", "true or false")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		var cfg map[string]any
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/pilot/komari/config", nil, &cfg)
		if err != nil {
			return err
		}
		if *baseURL == "" && *apiKey == "" && *enabled == "" {
			return c.printRawJSON(raw)
		}
		if *baseURL != "" {
			cfg["base_url"] = *baseURL
		}
		if *apiKey != "" {
			cfg["api_key"] = *apiKey
		}
		if b, ok := parseOptionalBool(*enabled); ok {
			cfg["enabled"] = b
		}
		delete(cfg, "api_key_configured")
		raw2, err := c.doJSON(ctx, http.MethodPut, "/api/v1/pilot/komari/config", cfg, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw2)
		}
		fmt.Fprintln(c.out, "Komari config saved.")
		return nil

	case "nodes":
		var resp struct {
			Nodes []struct {
				UUID string `json:"uuid"`
				Name string `json:"name"`
			} `json:"nodes"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/pilot/komari/nodes", nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "UUID\tNAME")
		for _, n := range resp.Nodes {
			fmt.Fprintf(tw, "%s\t%s\n", n.UUID, n.Name)
		}
		return tw.Flush()

	case "bindings":
		var resp struct {
			Bindings []struct {
				AccountID    int64   `json:"account_id"`
				NodeUUID     string  `json:"node_uuid"`
				NodeName     string  `json:"node_name"`
				SyncLimit    bool    `json:"sync_limit"`
				Enabled      bool    `json:"enabled"`
				LastSyncedGB float64 `json:"last_synced_gb"`
				LastError    string  `json:"last_error"`
			} `json:"bindings"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/pilot/komari/bindings", nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ACCOUNT\tNODE_UUID\tNODE_NAME\tSYNC_LIMIT\tLAST_GB\tERROR")
		for _, b := range resp.Bindings {
			fmt.Fprintf(tw, "#%d\t%s\t%s\t%v\t%.2f\t%s\n",
				b.AccountID, b.NodeUUID, dashIfEmpty(b.NodeName), b.SyncLimit, b.LastSyncedGB, dashIfEmpty(b.LastError))
		}
		return tw.Flush()

	case "bind":
		fs := flag.NewFlagSet("komari bind", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		acct := fs.Int64("account", 0, "CDT account ID (required)")
		node := fs.String("node", "", "Komari node UUID (required)")
		nodeName := fs.String("name", "", "Optional Komari node display name")
		syncLimit := fs.Bool("sync-limit", true, "Sync monthly outbound limit")
		enabled := fs.Bool("enabled", true, "Enable binding")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		payload := map[string]any{
			"account_id": *acct,
			"node_uuid":  strings.TrimSpace(*node),
			"node_name":  strings.TrimSpace(*nodeName),
			"sync_limit": *syncLimit,
			"enabled":    *enabled,
		}
		raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/pilot/komari/bindings", payload, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Bound account #%d -> Komari node %s.\n", *acct, *node)
		return nil

	case "unbind":
		if len(rest) < 1 {
			return errors.New("usage: komari unbind <account_id>")
		}
		raw, err := c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/pilot/komari/bindings/%s", rest[0]), nil, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Unbound account #%s.\n", rest[0])
		return nil

	case "sync":
		raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/pilot/komari/sync", map[string]any{}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, "Komari calibration synced.")
		return nil

	default:
		return fmt.Errorf("unknown komari subcommand: %s", sub)
	}
}

// --- notify ---

func (c *Client) cmdNotify(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: notify <email|telegram|test> ...")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "test":
		if len(rest) < 1 {
			return errors.New("usage: notify test <email|telegram|webhook>")
		}
		raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/notifications/test/"+rest[0], map[string]any{}, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintf(c.out, "Test notification queued for channel %s.\n", rest[0])
		return nil

	case "email":
		fs := flag.NewFlagSet("notify email", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		enabled := fs.String("enabled", "", "true or false")
		to := fs.String("to", "", "Recipient email")
		host := fs.String("host", "", "SMTP host")
		port := fs.Int("port", 0, "SMTP port")
		user := fs.String("user", "", "SMTP username")
		pass := fs.String("pass", "", "SMTP password")
		sec := fs.String("security", "", "ssl | tls | none")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		var cfg map[string]any
		if _, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
			return err
		}
		notifs, _ := cfg["notifications"].(map[string]any)
		email, _ := notifs["email"].(map[string]any)
		if b, ok := parseOptionalBool(*enabled); ok {
			email["enabled"] = b
		}
		if *to != "" {
			email["to"] = *to
		}
		if *host != "" {
			email["host"] = *host
		}
		if *port > 0 {
			email["port"] = *port
		}
		if *user != "" {
			email["username"] = *user
		}
		if *pass != "" {
			email["password"] = *pass
		}
		if *sec != "" {
			email["security"] = *sec
		}
		raw, err := c.doJSON(ctx, http.MethodPut, "/api/v1/config", cfg, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, "Email notification settings saved.")
		return nil

	case "telegram":
		fs := flag.NewFlagSet("notify telegram", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		enabled := fs.String("enabled", "", "true or false")
		token := fs.String("token", "", "Telegram Bot Token")
		chatID := fs.String("chat-id", "", "Telegram Chat ID")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		var cfg map[string]any
		if _, err := c.doJSON(ctx, http.MethodGet, "/api/v1/config", nil, &cfg); err != nil {
			return err
		}
		notifs, _ := cfg["notifications"].(map[string]any)
		tg, _ := notifs["telegram"].(map[string]any)
		if b, ok := parseOptionalBool(*enabled); ok {
			tg["enabled"] = b
		}
		if *token != "" {
			tg["token"] = *token
		}
		if *chatID != "" {
			tg["chat_id"] = *chatID
		}
		raw, err := c.doJSON(ctx, http.MethodPut, "/api/v1/config", cfg, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, "Telegram notification settings saved.")
		return nil

	default:
		return fmt.Errorf("unknown notify subcommand: %s", sub)
	}
}

// --- logs ---

func (c *Client) cmdLogs(ctx context.Context, args []string) error {
	sub := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "list":
		fs := flag.NewFlagSet("logs list", flag.ContinueOnError)
		fs.SetOutput(c.errOut)
		tab := fs.String("tab", "action", "action or heartbeat")
		limit := fs.Int("limit", 30, "Max entries")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		var resp struct {
			Logs []struct {
				Type      string    `json:"type"`
				Message   string    `json:"message"`
				CreatedAt time.Time `json:"created_at"`
			} `json:"logs"`
		}
		raw, err := c.doJSON(ctx, http.MethodGet, fmt.Sprintf("/api/v1/logs?tab=%s&limit=%d", *tab, *limit), nil, &resp)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		for _, item := range resp.Logs {
			fmt.Fprintf(c.out, "%s [%s] %s\n", item.CreatedAt.Local().Format("2006-01-02 15:04:05"), item.Type, item.Message)
		}
		return nil
	case "clear":
		raw, err := c.doJSON(ctx, http.MethodDelete, "/api/v1/logs", nil, nil)
		if err != nil {
			return err
		}
		if c.jsonOut {
			return c.printRawJSON(raw)
		}
		fmt.Fprintln(c.out, "Logs cleared.")
		return nil
	default:
		return fmt.Errorf("unknown logs subcommand: %s", sub)
	}
}

// --- utilities ---

func defaultEnvFile(v string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return "/etc/cdt-pilot.env"
}

func loadEnvFile(path string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(path) == "" {
		return out
	}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	return out
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func listenToBaseURL(listen string) string {
	listen = strings.TrimSpace(listen)
	if listen == "" {
		return "http://127.0.0.1:43210"
	}
	if strings.HasPrefix(listen, "http://") || strings.HasPrefix(listen, "https://") {
		return listen
	}
	if strings.HasPrefix(listen, ":") {
		return "http://127.0.0.1" + listen
	}
	host, port, err := net.SplitHostPort(listen)
	if err == nil {
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		return "http://" + net.JoinHostPort(host, port)
	}
	return "http://" + listen
}

func parseOptionalBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true, true
	case "false", "0", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func parsePoolMembers(spec string) ([]map[string]any, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, errors.New("--members is required (e.g. 1,2 or 1:12,2:12)")
	}
	parts := strings.Split(spec, ",")
	out := make([]map[string]any, 0, len(parts))
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		idStr, shiftStr, hasShift := strings.Cut(part, ":")
		id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("invalid member account id: %q", part)
		}
		shift := 12
		if hasShift {
			s, err := strconv.Atoi(strings.TrimSpace(shiftStr))
			if err != nil || s <= 0 {
				return nil, fmt.Errorf("invalid shift value in %q", part)
			}
			shift = s
		}
		out = append(out, map[string]any{
			"account_id":  id,
			"position":    i,
			"shift_value": shift,
		})
	}
	if len(out) == 0 {
		return nil, errors.New("--members must contain at least one account ID")
	}
	return out, nil
}

func parseTargetSpec(spec string) (string, int64, error) {
	tType, idStr, ok := strings.Cut(strings.TrimSpace(spec), ":")
	if !ok {
		return "", 0, errors.New("--target must be pool:<id> or account:<id>")
	}
	tType = strings.ToLower(strings.TrimSpace(tType))
	if tType != "pool" && tType != "account" {
		return "", 0, fmt.Errorf("unsupported target type %q (expected pool or account)", tType)
	}
	id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
	if err != nil || id <= 0 {
		return "", 0, fmt.Errorf("invalid target id in %q", spec)
	}
	return tType, id, nil
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func asFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}
