package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type TransferDirection string
type TransferStatus string
type ConflictDecision string

const (
	Upload   TransferDirection = "upload"
	Download TransferDirection = "download"

	Queued          TransferStatus = "queued"
	Scanning        TransferStatus = "scanning"
	Running         TransferStatus = "running"
	Finalizing      TransferStatus = "finalizing"
	WaitingNetwork  TransferStatus = "waiting-network"
	Reconnecting    TransferStatus = "reconnecting"
	WaitingConflict TransferStatus = "waiting-conflict"
	WaitingAuth     TransferStatus = "waiting-auth"
	WaitingRecovery TransferStatus = "waiting-recovery"
	Failed          TransferStatus = "failed"
	Completed       TransferStatus = "completed"
	Canceled        TransferStatus = "canceled"
	Skipped         TransferStatus = "skipped"

	Overwrite ConflictDecision = "overwrite"
	KeepBoth  ConflictDecision = "keep-both"
	Skip      ConflictDecision = "skip"
	Cancel    ConflictDecision = "cancel"
	Resume    ConflictDecision = "resume"
	Merge     ConflictDecision = "merge"
	Restart   ConflictDecision = "restart"
)

type TransferIdentity struct {
	Kind       string    `json:"kind"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modifiedAt"`
	FileID     string    `json:"fileId"`
	Mode       uint32    `json:"mode"`
}

type TransferHop struct {
	Profile     ServerProfile `json:"profile"`
	Fingerprint string        `json:"fingerprint"`
}

// TransferTask stores immutable endpoints and the latest recoverable state.
// Route profiles contain opaque credential references only.
type TransferTask struct {
	ID                   string            `json:"id"`
	ParentID             string            `json:"parentId"`
	BatchID              string            `json:"batchId"`
	Direction            TransferDirection `json:"direction"`
	Name                 string            `json:"name"`
	Kind                 string            `json:"kind"`
	Source               string            `json:"source"`
	Target               string            `json:"target"`
	OriginalTarget       string            `json:"originalTarget"`
	Route                []TransferHop     `json:"route"`
	SourceIdentity       *TransferIdentity `json:"sourceIdentity"`
	TargetIdentity       *TransferIdentity `json:"targetIdentity"`
	TargetDigest         string            `json:"targetDigest"`
	PartIdentity         *TransferIdentity `json:"partIdentity"`
	PartPath             string            `json:"partPath"`
	PreviousParts        []string          `json:"previousParts"`
	Decision             ConflictDecision  `json:"decision"`
	CanResume            bool              `json:"canResume"`
	OverwriteUnsupported bool              `json:"overwriteUnsupported"`
	TargetChanged        bool              `json:"targetChanged"`
	Status               TransferStatus    `json:"status"`
	Bytes                int64             `json:"bytes"`
	Total                int64             `json:"total"`
	ScanComplete         bool              `json:"scanComplete"`
	DirectoryPrepared    bool              `json:"directoryPrepared"`
	Digest               string            `json:"digest"`
	CommitPending        bool              `json:"commitPending"`
	RetryCount           int               `json:"retryCount"`
	NextAttempt          time.Time         `json:"nextAttempt"`
	Error                string            `json:"error"`
	CreatedAt            time.Time         `json:"createdAt"`
	UpdatedAt            time.Time         `json:"updatedAt"`
	Revision             int64             `json:"revision"`
}

func (t TransferTask) Terminal() bool {
	return t.Status == Completed || t.Status == Canceled || t.Status == Skipped
}

var ErrStaleTransfer = errors.New("transfer task was changed by another operation")

func transferReferences(ctx context.Context, tx *sql.Tx, task TransferTask) error {
	var ids []string
	if !task.Terminal() {
		seen := make(map[string]bool)
		for _, hop := range task.Route {
			if !seen[hop.Profile.ID] {
				ids = append(ids, hop.Profile.ID)
				seen[hop.Profile.ID] = true
			}
		}
	}
	return setTransferProfileReferences(ctx, tx, task.ID, ids)
}

