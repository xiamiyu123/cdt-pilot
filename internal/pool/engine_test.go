package pool

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fakeController struct {
	events       []string
	startErr     map[int64]error
	probeErr     map[string]error
	dnsErr       error
	statusByAcct map[int64]string
	ipByAcct     map[int64]string
	ipv6ByAcct   map[int64]string
	dnsSynced    []string
	notified     []string
}

func newFakeController() *fakeController {
	return &fakeController{
		startErr:     map[int64]error{},
		probeErr:     map[string]error{},
		statusByAcct: map[int64]string{},
		ipByAcct:     map[int64]string{},
		ipv6ByAcct:   map[int64]string{},
	}
}

func (f *fakeController) StartInstance(_ context.Context, accountID int64) error {
	f.events = append(f.events, "start:"+itoa(accountID))
	if err := f.startErr[accountID]; err != nil {
		return err
	}
	f.statusByAcct[accountID] = "Running"
	return nil
}

func (f *fakeController) StopInstance(_ context.Context, accountID int64, mode string) error {
	f.events = append(f.events, "stop:"+itoa(accountID)+":"+mode)
	f.statusByAcct[accountID] = "Stopped"
	return nil
}

func (f *fakeController) RefreshInstance(_ context.Context, accountID int64) (string, string, string, error) {
	return f.statusByAcct[accountID], f.ipByAcct[accountID], f.ipv6ByAcct[accountID], nil
}

func (f *fakeController) ProbePort(_ context.Context, ip string, port int) error {
	f.events = append(f.events, "probe:"+ip+":"+itoa(int64(port)))
	return f.probeErr[ip]
}

func (f *fakeController) SyncDNS(_ context.Context, poolID int64, ipv4, ipv6 string) error {
	f.events = append(f.events, "dns:"+ipv4)
	if f.dnsErr != nil {
		return f.dnsErr
	}
	f.dnsSynced = append(f.dnsSynced, ipv4)
	return nil
}

