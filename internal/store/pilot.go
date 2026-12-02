package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wang4386/CDT-Monitor/internal/ddns"
	"github.com/wang4386/CDT-Monitor/internal/komari"
	"github.com/wang4386/CDT-Monitor/internal/pool"
)

const pilotSchema = `
CREATE TABLE IF NOT EXISTS pilot_pools (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    mode TEXT NOT NULL DEFAULT 'relay',
    enabled INTEGER NOT NULL DEFAULT 1,
    active_account_id INTEGER NOT NULL DEFAULT 0,
    balance_interval_hours INTEGER NOT NULL DEFAULT 3,
    balance_delta_gb REAL NOT NULL DEFAULT 10,
    shift_period TEXT NOT NULL DEFAULT 'daily',
    stop_standby INTEGER NOT NULL DEFAULT 1,
    max_start_failures INTEGER NOT NULL DEFAULT 3,
    probe_port INTEGER NOT NULL DEFAULT 0,
    global_fused INTEGER NOT NULL DEFAULT 0,
    last_eval_hour_key TEXT NOT NULL DEFAULT '',
    last_switch_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS pilot_pool_members (
    pool_id INTEGER NOT NULL,
    account_id INTEGER NOT NULL,
    position INTEGER NOT NULL DEFAULT 0,
    shift_value INTEGER NOT NULL DEFAULT 12,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (pool_id, account_id)
);
CREATE TABLE IF NOT EXISTS pilot_ddns_records (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    zone_id TEXT NOT NULL,
    api_token TEXT NOT NULL DEFAULT '',
    record_type TEXT NOT NULL DEFAULT 'A',
    proxied INTEGER NOT NULL DEFAULT 0,
    ttl INTEGER NOT NULL DEFAULT 60,
    probe_port INTEGER NOT NULL DEFAULT 0,
    target_type TEXT NOT NULL DEFAULT 'pool',
    target_id INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_ip TEXT NOT NULL DEFAULT '',
    last_sync_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS pilot_komari_bindings (
    account_id INTEGER PRIMARY KEY,
    node_uuid TEXT NOT NULL,
    node_name TEXT NOT NULL DEFAULT '',
    sync_limit INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    last_synced_gb REAL NOT NULL DEFAULT 0,
    last_sync_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT ''
);
`

func (s *Store) migratePilot(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, pilotSchema); err != nil {
		return err
	}
	return s.seedLegacyExtensionFlags(ctx)
}

func (s *Store) seedLegacyExtensionFlags(ctx context.Context) error {
	seedIfNotSet := func(extID string, query string) error {
		key := "ext_enabled_" + extID
		if _, ok, err := s.GetSetting(ctx, key); err != nil || ok {
			return err
		}
		var count int
		if err := s.db.QueryRowContext(ctx, query).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO settings(key, value) VALUES(?, 'true')`, key)
			return err
		}
		return nil
	}
	if err := seedIfNotSet("pools", `SELECT COUNT(1) FROM pilot_pools`); err != nil {
		return err
	}
	if err := seedIfNotSet("ddns", `SELECT COUNT(1) FROM pilot_ddns_records`); err != nil {
		return err
	}
	return seedIfNotSet("komari", `SELECT (SELECT COUNT(1) FROM pilot_komari_bindings) + (SELECT COUNT(1) FROM settings WHERE key='pilot_komari_enabled' AND value IN ('1', 'true'))`)
}

// IsAccountInEnabledPool reports whether an account is managed by an enabled traffic pool.
func (s *Store) IsAccountInEnabledPool(ctx context.Context, accountID int64) (bool, error) {
	val, ok, err := s.GetSetting(ctx, "ext_enabled_pools")
	if err != nil {
		return false, err
	}
	if !ok || (val != "1" && !strings.EqualFold(val, "true")) {
		return false, nil
	}
	var count int
	err = s.db.QueryRowContext(ctx, `
		SELECT COUNT(1)
		FROM pilot_pool_members m
		JOIN pilot_pools p ON p.id = m.pool_id
		WHERE m.account_id = ? AND p.enabled = 1`, accountID).Scan(&count)
	return count > 0, err
}

// UpdateInstanceStateOnly updates ECS status and optional public IPs WITHOUT touching
// accounts.traffic_used or accounts.updated_at (preserving engine.go's CDT poll timer).
func (s *Store) UpdateInstanceStateOnly(ctx context.Context, id int64, status, publicIP, publicIPv6 string, updateIPv6 bool) error {
	now := time.Now().UTC().Unix()
	if publicIP != "" && updateIPv6 {
		_, err := s.db.ExecContext(ctx,
			`UPDATE accounts SET instance_status=?, public_ip=?, public_ipv6=?, ip_updated_at=? WHERE id=?`,
			status, publicIP, publicIPv6, now, id)
		return err
	}
	if publicIP != "" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE accounts SET instance_status=?, public_ip=?, ip_updated_at=? WHERE id=?`,
			status, publicIP, now, id)
		return err
	}
	if updateIPv6 && publicIPv6 != "" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE accounts SET instance_status=?, public_ipv6=?, ip_updated_at=? WHERE id=?`,
			status, publicIPv6, now, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE accounts SET instance_status=? WHERE id=?`, status, id)
	return err
}