func insertTransfer(ctx context.Context, tx *sql.Tx, task TransferTask) error {
	if task.ID == "" || len(task.Route) == 0 || task.Status == "" || task.Revision != 1 {
		return errors.New("invalid transfer record")
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO transfer_tasks
		(id,parent_id,state,revision,created_at,payload,kind,scan_complete,bytes,total,updated_at)
		VALUES (?,NULLIF(?, ''),?,?,?,?,?,?,?,?,?)`, task.ID, task.ParentID, task.Status, task.Revision, task.CreatedAt.UnixNano(), payload,
		task.Kind, task.ScanComplete, task.Bytes, task.Total, task.UpdatedAt.UnixMilli())
	if err != nil {
		return err
	}
	return transferReferences(ctx, tx, task)
}

func (s *Store) CreateTransfers(ctx context.Context, tasks []TransferTask) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, task := range tasks {
		if err := insertTransfer(ctx, tx, task); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpdateTransfer uses an optimistic revision to prevent stale writes from
// overwriting a cancellation or newer persisted checkpoint.
func (s *Store) UpdateTransfer(ctx context.Context, task *TransferTask) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	next := *task
	if err := updateTransfer(ctx, tx, &next); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	*task = next
	return nil
}

// UpdateTransfers commits a set of decisions together, or rolls them all back
// if any task has changed since it was read.
func (s *Store) UpdateTransfers(ctx context.Context, tasks []TransferTask) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, task := range tasks {
		if err := updateTransfer(ctx, tx, &task); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) WaitingConflicts(ctx context.Context) ([]TransferTask, error) {
	return s.queryTransfers(ctx, `SELECT payload FROM transfer_tasks WHERE state=?`, WaitingConflict)
}

func updateTransfer(ctx context.Context, tx *sql.Tx, task *TransferTask) error {
	next := *task
	next.Revision++
	next.UpdatedAt = time.Now().UTC()
	payload, err := json.Marshal(next)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE transfer_tasks SET state=?,revision=?,payload=?,kind=?,scan_complete=?,bytes=?,total=?,updated_at=?
		WHERE id=? AND revision=?`, next.Status, next.Revision, payload, next.Kind, next.ScanComplete, next.Bytes, next.Total, next.UpdatedAt.UnixMilli(), next.ID, task.Revision)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrStaleTransfer
	}
	if err := transferReferences(ctx, tx, next); err != nil {
		return err
	}
	*task = next
	return nil
}

// CompleteScan atomically persists a directory's discovery result and its
// newly discovered child records before any child can be dispatched.
func (s *Store) CompleteScan(ctx context.Context, parent *TransferTask, children, updates []TransferTask) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, child := range children {
		if child.ParentID != parent.ID {
			return errors.New("directory scan child has incorrect parent")
		}
		if err := insertTransfer(ctx, tx, child); err != nil {
			return err
		}
	}
	for _, child := range updates {
		if child.ParentID != parent.ID {
			return errors.New("directory scan update has incorrect parent")
		}
		if err := updateTransfer(ctx, tx, &child); err != nil {
			return err
		}
	}
	next := *parent
	next.ScanComplete = true
	if err := updateTransfer(ctx, tx, &next); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	*parent = next
	return nil
}

func readTransfer(scanner rowScanner) (TransferTask, error) {
	var data []byte
	if err := scanner.Scan(&data); err != nil {
		return TransferTask{}, err
	}
	return decodeTransfer(data)
}

func decodeTransfer(data []byte) (TransferTask, error) {
	var task TransferTask
	if err := json.Unmarshal(data, &task); err != nil {
		return task, fmt.Errorf("decode transfer record: %w", err)
	}
	return task, nil
}

func (s *Store) Transfer(ctx context.Context, id string) (TransferTask, error) {
	return readTransfer(s.db.QueryRowContext(ctx, `SELECT payload FROM transfer_tasks WHERE id=?`, id))
}

