package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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