// --- Pools ---

func (s *Store) ListPools(ctx context.Context) ([]pool.Pool, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, mode, enabled, active_account_id, balance_interval_hours, balance_delta_gb,
		       shift_period, stop_standby, max_start_failures, probe_port, global_fused, last_eval_hour_key, last_switch_at
		FROM pilot_pools ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pools []pool.Pool
	for rows.Next() {
		var p pool.Pool
		var enabled, stopStandby, globalFused int
		var lastSwitch int64
		if err := rows.Scan(&p.ID, &p.Name, &p.Mode, &enabled, &p.ActiveAccountID,
			&p.BalanceIntervalHours, &p.BalanceDeltaGB, &p.ShiftPeriod, &stopStandby,
			&p.MaxStartFailures, &p.ProbePort, &globalFused, &p.LastEvalHourKey, &lastSwitch); err != nil {
			return nil, err
		}
		p.Enabled = enabled != 0
		p.StopStandby = stopStandby != 0
		p.GlobalFused = globalFused != 0
		if lastSwitch > 0 {
			p.LastSwitchAt = time.Unix(lastSwitch, 0).UTC()
		}
		pools = append(pools, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range pools {
		members, err := s.listPoolMembers(ctx, pools[i].ID)
		if err != nil {
			return nil, err
		}
		pools[i].Members = members
	}
	if pools == nil {
		pools = []pool.Pool{}
	}
	return pools, nil
}

func (s *Store) listPoolMembers(ctx context.Context, poolID int64) ([]pool.Member, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT account_id, position, shift_value, consecutive_failures
		FROM pilot_pool_members WHERE pool_id=? ORDER BY position ASC, account_id ASC`, poolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pool.Member
	for rows.Next() {
		var m pool.Member
		if err := rows.Scan(&m.AccountID, &m.Position, &m.ShiftValue, &m.ConsecutiveFailures); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if out == nil {
		out = []pool.Member{}
	}
	return out, rows.Err()
}

func (s *Store) SavePool(ctx context.Context, p pool.Pool) (int64, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return 0, errors.New("pool name is required")
	}
	if p.Mode != pool.ModeRelay && p.Mode != pool.ModeBalance && p.Mode != pool.ModeShift {
		p.Mode = pool.ModeRelay
	}
	if p.ShiftPeriod != pool.ShiftDaily && p.ShiftPeriod != pool.ShiftMonthly {
		p.ShiftPeriod = pool.ShiftDaily
	}
	if p.BalanceIntervalHours <= 0 {
		p.BalanceIntervalHours = 3
	}
	if p.BalanceDeltaGB <= 0 {
		p.BalanceDeltaGB = 10
	}
	if p.MaxStartFailures <= 0 {
		p.MaxStartFailures = 3
	}

	var id int64 = p.ID
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// Enforce cross-pool exclusivity so no account is fought over by two pools.
		seen := make(map[int64]bool, len(p.Members))
		for _, m := range p.Members {
			if m.AccountID <= 0 || seen[m.AccountID] {
				continue
			}
			seen[m.AccountID] = true
			var otherPoolName string
			err := tx.QueryRowContext(ctx, `
				SELECT p.name FROM pilot_pool_members m
				JOIN pilot_pools p ON p.id = m.pool_id
				WHERE m.account_id = ? AND m.pool_id != ? LIMIT 1`, m.AccountID, id).Scan(&otherPoolName)
			if err == nil {
				return fmt.Errorf("账号 #%d 已属于流量池 %q，不能重复加入多个池", m.AccountID, otherPoolName)
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		if id == 0 {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO pilot_pools(name, mode, enabled, active_account_id, balance_interval_hours, balance_delta_gb,
				                        shift_period, stop_standby, max_start_failures, probe_port, global_fused)
				VALUES(?,?,?,?,?,?,?,?,?,?,0)`,
				p.Name, p.Mode, boolInt(p.Enabled), p.ActiveAccountID, p.BalanceIntervalHours, p.BalanceDeltaGB,
				p.ShiftPeriod, boolInt(p.StopStandby), p.MaxStartFailures, p.ProbePort)
			if err != nil {
				return err
			}
			id, err = res.LastInsertId()
			if err != nil {
				return err
			}
		} else {
			// Preserve scheduler-owned active_account_id & consecutive_failures so UI edits never roll back live rotation state.
			var existingActive int64
			_ = tx.QueryRowContext(ctx, `SELECT active_account_id FROM pilot_pools WHERE id=?`, id).Scan(&existingActive)
			if existingActive > 0 && !seen[existingActive] {
				existingActive = 0
			}
			prevFails := make(map[int64]int)
			if fRows, fErr := tx.QueryContext(ctx, `SELECT account_id, consecutive_failures FROM pilot_pool_members WHERE pool_id=?`, id); fErr == nil {
				for fRows.Next() {
					var aid int64
					var fails int
					if fRows.Scan(&aid, &fails) == nil {
						prevFails[aid] = fails
					}
				}
				fRows.Close()
			}

			if _, err := tx.ExecContext(ctx, `
				UPDATE pilot_pools SET name=?, mode=?, enabled=?, active_account_id=?, balance_interval_hours=?,
				       balance_delta_gb=?, shift_period=?, stop_standby=?, max_start_failures=?, probe_port=?
				WHERE id=?`,
				p.Name, p.Mode, boolInt(p.Enabled), existingActive, p.BalanceIntervalHours,
				p.BalanceDeltaGB, p.ShiftPeriod, boolInt(p.StopStandby), p.MaxStartFailures, p.ProbePort, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM pilot_pool_members WHERE pool_id=?`, id); err != nil {
				return err
			}
			for idx := range p.Members {
				if f, ok := prevFails[p.Members[idx].AccountID]; ok {
					p.Members[idx].ConsecutiveFailures = f
				}
			}
		}

		pos := 0
		written := make(map[int64]bool, len(p.Members))
		for _, m := range p.Members {
			if m.AccountID <= 0 || written[m.AccountID] {
				continue
			}
			written[m.AccountID] = true
			sv := m.ShiftValue
			if sv <= 0 {
				sv = 12
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO pilot_pool_members(pool_id, account_id, position, shift_value, consecutive_failures)
				VALUES(?,?,?,?,?)`, id, m.AccountID, pos, sv, m.ConsecutiveFailures); err != nil {
				return err
			}
			pos++
		}
		return nil
	})
	return id, err
}

