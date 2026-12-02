package engine

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/domain"
	"github.com/wang4386/CDT-Monitor/internal/store"
)

func TestSummaryTrafficScopeAndDeduplication(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := domain.Config{
		AdminPassword:    "Strong-Password-42!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{AccessKeyID: "LTAI-shared-key-secret", AccessKeySecret: "sec-1", RegionID: "cn-hongkong", InstanceID: "i-hk-1", MaxTraffic: 200, Remark: "HK-1"},
			{AccessKeyID: "LTAI-shared-key-secret", AccessKeySecret: "sec-1", RegionID: "ap-southeast-1", InstanceID: "i-sg-1", MaxTraffic: 200, Remark: "SG-1"},
			{AccessKeyID: "LTAI-shared-key-secret", AccessKeySecret: "sec-1", RegionID: "cn-hangzhou", InstanceID: "i-hz-1", MaxTraffic: 20, Remark: "HZ-1"},
			{AccessKeyID: "LTAI-other-key-999999", AccessKeySecret: "sec-2", RegionID: "cn-hongkong", InstanceID: "i-hk-2", MaxTraffic: 200, Remark: "HK-2"},
		},
	}
	if err := st.Setup(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	accounts, err := st.ListAccounts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tOlder := time.Date(2026, 12, 1, 9, 45, 0, 0, time.UTC)
	tNewer := time.Date(2026, 12, 1, 9, 50, 0, 0, time.UTC)
	// Same shared international pool: HK-1 has newer poll with lower traffic (e.g. month-reset / fresher poll).
	if err := st.UpdateRuntime(t.Context(), accounts[0].ID, 18.53, domain.StatusRunning, tNewer); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateRuntime(t.Context(), accounts[1].ID, 25.10, domain.StatusRunning, tOlder); err != nil {
		t.Fatal(err)
	}
	// Same AK but china domestic CDT pool (cn-hangzhou).
	if err := st.UpdateRuntime(t.Context(), accounts[2].ID, 3.20, domain.StatusRunning, tNewer); err != nil {
		t.Fatal(err)
	}
	// Different AK in international pool.
	if err := st.UpdateRuntime(t.Context(), accounts[3].ID, 12.00, domain.StatusRunning, tNewer); err != nil {
		t.Fatal(err)
	}

	eng := New(st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	summaries, _, err := eng.Summary(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 4 {
		t.Fatalf("expected 4 summaries, got %d", len(summaries))
	}

	// Never leak raw AccessKeyID in TrafficScope.
	for _, s := range summaries {
		if s.TrafficScope == "" {
			t.Fatalf("expected non-empty TrafficScope for account %d", s.ID)
		}
		if strings.Contains(s.TrafficScope, "LTAI-shared-key-secret") || strings.Contains(s.TrafficScope, "LTAI-other-key-999999") {
			t.Fatalf("TrafficScope leaked raw AccessKeyID: %q", s.TrafficScope)
		}
	}

	// HK + SG on same AK share international TrafficScope.
	if summaries[0].TrafficScope != summaries[1].TrafficScope {
		t.Fatalf("expected hk & sg on same AK to share TrafficScope: %q != %q", summaries[0].TrafficScope, summaries[1].TrafficScope)
	}
	if !strings.HasPrefix(summaries[0].TrafficScope, "international:") {
		t.Fatalf("expected international prefix, got %q", summaries[0].TrafficScope)
	}
	// China class on same AK must be distinct.
	if !strings.HasPrefix(summaries[2].TrafficScope, "china:") {
		t.Fatalf("expected china prefix, got %q", summaries[2].TrafficScope)
	}
	if summaries[2].TrafficScope == summaries[0].TrafficScope {
		t.Fatalf("expected china and international pools to differ")
	}
	// Different AK must be distinct.
	if summaries[3].TrafficScope == summaries[0].TrafficScope {
		t.Fatalf("expected different AKs to have distinct TrafficScope")
	}

	// Deduplicated sum: 18.53 (freshest international AK1) + 3.20 (china AK1) + 12.00 (international AK2) = 33.73
	// Deduplicated quota: 200 + 20 + 200 = 420
	used, quota := AggregateTraffic(summaries)
	if used != 33.73 || quota != 420 {
		t.Fatalf("AggregateTraffic = (%v, %v), want (33.73, 420)", used, quota)
	}
}

func TestAggregateTrafficEdgeCases(t *testing.T) {
	validTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// Zero/epoch LastUpdated loses to any valid timestamp even with larger FlowUsed.
	accounts := []domain.AccountSummary{
		{ID: 1, TrafficScope: "international:aaa", FlowUsed: 99.0, FlowTotal: 200, LastUpdated: time.Unix(0, 0).UTC()},
		{ID: 2, TrafficScope: "international:aaa", FlowUsed: 18.53, FlowTotal: 250, LastUpdated: validTime},
		// Empty TrafficScope falls back to per-account ID without collapsing.
		{ID: 3, TrafficScope: "", FlowUsed: 5.0, FlowTotal: 100, LastUpdated: validTime},
		{ID: 4, TrafficScope: "", FlowUsed: 7.5, FlowTotal: 100, LastUpdated: validTime},
	}
	used, quota := AggregateTraffic(accounts)
	if used != 31.03 || quota != 450 {
		t.Fatalf("AggregateTraffic = (%v, %v), want (31.03, 450)", used, quota)
	}

	// Tied timestamps fall back to max FlowUsed.
	tied := []domain.AccountSummary{
		{ID: 1, TrafficScope: "china:bbb", FlowUsed: 10.1, FlowTotal: 20, LastUpdated: validTime},
		{ID: 2, TrafficScope: "china:bbb", FlowUsed: 12.4, FlowTotal: 20, LastUpdated: validTime},
	}
	used, quota = AggregateTraffic(tied)
	if used != 12.4 || quota != 20 {
		t.Fatalf("tied AggregateTraffic = (%v, %v), want (12.4, 20)", used, quota)
	}
}
