package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type AuthMethod string

const (
	AuthPassword   AuthMethod = "password"
	AuthPrivateKey AuthMethod = "private-key"
	AuthAgent      AuthMethod = "agent"
)

// ServerProfile stores connection information and opaque credential references.
// Passwords and private-key passphrases are kept in Keychain instead.
type ServerProfile struct {
	ID                     string     `json:"id"`
	Name                   string     `json:"name"`
	Host                   string     `json:"host"`
	Port                   int        `json:"port"`
	Username               string     `json:"username"`
	AuthMethod             AuthMethod `json:"authMethod"`
	PrivateKeyPath         string     `json:"privateKeyPath"`
	CredentialID           string     `json:"credentialId"`
	InitialRemoteDirectory string     `json:"initialRemoteDirectory"`
	ConnectionLimit        int        `json:"connectionLimit"`
	JumpHostIDs            []string   `json:"jumpHostIds"`
}

const profileColumns = `id, name, host, port, username, auth_method,
private_key_path, credential_id, initial_remote_directory, connection_limit`

// SaveProfile atomically updates a profile and its ordered jump-host references.
func (s *Store) SaveProfile(ctx context.Context, profile ServerProfile) error {
	return s.SaveProfiles(ctx, []ServerProfile{profile})
}

// SaveProfiles commits a group of profile updates and their relationships in
// one transaction. All profile rows are written before their jump references.
func (s *Store) SaveProfiles(ctx context.Context, profiles []ServerProfile) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	previousCredentials := make(map[string]string, len(profiles))
	for _, profile := range profiles {
		var previousCredential string
		if err := tx.QueryRowContext(ctx, `SELECT credential_id FROM server_profiles WHERE id = ?`, profile.ID).Scan(&previousCredential); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		previousCredentials[profile.ID] = previousCredential
		_, err = tx.ExecContext(ctx, `INSERT INTO server_profiles (`+profileColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name, host = excluded.host, port = excluded.port,
			username = excluded.username, auth_method = excluded.auth_method,
			private_key_path = excluded.private_key_path, credential_id = excluded.credential_id,
			initial_remote_directory = excluded.initial_remote_directory,
			connection_limit = excluded.connection_limit`,
			profile.ID, profile.Name, profile.Host, profile.Port, profile.Username, profile.AuthMethod,
			profile.PrivateKeyPath, profile.CredentialID, profile.InitialRemoteDirectory, profile.ConnectionLimit)
		if err != nil {
			return fmt.Errorf("save server profile: %w", err)
		}
	}
	for _, profile := range profiles {
		if _, err := tx.ExecContext(ctx, `DELETE FROM jump_hosts WHERE profile_id = ?`, profile.ID); err != nil {
			return err
		}
		for position, jumpID := range profile.JumpHostIDs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO jump_hosts (profile_id, jump_host_id, position) VALUES (?, ?, ?)`,
				profile.ID, jumpID, position); err != nil {
				return fmt.Errorf("save jump host %q: %w", jumpID, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM credential_cleanup WHERE credential_id = ?`, profile.CredentialID); err != nil {
			return err
		}
		if previousCredential := previousCredentials[profile.ID]; previousCredential != profile.CredentialID {
			if err := scheduleCredentialCleanup(ctx, tx, previousCredential); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *Store) Profile(ctx context.Context, id string) (ServerProfile, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ServerProfile{}, err
	}
	defer tx.Rollback()
	profile, err := scanProfile(tx.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM server_profiles WHERE id = ?`, id))
	if err != nil {
		return ServerProfile{}, err
	}
	if err := loadJumpHosts(ctx, tx, &profile); err != nil {
		return ServerProfile{}, err
	}
	return profile, tx.Commit()
}

func (s *Store) Profiles(ctx context.Context) ([]ServerProfile, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT `+profileColumns+` FROM server_profiles ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	profiles := make([]ServerProfile, 0)
	for rows.Next() {
		profile, err := scanProfile(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		profiles = append(profiles, profile)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range profiles {
		if err := loadJumpHosts(ctx, tx, &profiles[i]); err != nil {
			return nil, err
		}
	}
	return profiles, tx.Commit()
}

type ProfileInUseError struct {
	Profiles  []string
	Transfers []string
}

func (e *ProfileInUseError) Error() string {
	parts := make([]string, 0, 2)
	if len(e.Profiles) > 0 {
		parts = append(parts, "jump host of "+strings.Join(e.Profiles, ", "))
	}
	if len(e.Transfers) > 0 {
		parts = append(parts, "unfinished transfers "+strings.Join(e.Transfers, ", "))
	}
	return "Server is in use: " + strings.Join(parts, "; ")
}

func (s *Store) DeleteProfile(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var credentialID string
	if err := tx.QueryRowContext(ctx, `SELECT credential_id FROM server_profiles WHERE id = ?`, id).Scan(&credentialID); err != nil {
		return err
	}
	profiles, err := queryStrings(ctx, tx, `SELECT p.name FROM jump_hosts j JOIN server_profiles p
		ON p.id = j.profile_id WHERE j.jump_host_id = ? ORDER BY p.name`, id)
	if err != nil {
		return err
	}
	transfers, err := queryStrings(ctx, tx, `SELECT task_id FROM transfer_profile_references WHERE profile_id = ? ORDER BY task_id`, id)
	if err != nil {
		return err
	}
	if len(profiles) > 0 || len(transfers) > 0 {
		return &ProfileInUseError{Profiles: profiles, Transfers: transfers}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM server_profiles WHERE id = ?`, id); err != nil {
		return err
	}
	if err := scheduleCredentialCleanup(ctx, tx, credentialID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetTransferProfileReferences(ctx context.Context, taskID string, profileIDs []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setTransferProfileReferences(ctx, tx, taskID, profileIDs); err != nil {
		return err
	}
	return tx.Commit()
}

func setTransferProfileReferences(ctx context.Context, tx *sql.Tx, taskID string, profileIDs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM transfer_profile_references WHERE task_id = ?`, taskID); err != nil {
		return err
	}
	for _, profileID := range profileIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO transfer_profile_references (task_id, profile_id) VALUES (?, ?)`, taskID, profileID); err != nil {
			return err
		}
	}
	return nil
}

type rowScanner interface {
	Scan(...any) error
}

func scanProfile(row rowScanner) (ServerProfile, error) {
	var profile ServerProfile
	err := row.Scan(&profile.ID, &profile.Name, &profile.Host, &profile.Port, &profile.Username,
		&profile.AuthMethod, &profile.PrivateKeyPath, &profile.CredentialID,
		&profile.InitialRemoteDirectory, &profile.ConnectionLimit)
	return profile, err
}

func loadJumpHosts(ctx context.Context, tx *sql.Tx, profile *ServerProfile) error {
	var err error
	profile.JumpHostIDs, err = queryStrings(ctx, tx, `SELECT jump_host_id FROM jump_hosts WHERE profile_id = ? ORDER BY position`, profile.ID)
	return err
}

func queryStrings(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make([]string, 0)
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}
