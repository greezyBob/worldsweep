package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/greezyBob/worldsweep/internal/experiment"
)

var (
	ErrQueueEmpty = errors.New("no queued or interrupted runs")
	ErrSlotBusy   = errors.New("local slot already held")
)

// One slot per local backend. Keep the session lock across execution, but commit
// the claim before executing work. Closing the session releases the slot.
func (s *Store) WithSlot(ctx context.Context, image string, execute func(Record) (json.RawMessage, string, error)) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	cpu := image == experiment.CPU
	lock := 7107632
	if cpu {
		lock = 7107634
	}
	var locked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, lock).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrSlotBusy
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lock)
	var id string
	err = conn.QueryRowContext(ctx, `UPDATE runs SET status='running', started_at=coalesce(started_at,now()), image=coalesce(image,$1)
		WHERE id=(SELECT id FROM runs WHERE status IN ('running','queued') AND cluster_target IS NULL
 AND coalesce(plan->'spec'->>'workload'='classifier-cpu-v1',false)=$2
 AND (plan->>'image'=$1 OR (NOT $3 AND NOT plan ? 'image'))
		ORDER BY (status='running') DESC, created_at, CASE WHEN plan->'spec'->>'strategy'='adaptive' THEN
 (sweep_ordinal-1)% (SELECT jsonb_array_length(s.plan->'spec'->'seeds') FROM sweeps s WHERE s.id=runs.sweep_id) END, sweep_ordinal, id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id`, image, cpu, experiment.CustomImage(image)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrQueueEmpty
	}
	if err != nil {
		return err
	}
	record, err := get(ctx, conn, id)
	if err != nil {
		return err
	}
	result, failure, err := execute(record)
	if err != nil {
		return err // Keep running for reconciliation on next invocation.
	}
	return finish(ctx, conn, id, result, failure, "")
}

func finish(ctx context.Context, conn *sql.Conn, id string, result json.RawMessage, failure, uid string) error {
	status := "succeeded"
	var payload any
	if failure != "" {
		status = "failed"
	} else {
		payload = string(result)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sweep sql.NullString
	// Serialize sibling completions so the last transaction sees all terminal runs.
	err = tx.QueryRowContext(ctx, `SELECT id FROM sweeps WHERE id=(SELECT sweep_id FROM runs WHERE id=$1) FOR UPDATE`, id).Scan(&sweep)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE runs SET finished_at=now(),status=CASE WHEN cancel_requested THEN 'cancelled' ELSE $2 END,
 result=CASE WHEN NOT cancel_requested THEN $3::jsonb END, failure=$4,
		cluster_job_uid=coalesce(nullif($5,''),cluster_job_uid), cluster_phase=NULL WHERE id=$1`, id, status, payload, failure, uid)
	if err != nil {
		return err
	}
	if sweep.Valid {
		if err = prune(ctx, tx, sweep.String); err != nil {
			return err
		}
		err = completeSweep(ctx, tx, sweep.String)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO completion_events(kind,resource_id,succeeded,failed)
			VALUES ('run.completed',$1,($2::text='succeeded')::int,($2::text='failed')::int)
			ON CONFLICT (kind,resource_id) DO NOTHING`, id, status)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