func (f *fakeController) Notify(_ context.Context, eventType, title, summary string, _ map[string]string) {
	f.notified = append(f.notified, eventType)
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func TestRelayAtomicHandoffOnThreshold(t *testing.T) {
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.ipByAcct[1] = "1.1.1.1"
	ctrl.ipByAcct[2] = "2.2.2.2"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(3))
	p := Pool{
		ID:               10,
		Name:             "HK-Relay",
		Mode:             ModeRelay,
		Enabled:          true,
		ActiveAccountID:  1,
		StopStandby:      true,
		MaxStartFailures: 3,
		ProbePort:        443,
		Members: []Member{
			{AccountID: 1, Position: 0, OverThreshold: true, TrafficUsed: 192, MaxTraffic: 200, Status: "Running", PublicIP: "1.1.1.1", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, OverThreshold: false, TrafficUsed: 10, MaxTraffic: 200, Status: "Stopped", PublicIP: "2.2.2.2", ShutdownMode: "StopCharging"},
		},
	}

	res, err := eng.Evaluate(context.Background(), p, time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("Evaluate error: %v", err)
	}
	if res.ActiveAccountID != 2 || res.Action != "failover" {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Exact atomic order: start B -> probe B:443 -> sync DNS -> stop A
	want := []string{"start:2", "probe:2.2.2.2:443", "dns:2.2.2.2", "stop:1:StopCharging"}
	if !reflect.DeepEqual(ctrl.events, want) {
		t.Fatalf("atomic order mismatch:\ngot:  %v\nwant: %v", ctrl.events, want)
	}
}

func TestRelayStaysPutWhenHealthy(t *testing.T) {
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.ipByAcct[1] = "1.1.1.1"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(2))
	p := Pool{
		ID:              10,
		Mode:            ModeRelay,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		Members: []Member{
			{AccountID: 1, Position: 0, OverThreshold: false, TrafficUsed: 120, MaxTraffic: 200, Status: "Running", PublicIP: "1.1.1.1"},
			{AccountID: 2, Position: 1, OverThreshold: false, TrafficUsed: 0, MaxTraffic: 200, Status: "Stopped"},
		},
	}

	res, err := eng.Evaluate(context.Background(), p, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if res.ActiveAccountID != 1 || res.Action != "none" || len(ctrl.events) != 0 {
		t.Fatalf("expected no-op, got res=%+v events=%v", res, ctrl.events)
	}
}

func TestFailoverAfterConsecutiveStartFailures(t *testing.T) {
	ctrl := newFakeController()
	ctrl.startErr[1] = errors.New("OperationDenied.NoStock")
	ctrl.statusByAcct[1] = "Stopped"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.ipByAcct[2] = "2.2.2.2"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(2))
	p := Pool{
		ID:               10,
		Mode:             ModeRelay,
		Enabled:          true,
		ActiveAccountID:  1,
		StopStandby:      true,
		MaxStartFailures: 3,
		Members: []Member{
			{AccountID: 1, Position: 0, Status: "Stopped", ConsecutiveFailures: 2}, // 3rd failure triggers failover
			{AccountID: 2, Position: 1, Status: "Stopped", PublicIP: "2.2.2.2"},
		},
	}

	res, err := eng.Evaluate(context.Background(), p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.ActiveAccountID != 2 || res.Action != "failover" {
		t.Fatalf("expected failover to 2 after 3rd failure, got %+v", res)
	}
	if res.Failures[1] != 3 {
		t.Fatalf("expected failure count 3 for acct 1, got %d", res.Failures[1])
	}
}

func TestGlobalFuseAndMonthlyResetRecovery(t *testing.T) {
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.ipByAcct[1] = "1.1.1.1"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(2))
	p := Pool{
		ID:              10,
		Mode:            ModeRelay,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		Members: []Member{
			{AccountID: 1, Position: 0, OverThreshold: true, Status: "Running", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, OverThreshold: true, Status: "Stopped", ShutdownMode: "StopCharging"},
		},
	}

	res, err := eng.Evaluate(context.Background(), p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !res.GlobalFused || res.Action != "global_fuse" {
		t.Fatalf("expected global fuse, got %+v", res)
	}
	if ctrl.statusByAcct[1] != "Stopped" {
		t.Fatalf("expected acct 1 stopped on global fuse")
	}

	// Next month: traffic resets below threshold -> auto recovery!
	ctrl.events = nil
	p.GlobalFused = true
	p.Members[0].OverThreshold = false
	p.Members[0].Status = "Stopped"
	p.Members[1].OverThreshold = false

	res2, err := eng.Evaluate(context.Background(), p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res2.GlobalFused || res2.ActiveAccountID != 1 || res2.Action != "recover" {
		t.Fatalf("expected auto recovery to acct 1, got %+v", res2)
	}
}

func TestBalanceSwitchesWhenDeltaExceedsThreshold(t *testing.T) {
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.ipByAcct[1] = "1.1.1.1"
	ctrl.ipByAcct[2] = "2.2.2.2"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(2))
	p := Pool{
		ID:                   20,
		Mode:                 ModeBalance,
		Enabled:              true,
		ActiveAccountID:      1,
		BalanceIntervalHours: 3,
		BalanceDeltaGB:       10,
		StopStandby:          true,
		Members: []Member{
			{AccountID: 1, Position: 0, TrafficUsed: 55, MaxTraffic: 200, Status: "Running", PublicIP: "1.1.1.1", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, TrafficUsed: 40, MaxTraffic: 200, Status: "Stopped", PublicIP: "2.2.2.2", ShutdownMode: "StopCharging"},
		},
	}

	// Non-evaluation hour (04:00) -> no switch
	resNoop, err := eng.Evaluate(context.Background(), p, time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC))
	if err != nil || resNoop.Action != "none" {
		t.Fatalf("expected no-op off interval, got %+v err=%v", resNoop, err)
	}

	// Evaluation hour (06:00) and delta 15 >= 10 -> switch to acct 2
	resSwitch, err := eng.Evaluate(context.Background(), p, time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC))
	if err != nil || resSwitch.ActiveAccountID != 2 || resSwitch.Action != "balance_switch" {
		t.Fatalf("expected balance switch to 2, got %+v err=%v", resSwitch, err)
	}
}

