package storage

import (
	"context"
	"database/sql"
	"fmt"
)

// Each entry is applied atomically and increases PRAGMA user_version by one.
var migrations = [][]string{
	{
		`CREATE TABLE server_profiles (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL CHECK(length(trim(name)) > 0),
			host TEXT NOT NULL CHECK(length(trim(host)) > 0),
			port INTEGER NOT NULL CHECK(port BETWEEN 1 AND 65535),
			username TEXT NOT NULL CHECK(length(trim(username)) > 0),
			auth_method TEXT NOT NULL CHECK(auth_method IN ('password', 'private-key', 'agent')),
			private_key_path TEXT NOT NULL DEFAULT '',
			credential_id TEXT NOT NULL DEFAULT '',
			initial_remote_directory TEXT NOT NULL DEFAULT '',
			connection_limit INTEGER NOT NULL DEFAULT 0 CHECK(connection_limit >= 0)
		)`,
		`CREATE TABLE jump_hosts (
			profile_id TEXT NOT NULL REFERENCES server_profiles(id) ON DELETE CASCADE,
			jump_host_id TEXT NOT NULL REFERENCES server_profiles(id) ON DELETE RESTRICT,
			position INTEGER NOT NULL CHECK(position >= 0),
			PRIMARY KEY (profile_id, position),
			UNIQUE (profile_id, jump_host_id),
			CHECK (profile_id <> jump_host_id)
		)`,
		`CREATE TABLE trusted_host_keys (
			host TEXT NOT NULL,
			port INTEGER NOT NULL CHECK(port BETWEEN 1 AND 65535),
			algorithm TEXT NOT NULL,
			public_key BLOB NOT NULL,
			fingerprint TEXT NOT NULL,
			PRIMARY KEY (host, port)
		)`,
		`CREATE TABLE app_settings (
			name TEXT PRIMARY KEY NOT NULL,
			value TEXT NOT NULL
		)`,
	},
	{
		`CREATE TABLE credential_cleanup (
			credential_id TEXT PRIMARY KEY NOT NULL
		)`,
		`CREATE TABLE transfer_profile_references (
			task_id TEXT NOT NULL,
			profile_id TEXT NOT NULL REFERENCES server_profiles(id) ON DELETE RESTRICT,
			PRIMARY KEY (task_id, profile_id)
		)`,
	},
	{
		`CREATE TABLE transfer_tasks (
			id TEXT PRIMARY KEY NOT NULL,
			parent_id TEXT REFERENCES transfer_tasks(id) ON DELETE RESTRICT,
			state TEXT NOT NULL,
			revision INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			payload BLOB NOT NULL
		)`,
		`CREATE INDEX transfer_tasks_state ON transfer_tasks(state, created_at)`,
		`CREATE INDEX transfer_tasks_parent ON transfer_tasks(parent_id)`,
	},
	{
		`ALTER TABLE transfer_tasks ADD COLUMN kind TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE transfer_tasks ADD COLUMN scan_complete INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE transfer_tasks ADD COLUMN bytes INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE transfer_tasks ADD COLUMN total INTEGER NOT NULL DEFAULT -1`,
		`ALTER TABLE transfer_tasks ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0`,
		`UPDATE transfer_tasks SET
			kind=COALESCE(json_extract(CAST(payload AS TEXT), '$.kind'), ''),
			scan_complete=COALESCE(json_extract(CAST(payload AS TEXT), '$.scanComplete'), 0),
			bytes=COALESCE(json_extract(CAST(payload AS TEXT), '$.bytes'), 0),
			total=COALESCE(json_extract(CAST(payload AS TEXT), '$.total'), -1),
			updated_at=CAST(COALESCE(unixepoch(json_extract(CAST(payload AS TEXT), '$.updatedAt'), 'subsec'), 0)*1000 AS INTEGER)`,
		`CREATE INDEX transfer_tasks_dispatch ON transfer_tasks(created_at, id)
			WHERE state IN ('queued', 'reconnecting', 'waiting-network')`,
		`CREATE INDEX transfer_tasks_directory ON transfer_tasks(created_at DESC, id DESC)
			WHERE kind='directory' AND scan_complete=1 AND state NOT IN ('queued', 'running', 'completed', 'canceled', 'skipped')`,
		`CREATE INDEX transfer_tasks_child_summary ON transfer_tasks(parent_id,state,updated_at,bytes,total) WHERE parent_id IS NOT NULL`,
	},
	{
		`CREATE INDEX transfer_tasks_pending_subdirectories ON transfer_tasks(created_at,id)
			WHERE parent_id IS NOT NULL AND kind='directory' AND state IN ('queued', 'reconnecting', 'waiting-network')`,
	},
}

func migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read database schema version: %w", err)
	}
	if version < 0 || version > len(migrations) {
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	for ; version < len(migrations); version++ {
		for _, statement := range migrations[version] {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("migrate database to version %d: %w", version+1, err)
			}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+1)); err != nil {
			return fmt.Errorf("save database schema version: %w", err)
		}
	}
	return tx.Commit()
}
