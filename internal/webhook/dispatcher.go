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
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

type Dispatcher struct {
	store            *runstore.Store
	endpoint         string
	client           *http.Client
	tracer           trace.Tracer
	attempts         metric.Int64Counter
	deliveryDuration metric.Float64Histogram
}

func New(store *runstore.Store, endpoint string) (*Dispatcher, error) {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("WORLDSWEEP_WEBHOOK_URL requires an absolute HTTP(S) URL")
	}
	if store == nil {
		return nil, errors.New("webhook delivery requires WORLDSWEEP_DATABASE_URL")
	}
	meter := otel.Meter("worldsweep.outbox")
	attempts, err := meter.Int64Counter("worldsweep.outbox.delivery.attempts", metric.WithUnit("{attempt}"))
	if err != nil {
		return nil, err
	}
	duration, err := meter.Float64Histogram("worldsweep.outbox.delivery.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Dispatcher{
		store: store, endpoint: endpoint, client: client,
		tracer: otel.Tracer("worldsweep.outbox"), attempts: attempts, deliveryDuration: duration,
	}, nil
}

func (d *Dispatcher) Run(ctx context.Context, logger *slog.Logger) {
	registration, err := d.observeBacklog(logger)
	if err != nil {
		logger.Warn("cannot observe completion outbox backlog", "error", err)
	} else {
		defer registration.Unregister()
	}
	for ctx.Err() == nil {
		event, attempt, err := d.store.ClaimCompletion(ctx)
		if err == nil {
			err = d.deliver(ctx, logger, event, attempt)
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

func (d *Dispatcher) observeBacklog(logger *slog.Logger) (metric.Registration, error) {
	meter := otel.Meter("worldsweep.outbox")
	pending, err := meter.Int64ObservableGauge("worldsweep.outbox.pending", metric.WithUnit("{event}"))
	if err != nil {
		return nil, err
	}
	oldest, err := meter.Float64ObservableGauge("worldsweep.outbox.oldest_pending.age", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	return meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		count, age, err := d.store.CompletionBacklog(ctx)
		if err != nil {
			logger.WarnContext(ctx, "cannot observe completion outbox backlog", "error", err)
			return nil
		}
		observer.ObserveInt64(pending, count)
		observer.ObserveFloat64(oldest, age)
		return nil
	}, pending, oldest)
}

func (d *Dispatcher) deliver(ctx context.Context, logger *slog.Logger, event runstore.Completion, attempt int) error {
	started := time.Now()
	eventType := attribute.String("event.type", event.Type)
	ctx, span := d.tracer.Start(ctx, "outbox.deliver", trace.WithAttributes(eventType,
		attribute.String("event.id", event.ID), attribute.Int("delivery.attempt", attempt)))
	defer span.End()
	sendErr := d.post(ctx, event)
	if sendErr != nil && ctx.Err() == nil {
		logger.WarnContext(ctx, "completion webhook will retry", "event_id", event.ID, "attempt", attempt, "error", sendErr)
	}
	err := d.store.FinishDelivery(ctx, event.ID, attempt, sendErr == nil)
	outcome := "delivered"
	switch {
	case (sendErr != nil || err != nil) && ctx.Err() != nil:
		outcome = "canceled"
	case err != nil:
		outcome = "store_error"
		span.SetStatus(codes.Error, "could not record delivery outcome")
	case sendErr != nil:
		outcome = "retry"
		span.SetStatus(codes.Error, "webhook request failed")
	}
	attributes := metric.WithAttributes(eventType, attribute.String("outcome", outcome))
	d.attempts.Add(ctx, 1, attributes)
	d.deliveryDuration.Record(ctx, time.Since(started).Seconds(), attributes)
	return err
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
	trace.SpanFromContext(ctx).SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("receiver returned %s", resp.Status)
	}
	return nil
}