func TestShiftDailyAndMonthlySchedules(t *testing.T) {
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.ipByAcct[1] = "1.1.1.1"
	ctrl.ipByAcct[2] = "2.2.2.2"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(2))

	// Daily shift: A=12h (0..11), B=12h (12..23)
	daily := Pool{
		ID:              30,
		Mode:            ModeShift,
		ShiftPeriod:     ShiftDaily,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		Members: []Member{
			{AccountID: 1, Position: 0, ShiftValue: 12, Status: "Running", PublicIP: "1.1.1.1", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, ShiftValue: 12, Status: "Stopped", PublicIP: "2.2.2.2", ShutdownMode: "StopCharging"},
		},
	}
	res, err := eng.Evaluate(context.Background(), daily, time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC))
	if err != nil || res.ActiveAccountID != 2 || res.Action != "shift_switch" {
		t.Fatalf("expected daily shift to 2 at 14:00, got %+v err=%v", res, err)
	}

	// Monthly shift: A=10d (1..10), B=remaining (11..31)
	ctrl.events = nil
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	monthly := Pool{
		ID:              31,
		Mode:            ModeShift,
		ShiftPeriod:     ShiftMonthly,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		Members: []Member{
			{AccountID: 1, Position: 0, ShiftValue: 10, Status: "Running", PublicIP: "1.1.1.1", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, ShiftValue: 10, Status: "Stopped", PublicIP: "2.2.2.2", ShutdownMode: "StopCharging"},
		},
	}
	resM, err := eng.Evaluate(context.Background(), monthly, time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC))
	if err != nil || resM.ActiveAccountID != 2 || resM.Action != "shift_switch" {
		t.Fatalf("expected monthly shift to 2 on day 25, got %+v err=%v", resM, err)
	}
}

func TestHandoffSkipsFailedTargetAndFallsThroughToThird(t *testing.T) {
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.statusByAcct[3] = "Stopped"
	ctrl.startErr[2] = errors.New("NoStock")
	ctrl.ipByAcct[3] = "3.3.3.3"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(2))
	p := Pool{
		ID:              40,
		Mode:            ModeRelay,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		Members: []Member{
			{AccountID: 1, Position: 0, OverThreshold: true, Status: "Running", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, OverThreshold: false, Status: "Stopped"},
			{AccountID: 3, Position: 2, OverThreshold: false, Status: "Stopped", PublicIP: "3.3.3.3"},
		},
	}

	res, err := eng.Evaluate(context.Background(), p, time.Now())
	if err != nil || res.ActiveAccountID != 3 || res.Action != "failover" {
		t.Fatalf("expected fallthrough to acct 3, got %+v err=%v", res, err)
	}
}

func TestHandoffStopsStartedVMOnProbeFailureAndAbortsOnDNSError(t *testing.T) {
	// 1. Probe fails on B -> must stop B before moving to C
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.statusByAcct[3] = "Stopped"
	ctrl.ipByAcct[2] = "2.2.2.2"
	ctrl.ipByAcct[3] = "3.3.3.3"
	ctrl.probeErr["2.2.2.2"] = errors.New("connection refused")

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(1))
	p := Pool{
		ID:              50,
		Mode:            ModeRelay,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		ProbePort:       443,
		Members: []Member{
			{AccountID: 1, Position: 0, OverThreshold: true, Status: "Running", ShutdownMode: "StopCharging"},
			{AccountID: 2, Position: 1, OverThreshold: false, Status: "Stopped", ShutdownMode: "StopCharging"},
			{AccountID: 3, Position: 2, OverThreshold: false, Status: "Stopped", ShutdownMode: "StopCharging"},
		},
	}
	res, err := eng.Evaluate(context.Background(), p, time.Now())
	if err != nil || res.ActiveAccountID != 3 {
		t.Fatalf("expected fallthrough to 3, got %+v err=%v", res, err)
	}
	if ctrl.statusByAcct[2] != "Stopped" {
		t.Fatalf("expected failed candidate 2 to be stopped, got %s", ctrl.statusByAcct[2])
	}

	// 2. Cloudflare SyncDNS error -> must stop B and abort WITHOUT starting C!
	ctrl2 := newFakeController()
	ctrl2.statusByAcct[1] = "Running"
	ctrl2.statusByAcct[2] = "Stopped"
	ctrl2.statusByAcct[3] = "Stopped"
	ctrl2.ipByAcct[2] = "2.2.2.2"
	ctrl2.ipByAcct[3] = "3.3.3.3"
	ctrl2.dnsErr = errors.New("cloudflare 500")

	eng2 := NewEngine(ctrl2, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(1))
	p.ProbePort = 0
	_, err2 := eng2.Evaluate(context.Background(), p, time.Now())
	if err2 == nil {
		t.Fatal("expected DNS error to abort handoff")
	}
	if ctrl2.statusByAcct[2] != "Stopped" || ctrl2.statusByAcct[3] != "Stopped" {
		t.Fatalf("DNS error must clean up B and never boot C: statuses=%v", ctrl2.statusByAcct)
	}
}

