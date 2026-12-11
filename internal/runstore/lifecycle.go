package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
)

func completeSweep(ctx context.Context, tx *sql.Tx, id string) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO completion_events(kind,resource_id,succeeded,failed,cancelled,pruned)
 SELECT 'sweep.completed',$1,count(*) FILTER(WHERE status='succeeded'),count(*) FILTER(WHERE status='failed'),
 count(*) FILTER(WHERE status='cancelled'),count(*) FILTER(WHERE status='pruned')
 FROM runs WHERE sweep_id=$1 HAVING bool_and(status IN ('succeeded','failed','cancelled','pruned'))
 ON CONFLICT(kind,resource_id) DO NOTHING`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	var validate bool
	err = tx.QueryRowContext(ctx, `SELECT plan->'spec' ? 'validation_seeds' AND NOT EXISTS(SELECT 1 FROM runs WHERE sweep_id=$1 AND status IN ('failed','cancelled')) FROM sweeps WHERE id=$1`, id).Scan(&validate)
	if err != nil || !validate {
		return err
	}
	// The last completion and its pre-approved validation round commit together.
	summary, err := report(ctx, tx, id)
	if err != nil || summary.Report.Best < 0 {
		return err
	}
	spec, err := summary.FollowUp("validate")
	if err != nil {
		return err
	}
	plan, err := experiment.Review(spec)
	if err != nil {
		return err
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	child := uuid.NewString()
	if _, err = tx.ExecContext(ctx, "INSERT INTO sweeps(id,plan) VALUES($1,$2)", child, string(data)); err != nil {
		return err
	}
	if err = insertChildren(ctx, tx, child, plan.SingleRunPlans()); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE sweeps SET validation_id=$1 WHERE id=$2", child, id)
	return err
}

func (s *Store) Cancel(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "SELECT id FROM sweeps WHERE id=$1 FOR UPDATE", id).Scan(&id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE runs SET cancel_requested=true,
 finished_at=CASE WHEN status='queued' THEN now() END,
 status=CASE WHEN status='queued' THEN 'cancelled' ELSE status END
 WHERE sweep_id=$1 AND status IN ('queued','running')`, id)
	if err != nil {
		return err
	}
	if err = completeSweep(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

var ErrCancelled = errors.New("cancelled")

func (s *Store) Progress(ctx context.Context, id string, curve any) error {
	data, err := json.Marshal(curve)
	if err != nil {
		return err
	}
	var stop bool
	err = s.db.QueryRowContext(ctx, `UPDATE runs SET curve=$2 WHERE id=$1 AND status='running' RETURNING cancel_requested`, id, string(data)).Scan(&stop)
	if err != nil {
		return err
	}
	if stop {
		return ErrCancelled
	}
	return nil
}

// The CPU slot executes one seed round at a time. Keep the baseline for paired
// comparisons and prune only after two complete, matched pilot rounds.
func prune(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `WITH pilot AS (
 SELECT r.plan->'runs'->0->'parameters' AS params,
 avg((result->>'validation_accuracy')::float) AS score, count(*) AS n
 FROM runs r JOIN sweeps s ON s.id=r.sweep_id
 WHERE s.id=$1 AND s.plan->'spec'->>'strategy'='adaptive'
 AND r.status='succeeded' AND (r.sweep_ordinal-1)%jsonb_array_length(s.plan->'spec'->'seeds')<2
 GROUP BY 1)
 UPDATE runs r SET status='pruned',finished_at=now(),failure='Pilot accuracy more than 5 points below leader'
 FROM sweeps s,pilot p WHERE r.sweep_id=s.id AND s.id=$1 AND r.status='queued'
 AND p.params=r.plan->'runs'->0->'parameters' AND p.params<>s.plan->'runs'->0->'parameters'
 AND p.score+0.05<(SELECT max(score) FROM pilot)
 AND (SELECT count(*) FROM pilot WHERE n=2)*jsonb_array_length(s.plan->'spec'->'seeds')=(s.plan->>'run_count')::int`, id)
	return err
}

// SaveOutput is best effort. Losing a progress sample must not lose a result.
func (s *Store) SaveOutput(ctx context.Context, id string, points any, logs string) {
	curve, err := json.Marshal(points)
	if err != nil {
		return
	}
	if _, err = s.db.ExecContext(ctx, `UPDATE runs SET curve=coalesce(nullif($2::jsonb,'null'::jsonb),curve),logs=coalesce(nullif($3,''),logs)
 WHERE id=$1 AND status='running'`, id, string(curve), logs); err != nil && ctx.Err() == nil {
		slog.Warn("save progress", "run_id", id, "error", err)
	}
}