func (s *Store) UpdatePoolRuntime(ctx context.Context, poolID int64, res pool.Result, switched bool) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if switched {
			if _, err := tx.ExecContext(ctx, `
				UPDATE pilot_pools SET active_account_id=?, global_fused=?, last_eval_hour_key=?, last_switch_at=? WHERE id=?`,
				res.ActiveAccountID, boolInt(res.GlobalFused), res.LastEvalHourKey, time.Now().UTC().Unix(), poolID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE pilot_pools SET active_account_id=?, global_fused=?, last_eval_hour_key=? WHERE id=?`,
				res.ActiveAccountID, boolInt(res.GlobalFused), res.LastEvalHourKey, poolID); err != nil {
				return err
			}
		}
		for acctID, fails := range res.Failures {
			if _, err := tx.ExecContext(ctx, `
				UPDATE pilot_pool_members SET consecutive_failures=? WHERE pool_id=? AND account_id=?`,
				fails, poolID, acctID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) DeletePool(ctx context.Context, poolID int64) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM pilot_pool_members WHERE pool_id=?`, poolID); err != nil {
			return err
		}
		// Disable any DDNS records referencing this deleted pool to prevent orphan syncs.
		if _, err := tx.ExecContext(ctx, `UPDATE pilot_ddns_records SET enabled=0, last_error='bound pool deleted' WHERE target_type='pool' AND target_id=?`, poolID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM pilot_pools WHERE id=?`, poolID)
		return err
	})
}

// --- Cloudflare DDNS Records ---

func (s *Store) ListPilotDDNSRecords(ctx context.Context, includeSecret bool) ([]ddns.RecordConfig, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, zone_id, api_token, record_type, proxied, ttl, probe_port, target_type, target_id, enabled, last_ip, last_sync_at, last_error
		FROM pilot_ddns_records ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ddns.RecordConfig
	for rows.Next() {
		var r ddns.RecordConfig
		var encToken string
		var proxied, enabled int
		var lastSync int64
		if err := rows.Scan(&r.ID, &r.Name, &r.ZoneID, &encToken, &r.RecordType, &proxied, &r.TTL, &r.ProbePort,
			&r.TargetType, &r.TargetID, &enabled, &r.LastIP, &lastSync, &r.LastError); err != nil {
			return nil, err
		}
		r.Proxied = proxied != 0
		r.Enabled = enabled != 0
		r.TokenConfigured = encToken != ""
		if includeSecret && encToken != "" {
			plain, err := s.Decrypt(encToken)
			if err != nil {
				return nil, err
			}
			r.APIToken = plain
		}
		if lastSync > 0 {
			r.LastSyncAt = time.Unix(lastSync, 0).UTC()
		}
		out = append(out, r)
	}
	if out == nil {
		out = []ddns.RecordConfig{}
	}
	return out, rows.Err()
}

func (s *Store) SavePilotDDNSRecord(ctx context.Context, rec ddns.RecordConfig) (int64, error) {
	rec.Name = strings.TrimSpace(rec.Name)
	rec.ZoneID = strings.TrimSpace(rec.ZoneID)
	rec.RecordType = strings.ToUpper(strings.TrimSpace(rec.RecordType))
	if rec.Name == "" || rec.ZoneID == "" {
		return 0, errors.New("ddns record name and zone_id are required")
	}
	if rec.RecordType != "A" && rec.RecordType != "AAAA" {
		rec.RecordType = "A"
	}
	if rec.TTL <= 0 {
		rec.TTL = 60
	}
	if rec.TargetType != "account" && rec.TargetType != "pool" {
		rec.TargetType = "pool"
	}
	if rec.TargetID <= 0 {
		return 0, errors.New("ddns target_id is required")
	}

	var encToken string
	if strings.TrimSpace(rec.APIToken) != "" {
		var err error
		encToken, err = s.Encrypt(strings.TrimSpace(rec.APIToken))
		if err != nil {
			return 0, err
		}
	} else if rec.ID > 0 {
		_ = s.db.QueryRowContext(ctx, `SELECT api_token FROM pilot_ddns_records WHERE id=?`, rec.ID).Scan(&encToken)
	}
	if rec.Enabled && encToken == "" {
		hasDefault, defErr := s.HasDefaultDDNSToken(ctx)
		if defErr != nil {
			return 0, defErr
		}
		if !hasDefault {
			return 0, errors.New("请先配置全局 Cloudflare API Token 或为此记录单独填写 Token")
		}
	}

	if rec.ID == 0 {
		res, err := s.db.ExecContext(ctx, `
			INSERT INTO pilot_ddns_records(name, zone_id, api_token, record_type, proxied, ttl, probe_port, target_type, target_id, enabled)
			VALUES(?,?,?,?,?,?,?,?,?,?)`,
			rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.TargetType, rec.TargetID, boolInt(rec.Enabled))
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	// Reset last_ip on edit so changed TTL/proxied/name/zone_id triggers re-sync on next tick.
	_, err := s.db.ExecContext(ctx, `
		UPDATE pilot_ddns_records SET name=?, zone_id=?, api_token=?, record_type=?, proxied=?, ttl=?, probe_port=?, target_type=?, target_id=?, enabled=?, last_ip=''
		WHERE id=?`,
		rec.Name, rec.ZoneID, encToken, rec.RecordType, boolInt(rec.Proxied), rec.TTL, rec.ProbePort, rec.TargetType, rec.TargetID, boolInt(rec.Enabled), rec.ID)
	return rec.ID, err
}

func (s *Store) UpdatePilotDDNSStatus(ctx context.Context, id int64, ip, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pilot_ddns_records SET last_ip=?, last_sync_at=?, last_error=? WHERE id=?`,
		ip, time.Now().UTC().Unix(), lastErr, id)
	return err
}