func (s *Store) Transfers(ctx context.Context) ([]TransferTask, error) {
	return s.queryTransfers(ctx, `SELECT payload FROM transfer_tasks ORDER BY created_at,id`)
}

// DispatchableTransfers reads a bounded page from the pending-task index.
// The cursor is stable even when earlier tasks change state during dispatch.
func (s *Store) DispatchableTransfers(ctx context.Context, after *TransferTask, limit int, includeWaiting bool) ([]TransferTask, error) {
	query := `SELECT payload FROM transfer_tasks INDEXED BY transfer_tasks_dispatch WHERE state IN ('queued', 'reconnecting', 'waiting-network')`
	if !includeWaiting {
		query += ` AND state <> 'waiting-network'`
	}
	return s.dispatchPage(ctx, query, after, limit)
}

// Only discovered subdirectories have a known kind before dispatch. Use the
// partial index to find them without walking all the queued file records.
func (s *Store) DispatchableSubdirectories(ctx context.Context, after *TransferTask, limit int) ([]TransferTask, error) {
	return s.dispatchPage(ctx, `SELECT payload FROM transfer_tasks INDEXED BY transfer_tasks_pending_subdirectories
		WHERE parent_id IS NOT NULL AND kind='directory' AND state IN ('queued', 'reconnecting', 'waiting-network')`, after, limit)
}

func (s *Store) dispatchPage(ctx context.Context, query string, after *TransferTask, limit int) ([]TransferTask, error) {
	var args []any
	if after != nil {
		query += ` AND (created_at,id) > (?,?)`
		args = append(args, after.CreatedAt.UnixNano(), after.ID)
	}
	query += ` ORDER BY created_at,id LIMIT ?`
	return s.queryTransfers(ctx, query, append(args, limit)...)
}

func (s *Store) AggregatableDirectories(ctx context.Context) ([]TransferTask, error) {
	return s.queryTransfers(ctx, `SELECT payload FROM transfer_tasks
		WHERE kind='directory' AND scan_complete=1 AND state NOT IN ('queued', 'running', 'completed', 'canceled', 'skipped')
		ORDER BY created_at DESC,id DESC`)
}

type TransferChildSummary struct {
	Bytes, Total int64
	Pending      int64
	Failed       int64
	Skipped      int64
}

func (s *Store) TransferChildSummary(ctx context.Context, id string) (TransferChildSummary, error) {
	var summary TransferChildSummary
	// Upload errors are terminal skips. A completed subdirectory can carry
	// the same warning up to its parent, even after its files expire from view.
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(bytes),0),
		CASE WHEN COUNT(*) FILTER (WHERE total < 0) > 0 THEN -1 ELSE COALESCE(SUM(total),0) END,
		COUNT(*) FILTER (WHERE state NOT IN ('completed', 'failed', 'canceled', 'skipped')),
		COUNT(*) FILTER (WHERE state IN ('failed', 'canceled') OR
			(state='skipped' AND kind IN ('file','directory') AND COALESCE(json_extract(payload,'$.error'),'')='')),
		COUNT(*) FILTER (WHERE (state='skipped' OR (state='completed' AND kind='directory'))
			AND json_extract(payload,'$.error')<>'')
		FROM transfer_tasks WHERE parent_id=?`, id).Scan(&summary.Bytes, &summary.Total, &summary.Pending, &summary.Failed, &summary.Skipped)
	return summary, err
}

// DeleteUnfinishedTransfers discards unfinished top-level jobs and their
// entire subtrees before the new session starts. Only database records are removed.
func (s *Store) DeleteUnfinishedTransfers(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// The self-referencing parent key uses ON DELETE RESTRICT. Check it at
	// commit so one DELETE can remove a whole tree in any row order.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return err
	}
	const unfinished = `WITH RECURSIVE unfinished(id) AS (
		SELECT id FROM transfer_tasks
		WHERE parent_id IS NULL AND state NOT IN ('completed', 'canceled', 'skipped')
		UNION ALL
		SELECT child.id FROM transfer_tasks child JOIN unfinished ON child.parent_id = unfinished.id
	) `
	if _, err := tx.ExecContext(ctx, unfinished+`DELETE FROM transfer_profile_references WHERE task_id IN (SELECT id FROM unfinished)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, unfinished+`DELETE FROM transfer_tasks WHERE id IN (SELECT id FROM unfinished)`); err != nil {
		return err
	}
	return tx.Commit()
}

