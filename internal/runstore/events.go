package runstore

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Completion struct {
	Cancelled   int       `json:"cancelled,omitempty"`
	Pruned      int       `json:"pruned,omitempty"`
	ID          string    `json:"event_id"`
	Type        string    `json:"type"`
	ResourceID  string    `json:"resource_id"`
	CompletedAt time.Time `json:"completed_at"`
	Succeeded   int       `json:"succeeded"`
	Failed      int       `json:"failed"`
	Path        string    `json:"resource_path"`
}

// CompletionBacklog includes every undelivered event, even during a lease or retry delay.
func (s *Store) CompletionBacklog(ctx context.Context) (pending int64, oldestAgeSeconds float64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*),
		greatest(0, extract(epoch FROM (now() - min(completed_at))))::double precision
		FROM completion_events WHERE delivered_at IS NULL`).Scan(&pending, &oldestAgeSeconds)
	return pending, oldestAgeSeconds, err
}

// ClaimCompletion leases an event longer than the dispatcher's HTTP timeout.
// The attempt number fences off acknowledgements from an expired lease.
func (s *Store) ClaimCompletion(ctx context.Context) (Completion, int, error) {
	var event Completion
	var attempt int
	err := s.db.QueryRowContext(ctx, `UPDATE completion_events SET attempt=attempt+1,available_at=now()+interval '30 seconds'
		WHERE id=(SELECT id FROM completion_events WHERE delivered_at IS NULL AND available_at<=now()
		ORDER BY available_at,id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id,kind,resource_id,completed_at,succeeded,failed,cancelled,pruned,attempt`).
		Scan(&event.ID, &event.Type, &event.ResourceID, &event.CompletedAt, &event.Succeeded, &event.Failed, &event.Cancelled, &event.Pruned, &attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return Completion{}, 0, ErrQueueEmpty
	}
	if err != nil {
		return Completion{}, 0, err
	}
	event.Path = "/v1/runs/" + event.ResourceID
	if event.Type == "sweep.completed" {
		event.Path = "/v1/sweeps/" + event.ResourceID
	}
	return event, attempt, nil
}

func (s *Store) FinishDelivery(ctx context.Context, id string, attempt int, delivered bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE completion_events
		SET delivered_at=CASE WHEN $3 THEN now() END,
		available_at=now()+make_interval(secs=>least(300, 1 << least(attempt-1,9)))
		WHERE id=$1 AND attempt=$2 AND delivered_at IS NULL`, id, attempt, delivered)
	return err
}
