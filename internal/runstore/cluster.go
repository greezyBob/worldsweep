package runstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	key, err := json.Marshal(target)
	if err != nil {
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var locked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(7107633)`).Scan(&locked); err != nil || !locked {
		return err
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(7107633)`)
	rows, err := conn.QueryContext(ctx, `SELECT id FROM runs
		WHERE (status='running' AND cluster_target=$1)
		OR id IN (SELECT id FROM runs WHERE status='queued'
			ORDER BY created_at, sweep_ordinal, id LIMIT 32)
		ORDER BY (status='running') DESC, created_at, sweep_ordinal, id`, string(key))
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

	var failures []error
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, err := conn.ExecContext(ctx, `UPDATE runs SET status='running', image=$2, cluster_target=$3, cluster_phase='dispatching'
			WHERE id=$1 AND status='queued'`, id, image, string(key))
		if err != nil {
			return err
		}
		record, err := get(ctx, conn, id)
		if err != nil {
			return err
		}
		if record.Status != "running" || record.Cluster == nil || record.Cluster.ClusterTarget != target {
			continue // The local worker claimed this run.
		}
		observation, err := observe(record)
		if err != nil {
			failures = append(failures, fmt.Errorf("run %s: %w", id, err))
			continue
		}
		if observation.Result != nil || observation.Failure != "" {
			err = finish(ctx, conn, id, observation.Result, observation.Failure, observation.UID)
		} else if observation.UID != record.Cluster.UID || observation.Phase != record.Cluster.Phase {
			_, err = conn.ExecContext(ctx, `UPDATE runs SET cluster_job_uid=$2, cluster_phase=$3 WHERE id=$1`, id, observation.UID, observation.Phase)
		}
		if err != nil {
			return err
		}
	}
	return errors.Join(failures...)
}
