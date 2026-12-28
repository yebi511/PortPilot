package storage

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) Setting(ctx context.Context, name string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM app_settings WHERE name=?`, name).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Store) SetSetting(ctx context.Context, name, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO app_settings(name,value) VALUES (?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, name, value)
	return err
}
