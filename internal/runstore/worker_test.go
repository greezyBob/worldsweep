package runstore_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
)

func isolatedStore(t *testing.T) *runstore.Store {
	t.Helper()
	dsn := os.Getenv("WORLDSWEEP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set WORLDSWEEP_TEST_DATABASE_URL to a disposable Postgres database")
	}
	ctx := t.Context()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	schema := "worker_" + uuid.New().String()[:8]
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	store, err := runstore.Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestInterruptedClaimResumesBeforeNextRun(t *testing.T) {
	ctx := t.Context()
	store := isolatedStore(t)
	first, second := uuid.NewString(), uuid.NewString()
	for _, id := range []string{first, second} {
		if _, _, err := store.Put(ctx, id, experiment.Plan{}); err != nil {
			t.Fatal(err)
		}
	}
	interrupted := errors.New("worker disconnected")
	err := store.WithSlot(ctx, "first-image", func(r runstore.Record) (json.RawMessage, string, error) {
		if r.ID != first || r.Status != "running" {
			t.Fatalf("unexpected claim: %+v", r)
		}
		err := store.WithSlot(ctx, "another-image", func(runstore.Record) (json.RawMessage, string, error) {
			t.Fatal("two workers entered the same slot")
			return nil, "", nil
		})
		if err == nil {
			t.Fatal("second worker expected busy slot")
		}
		return nil, "", interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	err = store.WithSlot(ctx, "new-image", func(r runstore.Record) (json.RawMessage, string, error) {
		if r.ID != first || r.Image != "first-image" {
			t.Fatalf("did not resume original attempt: %+v", r)
		}
		return nil, "timeout", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for id, status := range map[string]string{first: "failed", second: "queued"} {
		r, err := store.Get(ctx, id)
		if err != nil || r.Status != status {
			t.Fatalf("run %s: %+v, %v", id, r, err)
		}
	}
}
