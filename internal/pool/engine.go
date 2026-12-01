package pool

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

const (
	ModeRelay   = "relay"
	ModeBalance = "balance"
	ModeShift   = "shift"

	ShiftDaily   = "daily"
	ShiftMonthly = "monthly"

	StatusAbsent = "Absent"
)

// PartialDNSError signals that at least one DNS record was already updated to the
// replacement instance before a subsequent record failed. Callers must NOT stop
// the replacement VM and strand live DNS records.
type PartialDNSError struct {
	Err error
}

func (e *PartialDNSError) Error() string { return e.Err.Error() }
func (e *PartialDNSError) Unwrap() error { return e.Err }

type Member struct {
	AccountID           int64   `json:"account_id"`
	Position            int     `json:"position"`
	ShiftValue          int     `json:"shift_value"` // hours (daily) or days (monthly)
	ConsecutiveFailures int     `json:"consecutive_failures"`
	OverThreshold       bool    `json:"over_threshold"`
	TrafficKnown        bool    `json:"traffic_known"`
	TrafficUsed         float64 `json:"traffic_used"`
	MaxTraffic          float64 `json:"max_traffic"`
	Status              string  `json:"status"`
	PublicIP            string  `json:"public_ip,omitempty"`
	PublicIPv6          string  `json:"public_ipv6,omitempty"`
	ShutdownMode        string  `json:"shutdown_mode,omitempty"`
}

type Pool struct {
	ID                   int64     `json:"id"`
	Name                 string    `json:"name"`
	Mode                 string    `json:"mode"` // relay | balance | shift
	Enabled              bool      `json:"enabled"`
	ActiveAccountID      int64     `json:"active_account_id"`
	BalanceIntervalHours int       `json:"balance_interval_hours"`
	BalanceDeltaGB       float64   `json:"balance_delta_gb"`
	ShiftPeriod          string    `json:"shift_period"` // daily | monthly
	StopStandby          bool      `json:"stop_standby"`
	MaxStartFailures     int       `json:"max_start_failures"`
	ProbePort            int       `json:"probe_port"`
	RequiredIPv4         bool      `json:"-"`
	RequiredIPv6         bool      `json:"-"`
	GlobalFused          bool      `json:"global_fused"`
	LastEvalHourKey      string    `json:"last_eval_hour_key,omitempty"`
	LastSwitchAt         time.Time `json:"last_switch_at,omitempty"`
	Members              []Member  `json:"members"`
}

type Result struct {
	ActiveAccountID int64         `json:"active_account_id"`
	GlobalFused     bool          `json:"global_fused"`
	Action          string        `json:"action"` // none | failover | balance_switch | shift_switch | keepalive_start | global_fuse | hard_stop | recover
	Failures        map[int64]int `json:"failures,omitempty"`
	LastEvalHourKey string        `json:"last_eval_hour_key,omitempty"`
	Message         string        `json:"message,omitempty"`
}

type Controller interface {
	StartInstance(ctx context.Context, accountID int64) error
	StopInstance(ctx context.Context, accountID int64, shutdownMode string) error
	RefreshInstance(ctx context.Context, accountID int64) (status, ipv4, ipv6 string, err error)
	ProbePort(ctx context.Context, ip string, port int) error
	SyncDNS(ctx context.Context, poolID int64, ipv4, ipv6 string) error
	Notify(ctx context.Context, eventType, title, summary string, details map[string]string)
}

type Engine struct {
	ctrl             Controller
	pollDelay        time.Duration
	maxWaitAttempts  int
	candidateTimeout time.Duration
}

type Option func(*Engine)

func WithPollDelay(d time.Duration) Option {
	return func(e *Engine) {
		if d > 0 {
			e.pollDelay = d
		}
	}
}

func WithMaxWaitAttempts(n int) Option {
	return func(e *Engine) {
		if n > 0 {
			e.maxWaitAttempts = n
		}
	}
}

func WithCandidateTimeout(d time.Duration) Option {
	return func(e *Engine) {
		if d > 0 {
			e.candidateTimeout = d
		}
	}
}

