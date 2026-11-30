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
)

type Member struct {
	AccountID           int64   `json:"account_id"`
	Position            int     `json:"position"`
	ShiftValue          int     `json:"shift_value"` // hours (daily) or days (monthly)
	ConsecutiveFailures int     `json:"consecutive_failures"`
	OverThreshold       bool    `json:"over_threshold"`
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
	GlobalFused          bool      `json:"global_fused"`
	LastEvalHourKey      string    `json:"last_eval_hour_key,omitempty"`
	LastSwitchAt         time.Time `json:"last_switch_at,omitempty"`
	Members              []Member  `json:"members"`
}

type Result struct {
	ActiveAccountID int64
	GlobalFused     bool
	Action          string // none | failover | balance_switch | shift_switch | keepalive_start | global_fuse | recover
	Failures        map[int64]int
	LastEvalHourKey string
	Message         string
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
	ctrl            Controller
	pollDelay       time.Duration
	maxWaitAttempts int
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

func NewEngine(ctrl Controller, opts ...Option) *Engine {
	e := &Engine{
		ctrl:            ctrl,
		pollDelay:       5 * time.Second,
		maxWaitAttempts: 60, // up to ~5 min by default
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

	// 1. Check if all members are over threshold -> Global Fuse
	eligible := eligibleMembers(members)
	if len(eligible) == 0 {
		for _, m := range members {
			if m.Status != "Stopped" && m.Status != "Stopping" {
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

	// 2. Recover from Global Fuse when at least one member drops below threshold (e.g., monthly reset)
	if p.GlobalFused {
		res.GlobalFused = false
		candidates := e.orderedCandidates(p, members, now, 0)
		target, err := e.handoffToAny(ctx, p, candidates, members, 0, &res)
		if err != nil {
			return res, err
		}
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
		return res, nil
	}

	// 3. Active member over threshold -> immediate failover
	if active.OverThreshold {
		candidates := e.orderedCandidates(p, members, now, active.AccountID)
		target, err := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
		if err != nil {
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

	// 4. Active member stopped -> attempt keep-alive; failover after MaxStartFailures
	if active.Status == "Stopped" {
		err := e.ctrl.StartInstance(ctx, active.AccountID)
		if err == nil {
			res.Failures[active.AccountID] = 0
			res.Action = "keepalive_start"
			res.Message = fmt.Sprintf("restarted stopped active account %d", active.AccountID)
			if status, ip4, ip6, rErr := e.waitForReady(ctx, active.AccountID, p.ProbePort); rErr == nil && status == "Running" && ip4 != "" {
				_ = e.ctrl.SyncDNS(ctx, p.ID, ip4, ip6)
			}
			return res, nil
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

	// 5. Mode-specific scheduled evaluation (active is healthy and below threshold)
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
		res.LastEvalHourKey = hourKey
		lowest := lowestTrafficMember(eligible)
		if lowest.AccountID == active.AccountID || (active.TrafficUsed-lowest.TrafficUsed) < delta {
			return res, nil
		}
		candidates := sortByTrafficExcluding(eligible, active.AccountID)
		target, err := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
		if err != nil {
			return res, err
		}
		res.ActiveAccountID = target.AccountID
		res.Action = "balance_switch"
		res.Message = fmt.Sprintf("balanced from %d (%.2fGB) to %d (%.2fGB)", active.AccountID, active.TrafficUsed, target.AccountID, target.TrafficUsed)
		e.ctrl.Notify(ctx, "pool_balance", "流量池均衡切换完成",
			fmt.Sprintf("流量池 %s 已从 #%d (%.2fGB) 均衡切换至 #%d (%.2fGB)。", p.Name, active.AccountID, active.TrafficUsed, target.AccountID, target.TrafficUsed),
			map[string]string{"流量池": p.Name, "原当班": fmt.Sprintf("#%d", active.AccountID), "新当班": fmt.Sprintf("#%d", target.AccountID)})
		return res, nil

	case ModeShift:
		scheduled, ok := scheduledShiftMember(members, p.ShiftPeriod, now)
		if !ok || scheduled.AccountID == active.AccountID || scheduled.OverThreshold {
			return res, nil
		}
		candidates := prioritizeMember(eligible, scheduled.AccountID, active.AccountID)
		target, err := e.handoffToAny(ctx, p, candidates, members, active.AccountID, &res)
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

// handoffToAny executes the strict atomic handoff sequence:
// 1) Start target -> 2) Wait Running & IP -> 3) Optional TCP probe -> 4) Sync DNS -> 5) Stop previous/standby.
func (e *Engine) handoffToAny(ctx context.Context, p Pool, candidates []Member, allMembers []Member, prevID int64, res *Result) (Member, error) {
	if len(candidates) == 0 {
		return Member{}, errors.New("no eligible failover candidate available")
	}
	var lastErr error
	for _, cand := range candidates {
		if cand.Status != "Running" {
			if err := e.ctrl.StartInstance(ctx, cand.AccountID); err != nil {
				res.Failures[cand.AccountID] = cand.ConsecutiveFailures + 1
				lastErr = err
				continue
			}
		}
		status, ip4, ip6, err := e.waitForReady(ctx, cand.AccountID, p.ProbePort)
		if err != nil || status != "Running" || ip4 == "" {
			res.Failures[cand.AccountID] = cand.ConsecutiveFailures + 1
			if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("account %d not ready (status=%s ip=%s)", cand.AccountID, status, ip4)
			}
			continue
		}
		if err := e.ctrl.SyncDNS(ctx, p.ID, ip4, ip6); err != nil {
			lastErr = err
			continue
		}
		res.Failures[cand.AccountID] = 0
		if p.StopStandby {
			for _, m := range allMembers {
				if m.AccountID == cand.AccountID {
					continue
				}
				if m.AccountID == prevID || (m.Status != "Stopped" && m.Status != "Stopping") {
					_ = e.ctrl.StopInstance(ctx, m.AccountID, effectiveShutdown(m.ShutdownMode))
				}
			}
		}
		return cand, nil
	}
	return Member{}, fmt.Errorf("all handoff candidates failed: %w", lastErr)
}

func (e *Engine) waitForReady(ctx context.Context, accountID int64, probePort int) (string, string, string, error) {
	var status, ip4, ip6 string
	var err error
	for attempt := 0; attempt < e.maxWaitAttempts; attempt++ {
		status, ip4, ip6, err = e.ctrl.RefreshInstance(ctx, accountID)
		if err == nil && status == "Running" && ip4 != "" {
			if probePort > 0 {
				if pErr := e.ctrl.ProbePort(ctx, ip4, probePort); pErr != nil {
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
		err = errors.New("timed out waiting for instance Running + IP")
	}
	return status, ip4, ip6, err
}

func (e *Engine) orderedCandidates(p Pool, members []Member, now time.Time, excludeID int64) []Member {
	eligible := eligibleMembers(members)
	if p.Mode == ModeBalance {
		return sortByTrafficExcluding(eligible, excludeID)
	}
	if p.Mode == ModeShift {
		if sched, ok := scheduledShiftMember(members, p.ShiftPeriod, now); ok && !sched.OverThreshold && sched.AccountID != excludeID {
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
		if !m.OverThreshold {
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

func lowestTrafficMember(eligible []Member) Member {
	best := eligible[0]
	for _, m := range eligible[1:] {
		if m.TrafficUsed < best.TrafficUsed {
			best = m
		}
	}
	return best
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
		day := now.Day() // 1..31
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
	// Default: daily shift by hours (0..23)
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