func (s *Store) DeletePilotDDNSRecord(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pilot_ddns_records WHERE id=?`, id)
	return err
}

// --- Komari Integration Config & Bindings ---

func (s *Store) GetKomariConfig(ctx context.Context, includeSecret bool) (komari.Config, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN ('pilot_komari_enabled', 'pilot_komari_base_url', 'pilot_komari_api_key')`)
	if err != nil {
		return komari.Config{}, err
	}
	defer rows.Close()
	settings := make(map[string]string, 3)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return komari.Config{}, err
		}
		settings[k] = v
	}
	if err := rows.Err(); err != nil {
		return komari.Config{}, err
	}
	cfg := komari.Config{
		Enabled:          boolSetting(settings, "pilot_komari_enabled", false),
		BaseURL:          valueOr(settings, "pilot_komari_base_url", "http://127.0.0.1:25774"),
		APIKeyConfigured: strings.TrimSpace(settings["pilot_komari_api_key"]) != "",
	}
	if includeSecret && cfg.APIKeyConfigured {
		plain, err := s.Decrypt(settings["pilot_komari_api_key"])
		if err != nil {
			return komari.Config{}, err
		}
		cfg.APIKey = plain
	}
	return cfg, nil
}

func (s *Store) SaveKomariConfig(ctx context.Context, cfg komari.Config) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := putSettingTx(ctx, tx, "pilot_komari_enabled", boolString(cfg.Enabled)); err != nil {
			return err
		}
		if err := putSettingTx(ctx, tx, "pilot_komari_base_url", strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")); err != nil {
			return err
		}
		if strings.TrimSpace(cfg.APIKey) != "" {
			enc, err := s.Encrypt(strings.TrimSpace(cfg.APIKey))
			if err != nil {
				return err
			}
			if err := putSettingTx(ctx, tx, "pilot_komari_api_key", enc); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ListKomariBindings(ctx context.Context) ([]komari.Binding, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT account_id, node_uuid, node_name, sync_limit, enabled, last_synced_gb, last_sync_at, last_error
		FROM pilot_komari_bindings ORDER BY account_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []komari.Binding
	for rows.Next() {
		var b komari.Binding
		var syncLimit, enabled int
		var lastSync int64
		if err := rows.Scan(&b.AccountID, &b.NodeUUID, &b.NodeName, &syncLimit, &enabled, &b.LastSyncedGB, &lastSync, &b.LastError); err != nil {
			return nil, err
		}
		b.SyncLimit = syncLimit != 0
		b.Enabled = enabled != 0
		if lastSync > 0 {
			b.LastSyncAt = time.Unix(lastSync, 0).UTC()
		}
		out = append(out, b)
	}
	if out == nil {
		out = []komari.Binding{}
	}
	return out, rows.Err()
}

func (s *Store) SaveKomariBinding(ctx context.Context, b komari.Binding) error {
	if b.AccountID <= 0 || strings.TrimSpace(b.NodeUUID) == "" {
		return errors.New("account_id and node_uuid are required")
	}
	// Reset last_sync_at/last_error on update so changed node_uuid or sync_limit immediately re-syncs.
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pilot_komari_bindings(account_id, node_uuid, node_name, sync_limit, enabled)
		VALUES(?,?,?,?,?)
		ON CONFLICT(account_id) DO UPDATE SET node_uuid=excluded.node_uuid, node_name=excluded.node_name,
		  sync_limit=excluded.sync_limit, enabled=excluded.enabled, last_sync_at=0, last_error=''`,
		b.AccountID, strings.TrimSpace(b.NodeUUID), strings.TrimSpace(b.NodeName), boolInt(b.SyncLimit), boolInt(b.Enabled))
	return err
}

func (s *Store) UpdateKomariBindingStatus(ctx context.Context, accountID int64, usedGB float64, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pilot_komari_bindings SET last_synced_gb=?, last_sync_at=?, last_error=? WHERE account_id=?`,
		usedGB, time.Now().UTC().Unix(), lastErr, accountID)
	return err
}

func (s *Store) DeleteKomariBinding(ctx context.Context, accountID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pilot_komari_bindings WHERE account_id=?`, accountID)
	return err
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
