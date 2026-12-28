package storage

import (
	"context"
	"database/sql"
)

// TrackCredentialCleanup records a potential orphan before a secret is written
// to Keychain. A successful profile save consumes the cleanup record.
func (s *Store) TrackCredentialCleanup(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO credential_cleanup (credential_id) VALUES (?)`, id)
	return err
}

func scheduleCredentialCleanup(ctx context.Context, tx *sql.Tx, id string) error {
	if id == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO credential_cleanup (credential_id)
		SELECT ? WHERE NOT EXISTS (SELECT 1 FROM server_profiles WHERE credential_id = ?)`, id, id)
	return err
}

func (s *Store) PendingCredentialCleanup(ctx context.Context) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ids, err := queryStrings(ctx, tx, `SELECT credential_id FROM credential_cleanup AS c
		WHERE NOT EXISTS (SELECT 1 FROM server_profiles AS p WHERE p.credential_id = c.credential_id)`)
	if err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}

func (s *Store) CompleteCredentialCleanup(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM credential_cleanup WHERE credential_id = ?`, id)
	return err
}
