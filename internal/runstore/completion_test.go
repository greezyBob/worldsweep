package runstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"github.com/greezyBob/worldsweep/internal/submission"
	"github.com/greezyBob/worldsweep/internal/webhook"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestSweepCompletionRetriesWithoutExecutingAgain(t *testing.T) {
	ctx := t.Context()
	store := isolatedStore(t)
	spec := experiment.Spec{Name: "notify", Workload: "cifar10-cnn-smoke-v1", Seeds: []uint32{7, 19}, Grid: map[string][]string{"precision": {"fp32"}}, GPUsPerRun: 1, TimeoutSeconds: 120}
	sweep, _, err := submission.SubmitSweep(ctx, store, uuid.New(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range sweep.RunIDs {
		err := store.WithSlot(ctx, "image", func(record runstore.Record) (json.RawMessage, string, error) {
			if record.ID != id {
				t.Fatalf("unexpected claim: %s", record.ID)
			}
			if i == 0 {
				return nil, "timeout", nil
			}
			return json.RawMessage(`{}`), "", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, _, err := store.ClaimCompletion(ctx); !errors.Is(err, runstore.ErrQueueEmpty) {
				t.Fatalf("premature event: %v", err)
			}
		}
	}
	// Simulate a receiver that got the first POST but could not acknowledge it.
	requests := make(chan runstore.Completion, 4)
	readingBacklog := make(chan struct{})
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event runstore.Completion
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&event) != nil {
			t.Error("invalid webhook request")
		}
		calls++
		if calls == 1 {
			requests <- event
			select {
			case <-readingBacklog:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
			requests <- event
		}
	}))
	defer server.Close()
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	previousMeter := otel.GetMeterProvider()
	otel.SetMeterProvider(meter)
	defer func() {
		otel.SetMeterProvider(previousMeter)
		meter.Shutdown(context.Background())
	}()
	dispatcher, err := webhook.New(store, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	dispatchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); dispatcher.Run(dispatchCtx, slog.Default()) }()
	defer func() { cancel(); <-done }()
	var first runstore.Completion
	for i := 0; i < 2; i++ {
		select {
		case event := <-requests:
			if event.ID == "" || event.CompletedAt.IsZero() || event.ResourceID != sweep.ID || event.Type != "sweep.completed" || event.Path != "/v1/sweeps/"+sweep.ID || event.Failed != 1 || event.Succeeded != 1 {
				t.Fatalf("unexpected completion: %+v", event)
			}
			if i == 0 {
				first = event
				pending := readOutboxMetric(t, reader, "worldsweep.outbox.pending").(metricdata.Gauge[int64])
				if len(pending.DataPoints) != 1 || pending.DataPoints[0].Value != 1 {
					t.Fatalf("in-flight event must remain pending: %+v", pending)
				}
				close(readingBacklog)
			} else if event != first {
				t.Fatalf("event changed on retry: %+v", event)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for webhook")
		}
	}
	attempts := readOutboxMetric(t, reader, "worldsweep.outbox.delivery.attempts").(metricdata.Sum[int64])
	for _, point := range attempts.DataPoints {
		if outcome, ok := point.Attributes.Value(attribute.Key("outcome")); ok && outcome.AsString() == "retry" && point.Value == 1 {
			return
		}
	}
	t.Fatalf("expected a recorded retry attempt: %+v", attempts)
}

func readOutboxMetric(t *testing.T, reader *sdkmetric.ManualReader, name string) metricdata.Aggregation {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == name {
				return metric.Data
			}
		}
	}
	t.Fatalf("missing metric %s", name)
	return nil
}
