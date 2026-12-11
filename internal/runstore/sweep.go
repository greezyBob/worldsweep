package runstore

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/results"
)

type Sweep struct {
	ID     string          `json:"id"`
	Plan   experiment.Plan `json:"plan"`
	RunIDs []string        `json:"run_ids"`
}

func (s *Store) ListSweeps(ctx context.Context, limit int) (results.SweepHistory, error) {
	// Children are created in the submission transaction. Their original
	// timestamp also dates sweeps created before history was exposed.
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.plan->'spec'->>'name', min(r.created_at),
		count(*) FILTER (WHERE r.status='queued'), count(*) FILTER (WHERE r.status='running'),
		count(*) FILTER (WHERE r.status='succeeded'), count(*) FILTER (WHERE r.status='failed'),count(*) FILTER (WHERE r.status='cancelled'),count(*) FILTER (WHERE r.status='pruned')
		FROM sweeps s JOIN runs r ON r.sweep_id=s.id GROUP BY s.id
		ORDER BY min(r.created_at) DESC,s.id LIMIT $1`, limit)
	if err != nil {
		return results.SweepHistory{}, err
	}
	defer rows.Close()
	history := results.SweepHistory{Sweeps: make([]results.SweepEntry, 0)}
	for rows.Next() {
		var entry results.SweepEntry
		if err := rows.Scan(&entry.ID, &entry.Name, &entry.SubmittedAt, &entry.Queued, &entry.Running, &entry.Succeeded, &entry.Failed, &entry.Cancelled, &entry.Pruned); err != nil {
			return results.SweepHistory{}, err
		}
		history.Sweeps = append(history.Sweeps, entry)
	}
	return history, rows.Err()
}

func (s *Store) PutSweep(ctx context.Context, id string, plan experiment.Plan, children []experiment.Plan) (Sweep, bool, error) {
	data, err := json.Marshal(plan)
	if err != nil {
		return Sweep{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Sweep{}, false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO sweeps(id,plan) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, string(data))
	if err != nil {
		return Sweep{}, false, err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return Sweep{}, false, err
	}
	if count == 0 {
		var same bool
		if err := tx.QueryRowContext(ctx, `SELECT plan=$2::jsonb FROM sweeps WHERE id=$1`, id, string(data)).Scan(&same); err != nil {
			return Sweep{}, false, err
		}
		if !same {
			return Sweep{}, false, ErrConflict
		}
	} else {
		if err = insertChildren(ctx, tx, id, children); err != nil {
			return Sweep{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Sweep{}, false, err
	}
	sweep, err := s.GetSweep(ctx, id)
	return sweep, count == 1, err
}

func (s *Store) GetSweep(ctx context.Context, id string) (Sweep, error) {
	sweep := Sweep{ID: id}
	var plan, ids []byte
	err := s.db.QueryRowContext(ctx, `SELECT s.plan,json_agg(r.id ORDER BY r.sweep_ordinal)
		FROM sweeps s JOIN runs r ON r.sweep_id=s.id WHERE s.id=$1 GROUP BY s.id`, id).Scan(&plan, &ids)
	if err != nil {
		return Sweep{}, err
	}
	if err := json.Unmarshal(plan, &sweep.Plan); err != nil {
		return Sweep{}, err
	}
	err = json.Unmarshal(ids, &sweep.RunIDs)
	return sweep, err
}

func insertChildren(ctx context.Context, tx *sql.Tx, id string, children []experiment.Plan) error {
	for i, child := range children {
		payload, err := json.Marshal(child)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO runs(id,plan,sweep_id,sweep_ordinal) VALUES($1,$2,$3,$4)`, uuid.NewString(), string(payload), id, i+1)
		if err != nil {
			return err
		}
	}
	return nil
}

// Report reads a single ordered snapshot, leaving large artifacts on the run route.
func (s *Store) Report(ctx context.Context, id string) (results.Summary, error) {
	return report(ctx, s.db, id)
}
func report(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (results.Summary, error) {
	out := results.Summary{ID: id}
	var plan experiment.Plan
	var data, rows []byte
	err := db.QueryRowContext(ctx, `SELECT s.plan,coalesce(s.validation_id::text,''),json_agg(json_build_object(
 'id',r.id,'created_at',r.created_at,'status',r.status,'started_at',started_at,'finished_at',finished_at,'image',image,
 'error',failure,'cancel_requested',cancel_requested,
 'metrics',CASE WHEN result IS NOT NULL THEN json_build_object('training_seconds',result->'training_seconds','validation_accuracy',result->'validation_accuracy',
 'training_images_per_second',result->'training_images_per_second','peak_allocated_gpu_bytes',result->'peak_allocated_gpu_bytes') END,
 'cluster',CASE WHEN cluster_target IS NOT NULL THEN cluster_target::jsonb || jsonb_build_object('job','worldsweep-'||r.id,'phase',cluster_phase) END
 ) ORDER BY sweep_ordinal) FROM sweeps s JOIN runs r ON s.id=r.sweep_id WHERE s.id=$1 GROUP BY s.id`, id).Scan(&data, &out.ValidationID, &rows)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(data, &plan); err != nil {
		return out, err
	}
	if err = json.Unmarshal(rows, &out.Runs); err != nil {
		return out, err
	}
	if len(out.Runs) != len(plan.Runs) {
		return out, ErrConflict
	}
	for i, r := range plan.Runs {
		out.Runs[i].Parameters = r.Parameters
		out.Runs[i].Seed = r.Seed
	}
	out.Spec = plan.Spec
	out.Report = results.Analyze(plan, out.Runs)
	if out.ValidationID != "" {
		out.Report.Next = "A linked validation sweep tests the result on independent seeds."
	}
	return out, nil
}
