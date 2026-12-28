package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
)

type TrustedHostKey struct {
	Host        string
	Port        int
	Algorithm   string
	PublicKey   []byte
	Fingerprint string
}

var ErrTrustChanged = errors.New("host trust changed since confirmation was requested")

func (s *Store) TrustedKey(ctx context.Context, host string, port int) (*TrustedHostKey, error) {
	key := TrustedHostKey{Host: host, Port: port}
	err := s.db.QueryRowContext(ctx, `SELECT algorithm, public_key, fingerprint
		FROM trusted_host_keys WHERE host = ? AND port = ?`, host, port).
		Scan(&key.Algorithm, &key.PublicKey, &key.Fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &key, nil
}

// ConfirmTrustedKey compares the previously displayed key before replacing
// trust. Concurrent confirmations cannot silently overwrite one another.
func (s *Store) ConfirmTrustedKey(ctx context.Context, key TrustedHostKey, previous []byte) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current []byte
	err = tx.QueryRowContext(ctx, `SELECT public_key FROM trusted_host_keys WHERE host = ? AND port = ?`,
		key.Host, key.Port).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if bytes.Equal(current, key.PublicKey) {
		return tx.Commit()
	}
	if !bytes.Equal(current, previous) {
		return ErrTrustChanged
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO trusted_host_keys
		(host, port, algorithm, public_key, fingerprint) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(host, port) DO UPDATE SET algorithm = excluded.algorithm,
		public_key = excluded.public_key, fingerprint = excluded.fingerprint`,
		key.Host, key.Port, key.Algorithm, key.PublicKey, key.Fingerprint)
	if err != nil {
		return err
	}
	return tx.Commit()
}
