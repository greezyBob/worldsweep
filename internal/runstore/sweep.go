package runstore

import (
	"context"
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
		count(*) FILTER (WHERE r.status='succeeded'), count(*) FILTER (WHERE r.status='failed')
		FROM sweeps s JOIN runs r ON r.sweep_id=s.id GROUP BY s.id
		ORDER BY min(r.created_at) DESC,s.id LIMIT $1`, limit)
	if err != nil {
		return results.SweepHistory{}, err
	}
	defer rows.Close()
	history := results.SweepHistory{Sweeps: make([]results.SweepEntry, 0)}
	for rows.Next() {
		var entry results.SweepEntry
		if err := rows.Scan(&entry.ID, &entry.Name, &entry.SubmittedAt, &entry.Queued, &entry.Running, &entry.Succeeded, &entry.Failed); err != nil {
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
		for i, child := range children {
			payload, err := json.Marshal(child)
			if err != nil {
				return Sweep{}, false, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO runs(id,plan,sweep_id,sweep_ordinal) VALUES($1,$2,$3,$4)`, uuid.NewString(), string(payload), id, i+1)
			if err != nil {
				return Sweep{}, false, err
			}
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