func TestGlobalFuseNotClearedWhenRecoveryFails(t *testing.T) {
	ctrl := newFakeController()
	ctrl.startErr[1] = errors.New("NoStock")
	ctrl.statusByAcct[1] = "Stopped"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(1))
	p := Pool{
		ID:          60,
		Mode:        ModeRelay,
		Enabled:     true,
		GlobalFused: true,
		Members:     []Member{{AccountID: 1, Position: 0, OverThreshold: false, Status: "Stopped"}},
	}
	res, err := eng.Evaluate(context.Background(), p, time.Now())
	if err == nil {
		t.Fatal("expected recovery failure error")
	}
	if !res.GlobalFused {
		t.Fatal("GlobalFused must stay true when recovery handoff fails")
	}
}

func TestBalanceRespectsDeltaFilterAndShiftDoesNotPingPong(t *testing.T) {
	// Balance: A=50, B=30 (delta 20 >= 10, fails start), C=48 (delta 2 < 10) -> must NOT switch to C!
	ctrl := newFakeController()
	ctrl.statusByAcct[1] = "Running"
	ctrl.statusByAcct[2] = "Stopped"
	ctrl.statusByAcct[3] = "Stopped"
	ctrl.startErr[2] = errors.New("NoStock")
	ctrl.ipByAcct[3] = "3.3.3.3"

	eng := NewEngine(ctrl, WithPollDelay(time.Millisecond), WithMaxWaitAttempts(1))
	bal := Pool{
		ID:                   70,
		Mode:                 ModeBalance,
		Enabled:              true,
		ActiveAccountID:      1,
		BalanceIntervalHours: 3,
		BalanceDeltaGB:       10,
		StopStandby:          true,
		Members: []Member{
			{AccountID: 1, Position: 0, TrafficUsed: 50, Status: "Running"},
			{AccountID: 2, Position: 1, TrafficUsed: 30, Status: "Stopped"},
			{AccountID: 3, Position: 2, TrafficUsed: 48, Status: "Stopped"},
		},
	}
	resBal, err := eng.Evaluate(context.Background(), bal, time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC))
	if err == nil || resBal.ActiveAccountID != 1 {
		t.Fatalf("Balance must NOT switch to acct 3 with delta 2 < 10: res=%+v err=%v", resBal, err)
	}

	// Shift: A=active, B=scheduled (fails start), C=unscheduled -> must stay on A, NOT ping-pong to C!
	shift := Pool{
		ID:              71,
		Mode:            ModeShift,
		ShiftPeriod:     ShiftDaily,
		Enabled:         true,
		ActiveAccountID: 1,
		StopStandby:     true,
		Members: []Member{
			{AccountID: 1, Position: 0, ShiftValue: 8, Status: "Running"},
			{AccountID: 2, Position: 1, ShiftValue: 8, Status: "Stopped"},
			{AccountID: 3, Position: 2, ShiftValue: 8, Status: "Stopped"},
		},
	}
	resShift, errShift := eng.Evaluate(context.Background(), shift, time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC))
	if errShift == nil || resShift.ActiveAccountID != 1 {
		t.Fatalf("Shift must stay on active 1 when scheduled 2 fails, not ping-pong to 3: res=%+v err=%v", resShift, errShift)
	}
}
