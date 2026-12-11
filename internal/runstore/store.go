package runstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/greezyBob/worldsweep/internal/experiment"
	_ "github.com/lib/pq"
)

type Store struct{ db *sql.DB }

type Record struct {
	Logs     string          `json:"logs,omitempty"`
	Cancel   bool            `json:"cancel_requested,omitempty"`
	Started  *time.Time      `json:"started_at,omitempty"`
	Finished *time.Time      `json:"finished_at,omitempty"`
	Curve    json.RawMessage `json:"curve,omitempty"`

	ID        string          `json:"id"`
	Status    string          `json:"status"`
	CreatedAt time.Time       `json:"created_at"`
	Plan      experiment.Plan `json:"plan"`
	Image     string          `json:"image,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     string          `json:"error,omitempty"`
	Cluster   *ClusterRun     `json:"cluster,omitempty"`
}

type ClusterTarget struct {
	Context   string `json:"context"`
	Namespace string `json:"namespace"`
	Queue     string `json:"queue"`
}

type ClusterRun struct {
	ClusterTarget
	Job   string `json:"job"`
	UID   string `json:"job_uid,omitempty"`
	Phase string `json:"phase,omitempty"`
}

var ErrConflict = errors.New("run ID already belongs to a different plan")

func Open(ctx context.Context, url string) (*Store, error) {
	db, err := sql.Open("postgres", url)
	if err != nil {
		return nil, err
	}
	_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS runs (
		id uuid PRIMARY KEY,
		status text NOT NULL DEFAULT 'queued',
		created_at timestamptz NOT NULL DEFAULT now(),
		plan jsonb NOT NULL
	);
	ALTER TABLE runs ADD COLUMN IF NOT EXISTS cancel_requested boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS started_at timestamptz,
 ADD COLUMN IF NOT EXISTS finished_at timestamptz,
 ADD COLUMN IF NOT EXISTS logs text,
 ADD COLUMN IF NOT EXISTS curve jsonb,
 ADD COLUMN IF NOT EXISTS image text,
		ADD COLUMN IF NOT EXISTS result jsonb,
		ADD COLUMN IF NOT EXISTS failure text,
		ADD COLUMN IF NOT EXISTS cluster_target text,
		ADD COLUMN IF NOT EXISTS cluster_job_uid text,
		ADD COLUMN IF NOT EXISTS cluster_phase text;
	CREATE TABLE IF NOT EXISTS sweeps (
		id uuid PRIMARY KEY, plan jsonb NOT NULL
	);
	ALTER TABLE sweeps ADD COLUMN IF NOT EXISTS validation_id uuid REFERENCES sweeps(id);
 ALTER TABLE runs ADD COLUMN IF NOT EXISTS sweep_id uuid REFERENCES sweeps(id),
		ADD COLUMN IF NOT EXISTS sweep_ordinal integer;
	CREATE UNIQUE INDEX IF NOT EXISTS runs_sweep_order ON runs(sweep_id,sweep_ordinal) WHERE sweep_id IS NOT NULL;
	CREATE TABLE IF NOT EXISTS completion_events (
		id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
		kind text NOT NULL,
		resource_id uuid NOT NULL,
		completed_at timestamptz NOT NULL DEFAULT now(),
		succeeded integer NOT NULL, failed integer NOT NULL,
		attempt integer NOT NULL DEFAULT 0,
		available_at timestamptz NOT NULL DEFAULT now(),
		delivered_at timestamptz,
		UNIQUE(kind,resource_id)
	);
	ALTER TABLE completion_events ADD COLUMN IF NOT EXISTS cancelled integer NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS pruned integer NOT NULL DEFAULT 0;
 CREATE INDEX IF NOT EXISTS pending_events ON completion_events(available_at,id) WHERE delivered_at IS NULL`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Put(ctx context.Context, id string, plan experiment.Plan) (Record, bool, error) {
	data, err := json.Marshal(plan)
	if err != nil {
		return Record{}, false, err
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO runs (id, plan) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING`, id, string(data))
	if err != nil {
		return Record{}, false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return Record{}, false, err
	}
	record, err := s.Get(ctx, id)
	if err == nil && rows == 0 {
		existing, err := json.Marshal(record.Plan)
		if err != nil {
			return Record{}, false, err
		}
		if string(existing) != string(data) {
			return Record{}, false, ErrConflict
		}
	}
	return record, rows == 1, err
}

func (s *Store) Get(ctx context.Context, id string) (Record, error) {
	return get(ctx, s.db, id)
}

func get(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) (Record, error) {
	var record Record
	var data, curve, result []byte
	var target sql.NullString
	var uid, phase string
	err := db.QueryRowContext(ctx, `SELECT id, status, created_at, plan, coalesce(image,''), result, coalesce(failure,''),
		cluster_target, coalesce(cluster_job_uid,''), coalesce(cluster_phase,''),cancel_requested,started_at,finished_at,curve,coalesce(logs,'') FROM runs WHERE id = $1`, id).
		Scan(&record.ID, &record.Status, &record.CreatedAt, &data, &record.Image, &result, &record.Error, &target, &uid, &phase, &record.Cancel, &record.Started, &record.Finished, &curve, &record.Logs)
	if err != nil {
		return Record{}, err
	}
	if err := json.Unmarshal(data, &record.Plan); err != nil {
		return Record{}, err
	}
	if target.Valid {
		record.Cluster = &ClusterRun{Job: "worldsweep-" + record.ID, UID: uid, Phase: phase}
		if err := json.Unmarshal([]byte(target.String), &record.Cluster.ClusterTarget); err != nil {
			return Record{}, err
		}
	}
	record.Curve = curve
	record.Result = result
	return record, nil
}
