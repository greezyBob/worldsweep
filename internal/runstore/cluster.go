package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/greezyBob/worldsweep/internal/experiment"
)

type ClusterObservation struct {
	UID     string
	Phase   string
	Result  json.RawMessage
	Failure string
}

// ReconcileCluster advances existing Jobs and dispatches a batch of new runs.
// It never holds a database lock while waiting for a Job to finish on the GPU.
func (s *Store) ReconcileCluster(ctx context.Context, target ClusterTarget, image string, observe func(Record) (ClusterObservation, error)) error {
	return s.reconcile(ctx, target, image, 1, observe)
}

// ReconcileConcurrent limits simultaneous API calls. Callers must supply a
// concurrency-safe observer. Per-run locks coordinate overlapping replicas.
func (s *Store) ReconcileConcurrent(ctx context.Context, target ClusterTarget, image string, observe func(Record) (ClusterObservation, error)) error {
	return s.reconcile(ctx, target, image, 3, observe)
}

func (s *Store) reconcile(ctx context.Context, target ClusterTarget, image string, parallel int, observe func(Record) (ClusterObservation, error)) error {
	key, err := json.Marshal(target)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runs
		WHERE (status='running' AND cluster_target=$1)
		OR id IN (SELECT id FROM runs WHERE status='queued' AND
 (NOT (plan->'spec' ? 'max_parallel_runs') OR sweep_id IS NULL OR
 (SELECT count(*) FROM runs active WHERE active.sweep_id=runs.sweep_id AND active.status='running') < (plan->'spec'->>'max_parallel_runs')::int)
 AND plan->'spec'->>'workload'<>'classifier-cpu-v1' AND (plan->>'image'=$2 OR (NOT $3 AND NOT plan ? 'image'))
			ORDER BY created_at, sweep_ordinal, id LIMIT 32)
		ORDER BY (status='running') DESC, created_at, sweep_ordinal, id`, string(key), image, experiment.CustomImage(image))
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	failures := make([]error, len(ids))
	var wg sync.WaitGroup
	indexes := make(chan int, len(ids))
	for i := range ids {
		indexes <- i
	}
	close(indexes)
	for range min(parallel, len(ids)) {
		wg.Go(func() {
			for i := range indexes {
				if ctx.Err() != nil {
					failures[i] = ctx.Err()
					return
				}
				conn, err := s.db.Conn(ctx)
				if err == nil {
					err = reconcileOne(ctx, conn, ids[i], target, string(key), image, observe)
					conn.Close()
				}
				if err != nil {
					failures[i] = fmt.Errorf("run %s: %w", ids[i], err)
				}
			}
		})
	}
	wg.Wait()
	return errors.Join(failures...)
}

// A session lock expires with its connection. Other workers can reconcile
// unrelated runs while this worker is waiting on the Kubernetes API.
func reconcileOne(ctx context.Context, conn *sql.Conn, id string, target ClusterTarget, key, image string, observe func(Record) (ClusterObservation, error)) error {
	var locked bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 13))", id).Scan(&locked); err != nil || !locked {
		return err
	}
	defer conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock(hashtextextended($1, 13))", id)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize count-and-claim with sibling starts, cancellation and completion.
	if _, err = tx.ExecContext(ctx, `SELECT id FROM sweeps WHERE id=(SELECT sweep_id FROM runs WHERE id=$1 AND status='queued') FOR UPDATE`, id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE runs SET status='running',started_at=now(),image=$2,cluster_target=$3,cluster_phase='dispatching'
 WHERE id=$1 AND status='queued' AND (sweep_id IS NULL OR NOT (plan->'spec' ? 'max_parallel_runs') OR
 (SELECT count(*) FROM runs active WHERE active.sweep_id=runs.sweep_id AND active.status='running') < (plan->'spec'->>'max_parallel_runs')::int)`, id, image, key)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	record, err := get(ctx, conn, id)
	if err != nil {
		return err
	}
	if record.Status != "running" || record.Cluster == nil || record.Cluster.ClusterTarget != target {
		return nil
	}
	observation, err := observe(record)
	if err != nil {
		return err
	}
	if observation.Result != nil || observation.Failure != "" {
		return finish(ctx, conn, id, observation.Result, observation.Failure, observation.UID)
	}
	if observation.UID != record.Cluster.UID || observation.Phase != record.Cluster.Phase {
		_, err = conn.ExecContext(ctx, `UPDATE runs SET cluster_job_uid=$2,cluster_phase=$3 WHERE id=$1`, id, observation.UID, observation.Phase)
	}
	return err
}
