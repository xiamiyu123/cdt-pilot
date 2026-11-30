package pilot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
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

type Service struct {
	store      *store.Store
	aliyun     *aliyun.Client
	ddnsClient *ddns.CloudflareClient
	komari     *komari.Client
	poolEngine *pool.Engine
	logger     *slog.Logger
	ownerID    string

	lockMu    sync.Mutex
	poolLocks map[int64]*sync.Mutex
}

func NewService(st *store.Store, ali *aliyun.Client, logger *slog.Logger) *Service {
	host, _ := os.Hostname()
	s := &Service{
		store:      st,
		aliyun:     ali,
		ddnsClient: ddns.NewCloudflareClient(),
		komari:     komari.NewClient(),
		logger:     logger,
		ownerID:    fmt.Sprintf("pilot-%s-%d", host, os.Getpid()),
		poolLocks:  make(map[int64]*sync.Mutex),
	}
	s.poolEngine = pool.NewEngine(s)
	return s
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
		poolCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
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

func (s *Service) EvaluatePool(ctx context.Context, poolID int64) (pool.Result, error) {
	mu := s.lockForPool(poolID)
	mu.Lock()
	defer mu.Unlock()

	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return pool.Result{}, err
	}
	loc, locErr := time.LoadLocation(cfg.Timezone)
	if locErr != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	pools, err := s.store.ListPools(ctx)
	if err != nil {
		return pool.Result{}, err
	}
	var target *pool.Pool
	for i := range pools {
		if pools[i].ID == poolID {
			target = &pools[i]
			break
		}
	}
	if target == nil {
		return pool.Result{}, fmt.Errorf("pool %d not found", poolID)
	}

	acctMap := make(map[int64]domain.Account, len(cfg.Accounts))
	for _, a := range cfg.Accounts {
		acctMap[a.ID] = a
	}

	// Filter out soft-deleted accounts so ghost members never block Global Fuse or corrupt Balance mode.
	liveMembers := make([]pool.Member, 0, len(target.Members))
	for _, m := range target.Members {
		a, ok := acctMap[m.AccountID]
		if !ok {
			continue
		}
		m.TrafficUsed = a.TrafficUsed
		m.MaxTraffic = a.MaxTraffic
		m.Status = a.InstanceStatus
		m.PublicIP = a.PublicIP
		m.PublicIPv6 = a.PublicIPv6
		m.ShutdownMode = a.ShutdownMode
		if m.ShutdownMode == "" {
			m.ShutdownMode = cfg.ShutdownMode
		}
		if a.MaxTraffic > 0 && (a.TrafficUsed/a.MaxTraffic)*100 >= float64(cfg.TrafficThreshold) {
			m.OverThreshold = true
		}
		liveMembers = append(liveMembers, m)
	}
	target.Members = liveMembers

	// Inherit TCP probe port from bound DDNS records if pool.ProbePort is unset so waitForReady retries it.
	if target.ProbePort == 0 {
		if recs, rErr := s.store.ListDDNSRecords(ctx, false); rErr == nil {
			for _, rec := range recs {
				if rec.Enabled && rec.TargetType == "pool" && rec.TargetID == target.ID && rec.ProbePort > 0 {
					target.ProbePort = rec.ProbePort
					break
				}
			}
		}
	}

	prevActive := target.ActiveAccountID
	res, err := s.poolEngine.Evaluate(ctx, *target, time.Now().In(loc))
	switched := res.ActiveAccountID != prevActive && res.ActiveAccountID != 0
	if saveErr := s.store.UpdatePoolRuntime(ctx, target.ID, res, switched); saveErr != nil {
		s.logger.Warn("save pool runtime failed", "pool_id", target.ID, "error", saveErr)
	}
	if res.Message != "" {
		// Use "info" so entries appear in the UI Action Logs tab (which filters info/warning/error/audit).
		_ = s.store.AddLog(ctx, "info", fmt.Sprintf("[Pool:%s] %s", target.Name, res.Message))
	}
	return res, err
}

