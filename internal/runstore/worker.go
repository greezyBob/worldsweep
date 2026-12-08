package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

var (
	ErrQueueEmpty = errors.New("no queued or interrupted runs")
	ErrSlotBusy   = errors.New("local GPU slot already held")
)

// Single local GPU slot. Keep the session lock across execution, but commit
// the claim before touching Docker. Closing the session releases the slot.
func (s *Store) WithSlot(ctx context.Context, image string, execute func(Record) (json.RawMessage, string, error)) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var locked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(7107632)`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrSlotBusy
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(7107632)`)
	var id string
	err = conn.QueryRowContext(ctx, `UPDATE runs SET status='running', image=coalesce(image,$1)
		WHERE id=(SELECT id FROM runs WHERE status IN ('running','queued')
		ORDER BY (status='running') DESC, created_at, sweep_ordinal, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id`, image).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrQueueEmpty
	}
	if err != nil {
		return err
	}
	record, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	result, failure, err := execute(record)
	if err != nil {
		return err // Keep running for reconciliation on next invocation.
	}
	status := "succeeded"
	var payload any
	if failure != "" {
		status = "failed"
	} else {
		payload = string(result)
	}
	_, err = conn.ExecContext(ctx, `UPDATE runs SET status=$2, result=$3, failure=$4 WHERE id=$1`, id, status, payload, failure)
	return err
}
