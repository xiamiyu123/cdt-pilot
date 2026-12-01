package store

import (
	"context"
	"testing"

	"github.com/wang4386/CDT-Monitor/internal/domain"
)

func TestSetupPreservesPreExistingAccountsAndSettings(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	falseVal := false
	preCfg := domain.Config{
		TrafficThreshold: 88,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		ContinuousFuse:   &falseVal,
		APIInterval:      60,
		Timezone:         "Asia/Tokyo",
		DailyReportTime:  "21:00",
		Accounts: []domain.Account{
			{
				AccessKeyID:     "LTAIPre",
				AccessKeySecret: "pre-secret",
				RegionID:        "cn-hongkong",
				InstanceID:      "i-pre",
				MaxTraffic:      200,
				SiteType:        "china",
				Remark:          "HK-Pre",
			},
		},
	}
	if err := st.SaveConfig(ctx, preCfg); err != nil {
		t.Fatalf("SaveConfig pre-setup: %v", err)
	}
	initialized, err := st.IsInitialized(ctx)
	if err != nil || initialized {
		t.Fatalf("expected initialized=false before Setup, got initialized=%v err=%v", initialized, err)
	}

	// Simulate web setup submitting empty accounts list and default settings.
	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-99!",
		TrafficThreshold: 95,
		ShutdownMode:     "KeepCharging",
		ThresholdAction:  "notify_only",
		APIInterval:      600,
		Timezone:         "Asia/Shanghai",
		DailyReportTime:  "22:00",
		Accounts:         []domain.Account{},
	}); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	initialized, err = st.IsInitialized(ctx)
	if err != nil || !initialized {
		t.Fatalf("expected initialized=true after Setup, got initialized=%v err=%v", initialized, err)
	}

	got, err := st.GetConfig(ctx)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if len(got.Accounts) != 1 || got.Accounts[0].InstanceID != "i-pre" || got.Accounts[0].Remark != "HK-Pre" {
		t.Fatalf("expected pre-existing account i-pre to be preserved, got %+v", got.Accounts)
	}
	if got.APIInterval != 60 || got.TrafficThreshold != 88 || got.Timezone != "Asia/Tokyo" {
		t.Fatalf("expected pre-existing settings to be preserved, got interval=%d threshold=%d tz=%s", got.APIInterval, got.TrafficThreshold, got.Timezone)
	}
	if got.ContinuousFuse == nil || *got.ContinuousFuse {
		t.Fatalf("expected pre-existing continuous_fuse=false to be preserved, got %v", got.ContinuousFuse)
	}
}

func TestSetupAppendsAccountsWithoutDeletingExisting(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.SaveConfig(ctx, domain.Config{
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{
				AccessKeyID:     "LTAIPre",
				AccessKeySecret: "pre-secret",
				RegionID:        "cn-hongkong",
				InstanceID:      "i-pre",
				MaxTraffic:      200,
				SiteType:        "china",
				Remark:          "HK-Pre",
			},
		},
	}); err != nil {
		t.Fatalf("SaveConfig pre-setup: %v", err)
	}

	if err := st.Setup(ctx, domain.Config{
		AdminPassword:    "Strong-Password-99!",
		TrafficThreshold: 95,
		ShutdownMode:     "StopCharging",
		ThresholdAction:  "stop_and_notify",
		APIInterval:      60,
		Timezone:         "Asia/Shanghai",
		Accounts: []domain.Account{
			{
				AccessKeyID:     "LTAINew",
				AccessKeySecret: "new-secret",
				RegionID:        "ap-southeast-1",
				InstanceID:      "i-new",
				MaxTraffic:      200,
				SiteType:        "international",
				Remark:          "SG-New",
			},
		},
	}); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	got, err := st.GetConfig(ctx)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if len(got.Accounts) != 2 {
		t.Fatalf("expected both i-pre and i-new after Setup, got %d accounts: %+v", len(got.Accounts), got.Accounts)
	}
	seen := map[string]bool{}
	for _, a := range got.Accounts {
		seen[a.InstanceID] = true
	}
	if !seen["i-pre"] || !seen["i-new"] {
		t.Fatalf("expected both i-pre and i-new, got %+v", seen)
	}
}
