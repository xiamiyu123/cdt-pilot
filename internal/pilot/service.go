package pilot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/aliyun"
	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/komari"
	"github.com/wang4386/CDT-Monitor/internal/notify"
	"github.com/wang4386/CDT-Monitor/internal/pool"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

type TrafficOverride struct {
	AccountID     int64     `json:"account_id"`
	TrafficUsedGB float64   `json:"traffic_used_gb"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type SwitchPreview struct {
	PoolID              int64    `json:"pool_id"`
	PoolName            string   `json:"pool_name"`
	Mode                string   `json:"mode"`
	CurrentActiveID     int64    `json:"current_active_id"`
	TargetAccountID     int64    `json:"target_account_id"`
	TargetStatus        string   `json:"target_status"`
	TargetTrafficUsedGB float64  `json:"target_traffic_used_gb"`
	TargetMaxTrafficGB  float64  `json:"target_max_traffic_gb"`
	TargetOverThreshold bool     `json:"target_over_threshold"`
	RequiredIPv4        bool     `json:"required_ipv4"`
	RequiredIPv6        bool     `json:"required_ipv6"`
	ProbePort           int      `json:"probe_port"`
	StopStandby         bool     `json:"stop_standby"`
	DebugOverrideActive bool     `json:"debug_override_active"`
	BoundDDNS           []string `json:"bound_ddns"`
	Warnings            []string `json:"warnings"`
}

type Service struct {
	store      *store.Store
	aliyun     *aliyun.Client
	ddnsClient *ddns.CloudflareClient
	komari     *komari.Client
	poolEngine *pool.Engine
	logger     *slog.Logger
	ownerID    string

	lockMu           sync.Mutex
	poolLocks        map[int64]*sync.Mutex
	poolCancels      map[int64]context.CancelFunc
	debugMu          sync.RWMutex
	trafficOverrides map[int64]TrafficOverride
}

func NewService(st *store.Store, ali *aliyun.Client, logger *slog.Logger) *Service {
	host, _ := os.Hostname()
	s := &Service{
		store:            st,
		aliyun:           ali,
		ddnsClient:       ddns.NewCloudflareClient(),
		komari:           komari.NewClient(),
		logger:           logger,
		ownerID:          fmt.Sprintf("pilot-%s-%d", host, os.Getpid()),
		poolLocks:        make(map[int64]*sync.Mutex),
		poolCancels:      make(map[int64]context.CancelFunc),
		trafficOverrides: make(map[int64]TrafficOverride),
	}
	s.poolEngine = pool.NewEngine(s)
	return s
}

// DebugEnabled returns true only when CDT_DEBUG is explicitly enabled.
func (s *Service) DebugEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CDT_DEBUG"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func (s *Service) SetTrafficOverride(accountID int64, usedGB float64, ttl time.Duration) (TrafficOverride, error) {
	if accountID <= 0 {
		return TrafficOverride{}, errors.New("account_id must be positive")
	}
	if usedGB < 0 || math.IsNaN(usedGB) || math.IsInf(usedGB, 0) {
		return TrafficOverride{}, errors.New("traffic_used_gb must be >= 0")
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if ttl > 60*time.Minute {
		ttl = 60 * time.Minute
	}
	ov := TrafficOverride{
		AccountID:     accountID,
		TrafficUsedGB: usedGB,
		ExpiresAt:     time.Now().Add(ttl),
	}
	s.debugMu.Lock()
	s.trafficOverrides[accountID] = ov
	s.debugMu.Unlock()
	return ov, nil
}

func (s *Service) ClearTrafficOverride(accountID int64) {
	s.debugMu.Lock()
	defer s.debugMu.Unlock()
	if accountID <= 0 {
		clear(s.trafficOverrides)
		return
	}
	delete(s.trafficOverrides, accountID)
}

func (s *Service) ListTrafficOverrides() []TrafficOverride {
	now := time.Now()
	s.debugMu.Lock()
	for id, ov := range s.trafficOverrides {
		if !ov.ExpiresAt.After(now) {
			delete(s.trafficOverrides, id)
		}
	}
	out := make([]TrafficOverride, 0, len(s.trafficOverrides))
	for _, ov := range s.trafficOverrides {
		out = append(out, ov)
	}
	s.debugMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].AccountID < out[j].AccountID })
	return out
}

func (s *Service) activeTrafficOverride(accountID int64) (TrafficOverride, bool) {
	if !s.DebugEnabled() {
		return TrafficOverride{}, false
	}
	now := time.Now()
	s.debugMu.RLock()
	ov, ok := s.trafficOverrides[accountID]
	s.debugMu.RUnlock()
	if !ok || !ov.ExpiresAt.After(now) {
		return TrafficOverride{}, false
	}
	return ov, true
}

func (s *Service) lockForPool(poolID int64) *sync.Mutex {
	s.lockMu.Lock()
	defer s.lockMu.Unlock()
	m, ok := s.poolLocks[poolID]
	if !ok {
		m = &sync.Mutex{}
		s.poolLocks[poolID] = m
	}
	return m
}

// CancelPool cancels any in-flight evaluation for poolID (e.g., when disabled or deleted).
func (s *Service) CancelPool(poolID int64) {
	s.lockMu.Lock()
	cancel, ok := s.poolCancels[poolID]
	s.lockMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
}

func (s *Service) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.Tick(ctx)
			}
		}
	}()
}

func (s *Service) Tick(ctx context.Context) {
	acquired, err := s.store.AcquireLease(ctx, "pilot-scheduler", s.ownerID, 90*time.Second)
	if err != nil || !acquired {
		return
	}
	if err := s.EvaluateAllPools(ctx); err != nil {
		s.logger.Warn("pilot pool evaluation error", "error", err)
	}
	if err := s.SyncStandaloneDDNS(ctx); err != nil {
		s.logger.Warn("pilot standalone ddns sync error", "error", err)
	}
	if err := s.SyncKomariBindings(ctx, false); err != nil {
		s.logger.Warn("pilot komari sync error", "error", err)
	}
}

func (s *Service) EvaluateAllPools(ctx context.Context) error {
	pools, err := s.store.ListPools(ctx)
	if err != nil {
		return err
	}
	for _, p := range pools {
		if !p.Enabled {
			continue
		}
		// Reserve ample budget for multiple candidates (90s/candidate) + cleanup + persistence.
		poolCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if _, err := s.EvaluatePool(poolCtx, p.ID); err != nil {
			s.logger.Warn("evaluate pool failed", "pool_id", p.ID, "pool", p.Name, "error", err)
		}
		cancel()
	}
	return nil
}

// EvaluatePoolAsync triggers pool evaluation in the background so HTTP WriteTimeout (30s)
// never cancels an in-progress ECS boot/handoff sequence.
func (s *Service) EvaluatePoolAsync(poolID int64) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		if _, err := s.EvaluatePool(ctx, poolID); err != nil {
			s.logger.Warn("async evaluate pool failed", "pool_id", poolID, "error", err)
		}
	}()
}

func (s *Service) loadPoolSnapshot(ctx context.Context, poolID int64) (*pool.Pool, *time.Location, []ddns.RecordConfig, map[int64]bool, error) {
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	loc, locErr := time.LoadLocation(cfg.Timezone)
	if locErr != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	pools, err := s.store.ListPools(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	var target *pool.Pool
	for i := range pools {
		if pools[i].ID == poolID {
			target = &pools[i]
			break
		}
	}
	if target == nil {
		return nil, nil, nil, nil, fmt.Errorf("pool %d not found", poolID)
	}

	acctMap := make(map[int64]domain.Account, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		acctMap[a.ID] = a
	}

	// Filter out soft-deleted accounts; require UpdatedAt != 0 so unpolled accounts are never treated as 0 GB.
	liveMembers := make([]pool.Member, 0, len(target.Members))
	overridden := make(map[int64]bool)
	for _, m := range target.Members {
		a, ok := acctMap[m.AccountID]
		if !ok {
			continue
		}
		m.TrafficKnown = !a.UpdatedAt.IsZero()
		m.TrafficUsed = a.TrafficUsed
		if ov, hasOv := s.activeTrafficOverride(m.AccountID); hasOv {
			m.TrafficUsed = ov.TrafficUsedGB
			m.TrafficKnown = true
			overridden[m.AccountID] = true
		}
		m.MaxTraffic = a.MaxTraffic
		m.Status = a.InstanceStatus
		m.PublicIP = a.PublicIP
		m.PublicIPv6 = a.PublicIPv6
		m.ShutdownMode = a.ShutdownMode
		if m.ShutdownMode == "" {
			m.ShutdownMode = cfg.ShutdownMode
		}
		if m.TrafficKnown && a.MaxTraffic > 0 && (m.TrafficUsed/a.MaxTraffic)*100 >= float64(cfg.TrafficThreshold) {
			m.OverThreshold = true
		}
		liveMembers = append(liveMembers, m)
	}
	target.Members = liveMembers

	// Inspect bound enabled DDNS records to determine required address families (A/AAAA) & inherited ProbePort.
	var boundDDNS []ddns.RecordConfig
	if s.isDDNSEnabled(ctx) {
		if recs, rErr := s.store.ListPilotDDNSRecords(ctx, false); rErr == nil {
			for _, rec := range recs {
				if !rec.Enabled || rec.TargetType != "pool" || rec.TargetID != target.ID {
					continue
				}
				boundDDNS = append(boundDDNS, rec)
				if rec.RecordType == "A" {
					target.RequiredIPv4 = true
				} else if rec.RecordType == "AAAA" {
					target.RequiredIPv6 = true
				}
				if target.ProbePort == 0 && rec.ProbePort > 0 {
					target.ProbePort = rec.ProbePort
				}
			}
		}
	}
	return target, loc, boundDDNS, overridden, nil
}

func (s *Service) EvaluatePool(ctx context.Context, poolID int64) (pool.Result, error) {
	mu := s.lockForPool(poolID)
	mu.Lock()
	defer mu.Unlock()

	if !s.isPoolsEnabled(ctx) {
		return pool.Result{}, errors.New("多账号流量池轮换扩展尚未启用")
	}

	evalCtx, evalCancel := context.WithCancel(ctx)
	s.lockMu.Lock()
	s.poolCancels[poolID] = evalCancel
	s.lockMu.Unlock()
	defer func() {
		evalCancel()
		s.lockMu.Lock()
		delete(s.poolCancels, poolID)
		s.lockMu.Unlock()
	}()

	target, loc, _, _, err := s.loadPoolSnapshot(evalCtx, poolID)
	if err != nil {
		return pool.Result{}, err
	}
	if !target.Enabled {
		return pool.Result{ActiveAccountID: target.ActiveAccountID, Action: "none"}, nil
	}

	prevActive := target.ActiveAccountID
	res, err := s.poolEngine.Evaluate(evalCtx, *target, time.Now().In(loc))
	switched := res.ActiveAccountID != prevActive && res.ActiveAccountID != 0
	// Persist outcome using a bounded fresh context so an expired evalCtx never loses failure counts or state.
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer saveCancel()
	if saveErr := s.store.UpdatePoolRuntime(saveCtx, target.ID, res, switched); saveErr != nil {
		s.logger.Warn("save pool runtime failed", "pool_id", target.ID, "error", saveErr)
	}
	if res.Message != "" {
		_ = s.store.AddLog(saveCtx, "info", fmt.Sprintf("[Pool:%s] %s", target.Name, res.Message))
	}
	return res, err
}

func (s *Service) DryRunSwitchPool(ctx context.Context, poolID, targetAccountID int64) (SwitchPreview, error) {
	if targetAccountID <= 0 {
		return SwitchPreview{}, errors.New("target_account_id must be positive")
	}
	target, _, boundDDNS, overridden, err := s.loadPoolSnapshot(ctx, poolID)
	if err != nil {
		return SwitchPreview{}, err
	}
	var member *pool.Member
	for i := range target.Members {
		if target.Members[i].AccountID == targetAccountID {
			member = &target.Members[i]
			break
		}
	}
	if member == nil {
		return SwitchPreview{}, fmt.Errorf("account %d is not a live member of pool %d", targetAccountID, poolID)
	}

	ddnsNames := make([]string, 0, len(boundDDNS))
	for _, rec := range boundDDNS {
		ddnsNames = append(ddnsNames, fmt.Sprintf("%s (%s)", rec.Name, rec.RecordType))
	}
	warnings := make([]string, 0)
	if target.ActiveAccountID == targetAccountID && member.Status == "Running" {
		warnings = append(warnings, "目标账号已是当前运行中的当班机器")
	}
	if member.OverThreshold {
		warnings = append(warnings, "目标账号当前流量已达到阈值")
	}
	if !member.TrafficKnown {
		warnings = append(warnings, "目标账号尚未轮询过流量")
	}
	if member.Status == "Running" {
		if target.RequiredIPv4 && member.PublicIP == "" {
			warnings = append(warnings, "目标账号缺少所需 IPv4 地址")
		}
		if target.RequiredIPv6 && member.PublicIPv6 == "" {
			warnings = append(warnings, "目标账号缺少所需 IPv6 地址")
		}
	}

	return SwitchPreview{
		PoolID:              target.ID,
		PoolName:            target.Name,
		Mode:                target.Mode,
		CurrentActiveID:     target.ActiveAccountID,
		TargetAccountID:     member.AccountID,
		TargetStatus:        member.Status,
		TargetTrafficUsedGB: member.TrafficUsed,
		TargetMaxTrafficGB:  member.MaxTraffic,
		TargetOverThreshold: member.OverThreshold,
		RequiredIPv4:        target.RequiredIPv4,
		RequiredIPv6:        target.RequiredIPv6,
		ProbePort:           target.ProbePort,
		StopStandby:         target.StopStandby,
		DebugOverrideActive: len(overridden) > 0,
		BoundDDNS:           ddnsNames,
		Warnings:            warnings,
	}, nil
}

func (s *Service) SwitchPoolAsync(poolID, targetAccountID int64) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		if _, err := s.SwitchPool(ctx, poolID, targetAccountID); err != nil {
			s.logger.Warn("async switch pool failed", "pool_id", poolID, "target_account_id", targetAccountID, "error", err)
		}
	}()
}

func (s *Service) SwitchPool(ctx context.Context, poolID, targetAccountID int64) (pool.Result, error) {
	mu := s.lockForPool(poolID)
	mu.Lock()
	defer mu.Unlock()

	if !s.isPoolsEnabled(ctx) {
		return pool.Result{}, errors.New("多账号流量池轮换扩展尚未启用")
	}

	evalCtx, evalCancel := context.WithCancel(ctx)
	s.lockMu.Lock()
	s.poolCancels[poolID] = evalCancel
	s.lockMu.Unlock()
	defer func() {
		evalCancel()
		s.lockMu.Lock()
		delete(s.poolCancels, poolID)
		s.lockMu.Unlock()
	}()

	target, _, _, _, err := s.loadPoolSnapshot(evalCtx, poolID)
	if err != nil {
		return pool.Result{}, err
	}

	prevActive := target.ActiveAccountID
	res, err := s.poolEngine.ForceSwitch(evalCtx, *target, targetAccountID)
	switched := res.ActiveAccountID != prevActive && res.ActiveAccountID != 0
	saveCtx, saveCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer saveCancel()
	if saveErr := s.store.UpdatePoolRuntime(saveCtx, target.ID, res, switched); saveErr != nil {
		s.logger.Warn("save pool runtime failed", "pool_id", target.ID, "error", saveErr)
	}
	if res.Message != "" {
		_ = s.store.AddLog(saveCtx, "info", fmt.Sprintf("[Pool:%s] %s", target.Name, res.Message))
	}
	return res, err
}

func (s *Service) SyncDDNSRecord(ctx context.Context, recordID int64) error {
	records, err := s.store.ListPilotDDNSRecords(ctx, true)
	if err != nil {
		return err
	}
	var rec *ddns.RecordConfig
	for i := range records {
		if records[i].ID == recordID {
			rec = &records[i]
			break
		}
	}
	if rec == nil {
		return fmt.Errorf("ddns record %d not found", recordID)
	}
	ip4, ip6, _, probePort, err := s.resolveTarget(ctx, rec.TargetType, rec.TargetID, rec.ProbePort)
	if err != nil {
		_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return err
	}
	rCopy := *rec
	rCopy.ProbePort = probePort
	_, err = s.applyDDNSRecord(ctx, rCopy, ip4, ip6, true)
	return err
}

func (s *Service) SyncStandaloneDDNS(ctx context.Context) error {
	records, err := s.store.ListPilotDDNSRecords(ctx, true)
	if err != nil {
		return err
	}
	for _, rec := range records {
		if !rec.Enabled {
			continue
		}
		ip4, ip6, status, probePort, err := s.resolveTarget(ctx, rec.TargetType, rec.TargetID, rec.ProbePort)
		if err != nil {
			continue
		}
		// Never publish IP of a non-running pool active instance during periodic sync.
		if rec.TargetType == "pool" && status != domain.StatusRunning {
			continue
		}
		targetIP := ip4
		if rec.RecordType == "AAAA" {
			targetIP = ip6
		}
		if targetIP == "" || targetIP == rec.LastIP {
			continue
		}
		rCopy := rec
		rCopy.ProbePort = probePort
		_, _ = s.applyDDNSRecord(ctx, rCopy, ip4, ip6, false)
	}
	return nil
}

func (s *Service) resolveTarget(ctx context.Context, targetType string, targetID int64, recProbePort int) (ip4, ip6, status string, effectiveProbePort int, err error) {
	effectiveProbePort = recProbePort
	var acctID int64
	if targetType == "pool" {
		pools, pErr := s.store.ListPools(ctx)
		if pErr != nil {
			return "", "", "", effectiveProbePort, pErr
		}
		found := false
		for _, p := range pools {
			if p.ID == targetID {
				if !p.Enabled {
					return "", "", "", effectiveProbePort, fmt.Errorf("pool #%d is disabled", targetID)
				}
				acctID = p.ActiveAccountID
				if effectiveProbePort == 0 && p.ProbePort > 0 {
					effectiveProbePort = p.ProbePort
				}
				found = true
				break
			}
		}
		if !found {
			return "", "", "", effectiveProbePort, fmt.Errorf("pool #%d not found", targetID)
		}
	} else {
		acctID = targetID
	}
	if acctID <= 0 {
		return "", "", "", effectiveProbePort, fmt.Errorf("no active account for %s #%d", targetType, targetID)
	}
	accts, aErr := s.store.ListAccounts(ctx)
	if aErr != nil {
		return "", "", "", effectiveProbePort, aErr
	}
	for _, a := range accts {
		if a.ID == acctID {
			return a.PublicIP, a.PublicIPv6, a.InstanceStatus, effectiveProbePort, nil
		}
	}
	return "", "", "", effectiveProbePort, fmt.Errorf("account #%d not found", acctID)
}

func (s *Service) isPoolsEnabled(ctx context.Context) bool {
	if s.store == nil {
		return false
	}
	val, ok, err := s.store.GetSetting(ctx, "ext_enabled_pools")
	return err == nil && ok && (val == "1" || strings.EqualFold(val, "true"))
}

func (s *Service) isDDNSEnabled(ctx context.Context) bool {
	if s.store == nil {
		return false
	}
	val, ok, err := s.store.GetSetting(ctx, "ext_enabled_ddns")
	return err == nil && ok && (val == "1" || strings.EqualFold(val, "true"))
}

func (s *Service) applyDDNSRecord(ctx context.Context, rec ddns.RecordConfig, ip4, ip6 string, requireIP bool) (bool, error) {
	targetIP := ip4
	if rec.RecordType == "AAAA" {
		targetIP = ip6
	}
	if strings.TrimSpace(targetIP) == "" {
		if requireIP {
			err := fmt.Errorf("target has no %s public IP yet", rec.RecordType)
			_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
			return false, err
		}
		return false, nil
	}
	token := strings.TrimSpace(rec.APIToken)
	if token == "" {
		defTok, tErr := s.store.GetDefaultDDNSToken(ctx)
		if tErr != nil {
			_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, rec.LastIP, tErr.Error())
			return false, tErr
		}
		token = strings.TrimSpace(defTok)
	}
	if token == "" {
		err := errors.New("未配置 Cloudflare API Token")
		_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return false, err
	}
	if rec.ProbePort > 0 {
		if err := ddns.ProbeTCP(ctx, targetIP, rec.ProbePort, 5*time.Second); err != nil {
			_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, rec.LastIP, "TCP probe failed: "+err.Error())
			return false, err
		}
	}
	changed, err := s.ddnsClient.SyncRecord(ctx, token, rec.ZoneID, rec.Name, rec.RecordType, targetIP, rec.TTL, rec.Proxied)
	if err != nil {
		_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return false, err
	}
	_ = s.store.UpdatePilotDDNSStatus(ctx, rec.ID, targetIP, "")
	if changed {
		_ = s.store.AddLog(ctx, "info", fmt.Sprintf("[DDNS] %s (%s) -> %s", rec.Name, rec.RecordType, targetIP))
	}
	return changed, nil
}

func (s *Service) SyncKomariBindings(ctx context.Context, force bool) error {
	kCfg, err := s.store.GetKomariConfig(ctx, true)
	if err != nil {
		return err
	}
	if (!kCfg.Enabled && !force) || strings.TrimSpace(kCfg.BaseURL) == "" {
		return nil
	}
	bindings, err := s.store.ListKomariBindings(ctx)
	if err != nil || len(bindings) == 0 {
		return err
	}
	appCfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return err
	}
	acctMap := make(map[int64]domain.Account, len(appCfg.Accounts))
	for _, a := range appCfg.Accounts {
		acctMap[a.ID] = a
	}

	var errs []string
	for _, b := range bindings {
		if !b.Enabled {
			continue
		}
		a, ok := acctMap[b.AccountID]
		if !ok || a.UpdatedAt.IsZero() {
			continue
		}
		if !force && !b.LastSyncAt.IsZero() && math.Abs(a.TrafficUsed-b.LastSyncedGB) < 0.001 && b.LastError == "" {
			continue
		}
		usedBytes := int64(a.TrafficUsed * 1e9)
		if b.SyncLimit && a.MaxTraffic > 0 {
			if lErr := s.komari.SyncTrafficLimit(ctx, kCfg.BaseURL, kCfg.APIKey, b.NodeUUID, appCfg.Timezone, int64(a.MaxTraffic*1e9)); lErr != nil {
				_ = s.store.UpdateKomariBindingStatus(ctx, b.AccountID, b.LastSyncedGB, lErr.Error())
				errs = append(errs, fmt.Sprintf("acct#%d limit: %v", b.AccountID, lErr))
				continue
			}
		}
		note := fmt.Sprintf("Synced from Aliyun CDT by cdt-pilot (%.2f GB)", a.TrafficUsed)
		if err := s.komari.CalibrateTraffic(ctx, kCfg.BaseURL, kCfg.APIKey, b.NodeUUID, usedBytes, note); err != nil {
			_ = s.store.UpdateKomariBindingStatus(ctx, b.AccountID, b.LastSyncedGB, err.Error())
			errs = append(errs, fmt.Sprintf("acct#%d: %v", b.AccountID, err))
			continue
		}
		_ = s.store.UpdateKomariBindingStatus(ctx, b.AccountID, a.TrafficUsed, "")
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (s *Service) ListKomariNodes(ctx context.Context) ([]komari.NodeInfo, error) {
	cfg, err := s.store.GetKomariConfig(ctx, true)
	if err != nil {
		return nil, err
	}
	return s.komari.ListNodes(ctx, cfg.BaseURL, cfg.APIKey)
}

// --- pool.Controller implementation ---

func (s *Service) accountWithSecret(ctx context.Context, accountID int64) (domain.Account, string, error) {
	acct, err := s.store.GetAccount(ctx, accountID)
	if err != nil {
		return domain.Account{}, "", err
	}
	secret, err := s.store.AccountSecret(ctx, accountID)
	if err != nil {
		return domain.Account{}, "", err
	}
	return acct, secret, nil
}

func (s *Service) StartInstance(ctx context.Context, accountID int64) error {
	acct, secret, err := s.accountWithSecret(ctx, accountID)
	if err != nil {
		return err
	}
	if err := s.aliyun.ControlInstance(ctx, acct, secret, "start", acct.ShutdownMode); err != nil {
		return err
	}
	_ = s.store.UpdateInstanceStateOnly(ctx, accountID, domain.StatusStarting, "", "", false)
	return nil
}

func (s *Service) StopInstance(ctx context.Context, accountID int64, shutdownMode string) error {
	acct, secret, err := s.accountWithSecret(ctx, accountID)
	if err != nil {
		return err
	}
	if err := s.aliyun.ControlInstance(ctx, acct, secret, "stop", shutdownMode); err != nil {
		return err
	}
	_ = s.store.UpdateInstanceStateOnly(ctx, accountID, domain.StatusStopping, "", "", false)
	return nil
}

func (s *Service) RefreshInstance(ctx context.Context, accountID int64) (string, string, string, error) {
	acct, secret, err := s.accountWithSecret(ctx, accountID)
	if err != nil {
		return "", "", "", err
	}
	info, err := s.aliyun.GetInstanceDetails(ctx, acct, secret)
	if err != nil {
		// If Aliyun confirms the spot instance no longer exists, mark Absent so pool triggers failover.
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "not found") || strings.Contains(lower, "invalidinstanceid.notfound") {
			_ = s.store.UpdateInstanceStateOnly(ctx, accountID, pool.StatusAbsent, "", "", false)
			return pool.StatusAbsent, "", "", nil
		}
		return "", "", "", err
	}
	ipv6 := info.PublicIPv6
	updateIPv6 := info.IPv6Error == nil
	if !updateIPv6 {
		ipv6 = acct.PublicIPv6
	}
	_ = s.store.UpdateInstanceStateOnly(ctx, accountID, info.Status, info.PublicIP, ipv6, updateIPv6)
	return info.Status, info.PublicIP, ipv6, nil
}

func (s *Service) ProbePort(ctx context.Context, ip string, port int) error {
	return ddns.ProbeTCP(ctx, ip, port, 5*time.Second)
}

func (s *Service) SyncDNS(ctx context.Context, poolID int64, ipv4, ipv6 string) error {
	if !s.isDDNSEnabled(ctx) {
		return nil
	}
	// Re-verify pool is still enabled right before writing DNS (guards against concurrent disable/delete).
	pools, err := s.store.ListPools(ctx)
	if err != nil {
		return err
	}
	enabled := false
	for _, p := range pools {
		if p.ID == poolID && p.Enabled {
			enabled = true
			break
		}
	}
	if !enabled {
		return fmt.Errorf("pool #%d was disabled or deleted before DNS cutover", poolID)
	}

	records, err := s.store.ListPilotDDNSRecords(ctx, true)
	if err != nil {
		return err
	}

	var matched []ddns.RecordConfig
	for _, rec := range records {
		if !rec.Enabled || rec.TargetType != "pool" || rec.TargetID != poolID {
			continue
		}
		// Pre-validate every required address family BEFORE writing any record.
		if rec.RecordType == "A" && strings.TrimSpace(ipv4) == "" {
			return fmt.Errorf("replacement lacks IPv4 required by DDNS record %s", rec.Name)
		}
		if rec.RecordType == "AAAA" && strings.TrimSpace(ipv6) == "" {
			return fmt.Errorf("replacement lacks IPv6 required by DDNS record %s", rec.Name)
		}
		matched = append(matched, rec)
	}

	var succeeded int
	var firstErr error
	for _, rec := range matched {
		_, rErr := s.applyDDNSRecord(ctx, rec, ipv4, ipv6, true)
		if rErr != nil {
			if firstErr == nil {
				firstErr = rErr
			}
			continue
		}
		succeeded++
	}
	if firstErr != nil && succeeded > 0 {
		return &pool.PartialDNSError{Err: firstErr}
	}
	return firstErr
}

func (s *Service) Notify(ctx context.Context, eventType, title, summary string, details map[string]string) {
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return
	}
	event := domain.NotificationEvent{
		ID:        fmt.Sprintf("pilot-%d", time.Now().UnixNano()),
		Type:      eventType,
		Title:     title,
		Summary:   summary,
		Fields:    details,
		CreatedAt: time.Now().UTC(),
	}
	_ = s.store.AddOutbox(ctx, event, notify.EnabledChannels(cfg))
}
