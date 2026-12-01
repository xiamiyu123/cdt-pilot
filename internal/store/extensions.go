package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wang4386/CDT-Monitor/internal/aliyun"
)

const defaultDDNSTokenSettingKey = "ext_ddns_default_api_token"

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value,
	)
	return err
}

func (s *Store) HasDefaultDDNSToken(ctx context.Context) (bool, error) {
	val, ok, err := s.GetSetting(ctx, defaultDDNSTokenSettingKey)
	if err != nil {
		return false, err
	}
	return ok && strings.TrimSpace(val) != "", nil
}

func (s *Store) GetDefaultDDNSToken(ctx context.Context) (string, error) {
	enc, ok, err := s.GetSetting(ctx, defaultDDNSTokenSettingKey)
	if err != nil || !ok || strings.TrimSpace(enc) == "" {
		return "", err
	}
	return s.Decrypt(enc)
}

func (s *Store) SetDefaultDDNSToken(ctx context.Context, token string) error {
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return s.SetSetting(ctx, defaultDDNSTokenSettingKey, "")
	}
	enc, err := s.Encrypt(trimmed)
	if err != nil {
		return err
	}
	return s.SetSetting(ctx, defaultDDNSTokenSettingKey, enc)
}

func networkIsolationKey(accountID int64) string {
	return fmt.Sprintf("net_isolate_account_%d", accountID)
}

func (s *Store) GetNetworkIsolationState(ctx context.Context, accountID int64) (aliyun.IsolationState, bool, error) {
	val, ok, err := s.GetSetting(ctx, networkIsolationKey(accountID))
	if err != nil || !ok || strings.TrimSpace(val) == "" {
		return aliyun.IsolationState{}, false, err
	}
	var state aliyun.IsolationState
	if err := json.Unmarshal([]byte(val), &state); err != nil {
		return aliyun.IsolationState{}, false, err
	}
	if strings.TrimSpace(state.IsolationGroupID) == "" {
		return aliyun.IsolationState{}, false, nil
	}
	return state, true, nil
}

func (s *Store) SaveNetworkIsolationState(ctx context.Context, accountID int64, state aliyun.IsolationState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return s.SetSetting(ctx, networkIsolationKey(accountID), string(raw))
}

func (s *Store) ClearNetworkIsolationState(ctx context.Context, accountID int64) error {
	return s.ClearNetworkIsolationStateAndEvents(ctx, accountID)
}

// ClearNetworkIsolationStateAndEvents atomically removes the stored isolation
// snapshot and any associated action markers in a single SQLite transaction.
func (s *Store) ClearNetworkIsolationStateAndEvents(ctx context.Context, accountID int64, eventKeys ...string) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, networkIsolationKey(accountID)); err != nil {
			return err
		}
		for _, k := range eventKeys {
			if strings.TrimSpace(k) == "" {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM action_events WHERE event_key=?`, k); err != nil {
				return err
			}
		}
		return nil
	})
}
