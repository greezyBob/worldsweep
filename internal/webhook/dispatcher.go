package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/greezyBob/worldsweep/internal/runstore"
)

type Dispatcher struct {
	store    *runstore.Store
	endpoint string
	client   *http.Client
}

func New(store *runstore.Store, endpoint string) (*Dispatcher, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("WORLDSWEEP_WEBHOOK_URL requires an absolute HTTP(S) URL")
	}
	if store == nil {
		return nil, errors.New("webhook delivery requires WORLDSWEEP_DATABASE_URL")
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Dispatcher{store: store, endpoint: endpoint, client: client}, nil
}

func (d *Dispatcher) Run(ctx context.Context, logger *slog.Logger) {
	for ctx.Err() == nil {
		event, attempt, err := d.store.ClaimCompletion(ctx)
		if err == nil {
			sendErr := d.post(ctx, event)
			if sendErr != nil && ctx.Err() == nil {
				logger.Warn("completion webhook will retry", "event_id", event.ID, "attempt", attempt, "error", sendErr)
			}
			err = d.store.FinishDelivery(ctx, event.ID, attempt, sendErr == nil)
			if err == nil {
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if !errors.Is(err, runstore.ErrQueueEmpty) {
			logger.Error("completion outbox unavailable", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (d *Dispatcher) post(ctx context.Context, event runstore.Completion) error {
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("receiver returned %s", resp.Status)
	}
	return nil
}