func NewEngine(ctrl Controller, opts ...Option) *Engine {
	e := &Engine{
		ctrl:             ctrl,
		pollDelay:        5 * time.Second,
		maxWaitAttempts:  18, // 18 * 5s = 90s per candidate
		candidateTimeout: 90 * time.Second,
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

func (e *Engine) Evaluate(ctx context.Context, p Pool, now time.Time) (Result, error) {
	res := Result{
		ActiveAccountID: p.ActiveAccountID,
		GlobalFused:     p.GlobalFused,
		Action:          "none",
		Failures:        make(map[int64]int, len(p.Members)),
		LastEvalHourKey: p.LastEvalHourKey,
	}
	if !p.Enabled || len(p.Members) == 0 {
		return res, nil
	}
	if p.MaxStartFailures <= 0 {
		p.MaxStartFailures = 3
	}

	members := append([]Member(nil), p.Members...)
	sort.Slice(members, func(i, j int) bool {
		if members[i].Position != members[j].Position {
			return members[i].Position < members[j].Position
		}
		return members[i].AccountID < members[j].AccountID
	})
	for _, m := range members {
		res.Failures[m.AccountID] = m.ConsecutiveFailures
	}

	// 1. Check if ALL members are over threshold -> Global Fuse
	allOver := true
	for _, m := range members {
		if !m.OverThreshold {
			allOver = false
			break
		}
	}
	if allOver {
		for _, m := range members {
			if m.Status != "Stopped" && m.Status != "Stopping" && m.Status != StatusAbsent {
				_ = e.ctrl.StopInstance(ctx, m.AccountID, effectiveShutdown(m.ShutdownMode))
			}
		}
		if !p.GlobalFused {
			e.ctrl.Notify(ctx, "global_fuse", "流量池全局熔断",
				fmt.Sprintf("流量池 %s 所有成员均已达到流量阈值，已全部停机。", p.Name),
				map[string]string{"流量池": p.Name, "成员数": fmt.Sprintf("%d", len(members))})
		}
		res.GlobalFused = true
		res.Action = "global_fuse"
		res.Message = "all members over threshold; global fuse engaged"
		return res, nil
	}

	eligible := eligibleMembers(members)

	// 2. Recover from Global Fuse only AFTER handoff succeeds (never clear GlobalFused prematurely).
	if p.GlobalFused {
		if len(eligible) == 0 {
			return res, nil
		}
		candidates := e.orderedCandidates(p, members, now, 0)
		target, err := e.handoffToAny(ctx, p, candidates, members, 0, &res)
		if err != nil {
			return res, err
		}
		res.GlobalFused = false
		res.ActiveAccountID = target.AccountID
		res.Action = "recover"
		res.Message = fmt.Sprintf("recovered from global fuse to account %d", target.AccountID)
		e.ctrl.Notify(ctx, "pool_recover", "流量池恢复运行",
			fmt.Sprintf("流量池 %s 检测到可用额度，已自动恢复并切换至成员 #%d。", p.Name, target.AccountID),
			map[string]string{"流量池": p.Name, "当班账号": fmt.Sprintf("#%d", target.AccountID)})
		return res, nil
	}

	active, hasActive := findMember(members, p.ActiveAccountID)
	if !hasActive {
		candidates := e.orderedCandidates(p, members, now, 0)
		target, err := e.handoffToAny(ctx, p, candidates, members, 0, &res)
		if err != nil {
			return res, err
		}
		res.ActiveAccountID = target.AccountID
		res.Action = "failover"
		res.Message = fmt.Sprintf("initialized active account to %d", target.AccountID)
		return res, nil
	}

	// 3. Active member over threshold -> immediate atomic failover; if failover fails, HARD STOP exhausted active!
	if active.OverThreshold {
		candidates := e.orderedCandidates(p, members, now, active.AccountID)
		target, err := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
		if err != nil {
			// Hard quota enforcement: never leave an exhausted active instance running when failover is blocked.
			if active.Status != "Stopped" && active.Status != "Stopping" && active.Status != StatusAbsent {
				stopCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				_ = e.ctrl.StopInstance(stopCtx, active.AccountID, effectiveShutdown(active.ShutdownMode))
				cancel()
				res.Action = "hard_stop"
				res.Message = fmt.Sprintf("account %d over threshold and failover failed; hard-stopped active to prevent overage", active.AccountID)
				e.ctrl.Notify(ctx, "pool_hard_stop", "流量池超限强停保护",
					fmt.Sprintf("流量池 %s 当班账号 #%d 已超阈值且无可用接替机，已强制停机防超额扣费。", p.Name, active.AccountID),
					map[string]string{"流量池": p.Name, "当班账号": fmt.Sprintf("#%d", active.AccountID), "失败原因": err.Error()})
			}
			return res, err
		}
		res.ActiveAccountID = target.AccountID
		res.Action = "failover"
		res.Message = fmt.Sprintf("account %d over threshold; failed over to %d", active.AccountID, target.AccountID)
		e.ctrl.Notify(ctx, "pool_failover", "流量池超限故障转移",
			fmt.Sprintf("流量池 %s 当班账号 #%d 达到阈值，已无感切换至 #%d。", p.Name, active.AccountID, target.AccountID),
			map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", active.AccountID), "新当班": fmt.Sprintf("#%d", target.AccountID)})
		return res, nil
	}

	// 4. Active member confirmed absent/released by Aliyun -> immediate failover
	if active.Status == StatusAbsent {
		candidates := e.orderedCandidates(p, members, now, active.AccountID)
		target, hErr := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
		if hErr != nil {
			return res, hErr
		}
		res.ActiveAccountID = target.AccountID
		res.Action = "failover"
		res.Message = fmt.Sprintf("active account %d confirmed absent/released; failed over to %d", active.AccountID, target.AccountID)
		e.ctrl.Notify(ctx, "pool_failover", "流量池实例缺失故障转移",
			fmt.Sprintf("流量池 %s 当班账号 #%d 实例已不存在/被释放，已切换至 #%d。", p.Name, active.AccountID, target.AccountID),
			map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", active.AccountID), "新当班": fmt.Sprintf("#%d", target.AccountID)})
		return res, nil
	}

	// 5. Active member stopped -> attempt keep-alive; failover after MaxStartFailures
	if active.Status == "Stopped" {
		err := e.ctrl.StartInstance(ctx, active.AccountID)
		if err == nil {
			candCtx, cancel := e.candidateContext(ctx)
			status, ip4, ip6, rErr := e.waitForReady(candCtx, active.AccountID, p)
			cancel()
			if rErr == nil && status == "Running" && hasRequiredIPs(p, ip4, ip6) {
				res.Failures[active.AccountID] = 0
				res.Action = "keepalive_start"
				res.Message = fmt.Sprintf("restarted stopped active account %d", active.AccountID)
				if dnsErr := e.ctrl.SyncDNS(ctx, p.ID, ip4, ip6); dnsErr != nil {
					return res, dnsErr
				}
				return res, nil
			}
			err = rErr
			if err == nil {
				err = fmt.Errorf("restarted account %d not ready (status=%s)", active.AccountID, status)
			}
		}
		res.Failures[active.AccountID] = active.ConsecutiveFailures + 1
		if res.Failures[active.AccountID] >= p.MaxStartFailures {
			candidates := e.orderedCandidates(p, members, now, active.AccountID)
			target, hErr := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
			if hErr != nil {
				return res, hErr
			}
			res.ActiveAccountID = target.AccountID
			res.Action = "failover"
			res.Message = fmt.Sprintf("account %d failed to start %d times; failed over to %d", active.AccountID, res.Failures[active.AccountID], target.AccountID)
			e.ctrl.Notify(ctx, "pool_failover", "流量池拉起失败故障转移",
				fmt.Sprintf("流量池 %s 当班账号 #%d 连续 %d 次拉起失败，已切换至 #%d。", p.Name, active.AccountID, res.Failures[active.AccountID], target.AccountID),
				map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", active.AccountID), "新当班": fmt.Sprintf("#%d", target.AccountID)})
			return res, nil
		}
		return res, err
	}

	// 6. Reconcile any lingering running standby members if StopStandby is enabled (retries prior failed stops).
	if p.StopStandby {
		for _, m := range members {
			if m.AccountID == active.AccountID {
				continue
			}
			if m.Status != "Stopped" && m.Status != "Stopping" && m.Status != StatusAbsent {
				_ = e.ctrl.StopInstance(ctx, m.AccountID, effectiveShutdown(m.ShutdownMode))
			}
		}
	}

	// 7. Mode-specific scheduled evaluation (active is healthy and below threshold)
	switch p.Mode {
	case ModeRelay:
		return res, nil

	case ModeBalance:
		interval := p.BalanceIntervalHours
		if interval <= 0 {
			interval = 3
		}
		delta := p.BalanceDeltaGB
		if delta <= 0 {
			delta = 10
		}
		hourKey := now.Format("2006010215")
		if now.Hour()%interval != 0 || p.LastEvalHourKey == hourKey {
			return res, nil
		}
		var candidates []Member
		for _, m := range sortByTrafficExcluding(eligible, active.AccountID) {
			if (active.TrafficUsed - m.TrafficUsed) >= delta {
				candidates = append(candidates, m)
			}
		}
		if len(candidates) == 0 {
			res.LastEvalHourKey = hourKey
			return res, nil
		}
		target, err := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
		if err != nil {
			return res, err
		}
		res.LastEvalHourKey = hourKey
		res.ActiveAccountID = target.AccountID
		res.Action = "balance_switch"
		res.Message = fmt.Sprintf("balanced from %d (%.2fGB) to %d (%.2fGB)", active.AccountID, active.TrafficUsed, target.AccountID, target.TrafficUsed)
		e.ctrl.Notify(ctx, "pool_balance", "流量池均衡切换完成",
			fmt.Sprintf("流量池 %s 已从 #%d (%.2fGB) 均衡切换至 #%d (%.2fGB)。", p.Name, active.AccountID, active.TrafficUsed, target.AccountID, target.TrafficUsed),
			map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", active.AccountID), "新当班": fmt.Sprintf("#%d", target.AccountID)})
		return res, nil

	case ModeShift:
		scheduled, ok := scheduledShiftMember(members, p.ShiftPeriod, now)
		if !ok || scheduled.AccountID == active.AccountID || scheduled.OverThreshold || !scheduled.TrafficKnown {
			return res, nil
		}
		target, err := e.handoffToAny(ctx, p, []Member{scheduled}, members, active.AccountID, &res)
		if err != nil {
			return res, err
		}
		res.ActiveAccountID = target.AccountID
		res.Action = "shift_switch"
		res.Message = fmt.Sprintf("shift rotated from %d to %d", active.AccountID, target.AccountID)
		e.ctrl.Notify(ctx, "pool_shift", "流量池联合换班完成",
			fmt.Sprintf("流量池 %s 已按排班从 #%d 交接至 #%d。", p.Name, active.AccountID, target.AccountID),
			map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", active.AccountID), "新当班": fmt.Sprintf("#%d", target.AccountID)})
		return res, nil
	}

	return res, nil
}

// ForceSwitch manually switches the active member of pool p to targetAccountID using
// the same atomic handoff sequence (Start target -> Probe -> Sync DNS -> Stop previous/standby).
func (e *Engine) ForceSwitch(ctx context.Context, p Pool, targetAccountID int64) (Result, error) {
	res := Result{
		ActiveAccountID: p.ActiveAccountID,
		GlobalFused:     p.GlobalFused,
		Action:          "none",
		Failures:        make(map[int64]int, len(p.Members)),
		LastEvalHourKey: p.LastEvalHourKey,
	}
	for _, m := range p.Members {
		res.Failures[m.AccountID] = m.ConsecutiveFailures
	}
	target, ok := findMember(p.Members, targetAccountID)
	if !ok {
		return res, fmt.Errorf("account %d is not a member of pool %d", targetAccountID, p.ID)
	}
	if p.ActiveAccountID == targetAccountID && target.Status == "Running" {
		res.Message = fmt.Sprintf("account %d is already active and running", targetAccountID)
		return res, nil
	}
	if p.MaxStartFailures <= 0 {
		p.MaxStartFailures = 3
	}
	switched, err := e.handoffToAny(ctx, p, []Member{target}, p.Members, p.ActiveAccountID, &res)
	if err != nil {
		return res, err
	}
	res.ActiveAccountID = switched.AccountID
	res.GlobalFused = false
	res.Action = "manual_switch"
	res.Message = fmt.Sprintf("manual switch from %d to %d", p.ActiveAccountID, switched.AccountID)
	e.ctrl.Notify(ctx, "pool_manual_switch", "流量池手动切换完成",
		fmt.Sprintf("流量池 %s 已手动从 #%d 切换至 #%d。", p.Name, p.ActiveAccountID, switched.AccountID),
		map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", p.ActiveAccountID), "新当班": fmt.Sprintf("#%d", switched.AccountID)})
	return res, nil
}

func (e *Engine) candidateContext(parent context.Context) (context.Context, context.CancelFunc) {
	if e.candidateTimeout > 0 {
		return context.WithTimeout(parent, e.candidateTimeout)
	}
	return context.WithCancel(parent)
}

// handoffToAny executes the strict atomic handoff sequence:
// 1) Start target -> 2) Wait Running & required IP families -> 3) Optional TCP probe -> 4) Sync DNS -> 5) Stop previous/standby.
func (e *Engine) handoffToAny(ctx context.Context, p Pool, candidates []Member, allMembers []Member, prevID int64, res *Result) (Member, error) {
	if len(candidates) == 0 {
		return Member{}, errors.New("no eligible failover candidate available")
	}
	var lastErr error
	for _, cand := range candidates {
		if ctx.Err() != nil {
			lastErr = ctx.Err()
			break
		}
		startedByUs := false
		if cand.Status != "Running" {
			if err := e.ctrl.StartInstance(ctx, cand.AccountID); err != nil {
				res.Failures[cand.AccountID] = cand.ConsecutiveFailures + 1
				lastErr = err
				continue
			}
			startedByUs = true
		}
		candCtx, cancel := e.candidateContext(ctx)
		status, ip4, ip6, err := e.waitForReady(candCtx, cand.AccountID, p)
		cancel()
		if err != nil || status != "Running" || !hasRequiredIPs(p, ip4, ip6) {
			res.Failures[cand.AccountID] = cand.ConsecutiveFailures + 1
			if startedByUs && p.StopStandby {
				// Use bounded cleanup context so expired candidate deadline never skips cleanup stop.
				cleanCtx, cCancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = e.ctrl.StopInstance(cleanCtx, cand.AccountID, effectiveShutdown(cand.ShutdownMode))
				cCancel()
			}
			if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("account %d not ready (status=%s ip4=%s ip6=%s)", cand.AccountID, status, ip4, ip6)
			}
			continue
		}
		if err := e.ctrl.SyncDNS(ctx, p.ID, ip4, ip6); err != nil {
			var partialErr *PartialDNSError
			if errors.As(err, &partialErr) {
				// At least one live DNS record already points to cand — keep cand running so DNS is not stranded!
				return Member{}, fmt.Errorf("handoff partial dns failure (keeping replacement #%d running): %w", cand.AccountID, err)
			}
			if startedByUs && p.StopStandby {
				cleanCtx, cCancel := context.WithTimeout(context.Background(), 15*time.Second)
				_ = e.ctrl.StopInstance(cleanCtx, cand.AccountID, effectiveShutdown(cand.ShutdownMode))
				cCancel()
			}
			return Member{}, fmt.Errorf("handoff aborted: sync dns failed: %w", err)
		}
		res.Failures[cand.AccountID] = 0
		if p.StopStandby {
			for _, m := range allMembers {
				if m.AccountID == cand.AccountID {
					continue
				}
				if m.AccountID == prevID || (m.Status != "Stopped" && m.Status != "Stopping" && m.Status != StatusAbsent) {
					_ = e.ctrl.StopInstance(ctx, m.AccountID, effectiveShutdown(m.ShutdownMode))
				}
			}
		}
		return cand, nil
	}
	return Member{}, fmt.Errorf("all handoff candidates failed: %w", lastErr)
}

func hasRequiredIPs(p Pool, ip4, ip6 string) bool {
	if p.RequiredIPv4 && ip4 == "" {
		return false
	}
	if p.RequiredIPv6 && ip6 == "" {
		return false
	}
	return ip4 != "" || ip6 != ""
}

func (e *Engine) waitForReady(ctx context.Context, accountID int64, p Pool) (string, string, string, error) {
	var status, ip4, ip6 string
	var err error
	for attempt := 0; attempt < e.maxWaitAttempts; attempt++ {
		status, ip4, ip6, err = e.ctrl.RefreshInstance(ctx, accountID)
		probeIP := ip4
		if probeIP == "" {
			probeIP = ip6
		}
		if err == nil && status == "Running" && hasRequiredIPs(p, ip4, ip6) {
			if p.ProbePort > 0 {
				if pErr := e.ctrl.ProbePort(ctx, probeIP, p.ProbePort); pErr != nil {
					err = pErr
				} else {
					return status, ip4, ip6, nil
				}
			} else {
				return status, ip4, ip6, nil
			}
		}
		select {
		case <-ctx.Done():
			return status, ip4, ip6, ctx.Err()
		case <-time.After(e.pollDelay):
		}
	}
	if err == nil {
		err = errors.New("timed out waiting for instance Running + required IPs")
	}
	return status, ip4, ip6, err
}

func (e *Engine) orderedCandidates(p Pool, members []Member, now time.Time, excludeID int64) []Member {
	eligible := eligibleMembers(members)
	if p.Mode == ModeBalance {
		return sortByTrafficExcluding(eligible, excludeID)
	}
	if p.Mode == ModeShift {
		if sched, ok := scheduledShiftMember(members, p.ShiftPeriod, now); ok && !sched.OverThreshold && sched.TrafficKnown && sched.AccountID != excludeID {
			return prioritizeMember(eligible, sched.AccountID, excludeID)
		}
	}
	var out []Member
	for _, m := range eligible {
		if m.AccountID != excludeID {
			out = append(out, m)
		}
	}
	return out
}

func eligibleMembers(members []Member) []Member {
	var out []Member
	for _, m := range members {
		if !m.OverThreshold && m.TrafficKnown && m.Status != StatusAbsent {
			out = append(out, m)
		}
	}
	return out
}

func findMember(members []Member, accountID int64) (Member, bool) {
	for _, m := range members {
		if m.AccountID == accountID {
			return m, true
		}
	}
	return Member{}, false
}

func sortByTrafficExcluding(eligible []Member, excludeID int64) []Member {
	var out []Member
	for _, m := range eligible {
		if m.AccountID != excludeID {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TrafficUsed != out[j].TrafficUsed {
			return out[i].TrafficUsed < out[j].TrafficUsed
		}
		return out[i].Position < out[j].Position
	})
	return out
}

func prioritizeMember(eligible []Member, firstID, excludeID int64) []Member {
	var out []Member
	for _, m := range eligible {
		if m.AccountID == firstID && m.AccountID != excludeID {
			out = append(out, m)
		}
	}
	for _, m := range eligible {
		if m.AccountID != firstID && m.AccountID != excludeID {
			out = append(out, m)
		}
	}
	return out
}

func scheduledShiftMember(members []Member, period string, now time.Time) (Member, bool) {
	if len(members) == 0 {
		return Member{}, false
	}
	if period == ShiftMonthly {
		day := now.Day()
		acc := 0
		for i, m := range members {
			days := m.ShiftValue
			if days <= 0 {
				days = 1
			}
			acc += days
			if day <= acc || i == len(members)-1 {
				return m, true
			}
		}
		return members[len(members)-1], true
	}
	hour := now.Hour()
	acc := 0
	for i, m := range members {
		hours := m.ShiftValue
		if hours <= 0 {
			hours = 24 / len(members)
			if hours <= 0 {
				hours = 1
			}
		}
		acc += hours
		if hour < acc || i == len(members)-1 {
			return m, true
		}
	}
	return members[len(members)-1], true
}

func effectiveShutdown(mode string) string {
	if mode == "KeepCharging" || mode == "StopCharging" {
		return mode
	}
	return "StopCharging"
}