type TransferTotals struct {
	Bytes, Total int64
}

// VisibleTransferTrees omits canceled subtrees, unsupported entries and expired completions.
// Known totals for hidden children still contribute to their parent's progress.
func (s *Store) VisibleTransferTrees(ctx context.Context, completedAfter time.Time) ([]TransferTask, map[string]TransferTotals, error) {
	cutoff := completedAfter.UnixMilli()
	// Keep the path to each skipped upload visible after successful tasks
	// expire. Do not also include a visible directory in the hidden totals.
	rows, err := s.db.QueryContext(ctx, `WITH RECURSIVE visible(id,kind) AS (
		SELECT id,kind FROM transfer_tasks WHERE parent_id IS NULL AND state <> 'canceled'
			AND (state <> 'skipped' OR kind IN ('file','directory') OR json_extract(payload,'$.error')<>'')
			AND (state <> 'completed' OR updated_at >= ? OR (kind='directory' AND json_extract(payload,'$.error')<>''))
		UNION ALL
		SELECT task.id,task.kind FROM transfer_tasks AS task JOIN visible ON task.parent_id=visible.id
		WHERE visible.kind='directory' AND task.state <> 'canceled'
			AND (task.state <> 'skipped' OR task.kind IN ('file','directory') OR json_extract(task.payload,'$.error')<>'')
			AND (task.state <> 'completed' OR task.updated_at >= ? OR task.total < 0
				OR (task.kind='directory' AND json_extract(task.payload,'$.error')<>''))
	), hidden AS (
		SELECT task.parent_id, SUM(task.bytes) AS bytes, SUM(task.total) AS total
		FROM visible CROSS JOIN transfer_tasks AS task INDEXED BY transfer_tasks_child_summary ON task.parent_id=visible.id
		WHERE visible.kind='directory' AND task.total >= 0
			AND (task.state='canceled' OR (task.state='completed' AND task.updated_at < ?
				AND (task.kind<>'directory' OR COALESCE(json_extract(task.payload,'$.error'),'')='')))
		GROUP BY task.parent_id
	) SELECT task.payload, COALESCE(hidden.bytes,0), COALESCE(hidden.total,0)
	FROM transfer_tasks AS task JOIN visible ON task.id=visible.id
	LEFT JOIN hidden ON task.id=hidden.parent_id ORDER BY task.created_at,task.id`, cutoff, cutoff, cutoff)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	tasks := make([]TransferTask, 0)
	completed := make(map[string]TransferTotals)
	for rows.Next() {
		var data []byte
		var totals TransferTotals
		if err := rows.Scan(&data, &totals.Bytes, &totals.Total); err != nil {
			return nil, nil, err
		}
		task, err := decodeTransfer(data)
		if err != nil {
			return nil, nil, err
		}
		tasks = append(tasks, task)
		if totals.Bytes != 0 || totals.Total != 0 {
			completed[task.ID] = totals
		}
	}
	return tasks, completed, rows.Err()
}

func (s *Store) TransferChildren(ctx context.Context, parent string) ([]TransferTask, error) {
	return s.queryTransfers(ctx, `SELECT payload FROM transfer_tasks WHERE parent_id=? ORDER BY created_at,id`, parent)
}

func (s *Store) queryTransfers(ctx context.Context, query string, args ...any) ([]TransferTask, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]TransferTask, 0)
	for rows.Next() {
		task, err := readTransfer(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}