func (s *Service) SyncDDNSRecord(ctx context.Context, recordID int64) error {
	records, err := s.store.ListDDNSRecords(ctx, true)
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
	ip4, ip6, err := s.resolveTargetIPs(ctx, rec.TargetType, rec.TargetID)
	if err != nil {
		_ = s.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return err
	}
	return s.applyDDNSRecord(ctx, *rec, ip4, ip6, true)
}

func (s *Service) SyncStandaloneDDNS(ctx context.Context) error {
	records, err := s.store.ListDDNSRecords(ctx, true)
	if err != nil {
		return err
	}
	for _, rec := range records {
		if !rec.Enabled {
			continue
		}
		ip4, ip6, err := s.resolveTargetIPs(ctx, rec.TargetType, rec.TargetID)
		if err != nil {
			continue
		}
		targetIP := ip4
		if rec.RecordType == "AAAA" {
			targetIP = ip6
		}
		if targetIP == "" || targetIP == rec.LastIP {
			continue
		}
		_ = s.applyDDNSRecord(ctx, rec, ip4, ip6, false)
	}
	return nil
}

func (s *Service) resolveTargetIPs(ctx context.Context, targetType string, targetID int64) (string, string, error) {
	var acctID int64
	if targetType == "pool" {
		pools, err := s.store.ListPools(ctx)
		if err != nil {
			return "", "", err
		}
		found := false
		for _, p := range pools {
			if p.ID == targetID {
				acctID = p.ActiveAccountID
				found = true
				break
			}
		}
		if !found {
			return "", "", fmt.Errorf("pool #%d not found", targetID)
		}
	} else {
		acctID = targetID
	}
	if acctID <= 0 {
		return "", "", fmt.Errorf("no active account for %s #%d", targetType, targetID)
	}
	accts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return "", "", err
	}
	for _, a := range accts {
		if a.ID == acctID {
			return a.PublicIP, a.PublicIPv6, nil
		}
	}
	return "", "", fmt.Errorf("account #%d not found", acctID)
}

func (s *Service) applyDDNSRecord(ctx context.Context, rec ddns.RecordConfig, ip4, ip6 string, requireIP bool) error {
	targetIP := ip4
	if rec.RecordType == "AAAA" {
		targetIP = ip6
	}
	if strings.TrimSpace(targetIP) == "" {
		if requireIP {
			err := fmt.Errorf("target has no %s public IP yet", rec.RecordType)
			_ = s.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
			return err
		}
		return nil
	}
	if rec.ProbePort > 0 {
		if err := ddns.ProbeTCP(ctx, targetIP, rec.ProbePort, 5*time.Second); err != nil {
			_ = s.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, "TCP probe failed: "+err.Error())
			return err
		}
	}
	changed, err := s.ddnsClient.SyncRecord(ctx, rec.APIToken, rec.ZoneID, rec.Name, rec.RecordType, targetIP, rec.TTL, rec.Proxied)
	if err != nil {
		_ = s.store.UpdateDDNSStatus(ctx, rec.ID, rec.LastIP, err.Error())
		return err
	}
	_ = s.store.UpdateDDNSStatus(ctx, rec.ID, targetIP, "")
	if changed {
		_ = s.store.AddLog(ctx, "info", fmt.Sprintf("[DDNS] %s (%s) -> %s", rec.Name, rec.RecordType, targetIP))
	}
	return nil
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
		if !ok {
			continue
		}
		// Never overwrite Komari's traffic to 0 GB before the account has completed its first Aliyun poll.
		if a.UpdatedAt.IsZero() {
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
		return "", "", "", err
	}
	// Preserve existing IPv6 on transient ENI error, and never touch accounts.updated_at / traffic_used.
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
	records, err := s.store.ListDDNSRecords(ctx, true)
	if err != nil {
		return err
	}
	var firstErr error
	for _, rec := range records {
		if !rec.Enabled || rec.TargetType != "pool" || rec.TargetID != poolID {
			continue
		}
		if err := s.applyDDNSRecord(ctx, rec, ipv4, ipv6, false); err != nil && firstErr == nil {
			firstErr = err
		}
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
