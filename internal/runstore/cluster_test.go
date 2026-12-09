package runstore_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"github.com/greezyBob/worldsweep/internal/submission"
)

func TestClusterReconciliationDispatchesAllRunsBeforeCompletion(t *testing.T) {
	ctx := t.Context()
	store := isolatedStore(t)
	spec := experiment.Spec{Name: "cluster", Workload: "cifar10-cnn-smoke-v1", Seeds: []uint32{7, 19},
		Grid: map[string][]string{"precision": {"fp32"}}, GPUsPerRun: 1, TimeoutSeconds: 120}
	sweep, _, err := submission.SubmitSweep(ctx, store, uuid.New(), spec)
	if err != nil {
		t.Fatal(err)
	}

	target := runstore.ClusterTarget{Context: "gpu-cluster", Namespace: "worldsweep", Queue: "gpu"}
	var dispatched []string
	err = store.ReconcileCluster(ctx, target, "original-image", func(r runstore.Record) (runstore.ClusterObservation, error) {
		dispatched = append(dispatched, r.ID)
		return runstore.ClusterObservation{UID: r.ID, Phase: "waiting_for_admission"}, nil
	})
	if err != nil || !slices.Equal(dispatched, sweep.RunIDs) {
		t.Fatalf("dispatch: %v, %v", dispatched, err)
	}
	if err := store.WithSlot(ctx, "local-image", func(runstore.Record) (json.RawMessage, string, error) {
		t.Fatal("local worker picked up a cluster run")
		return nil, "", nil
	}); !errors.Is(err, runstore.ErrQueueEmpty) {
		t.Fatal(err)
	}

	for i, id := range sweep.RunIDs {
		err = store.ReconcileCluster(ctx, target, "updated-image", func(r runstore.Record) (runstore.ClusterObservation, error) {
			if r.Image != "original-image" || r.Cluster.UID != r.ID || r.Cluster.ClusterTarget != target {
				t.Fatalf("did not resume original cluster Job: %+v (%+v)", r, r.Cluster)
			}
			state := runstore.ClusterObservation{UID: r.Cluster.UID, Phase: "admitted"}
			if r.ID == id {
				state.Result = json.RawMessage(`{}`)
			}
			return state, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := store.Get(ctx, id)
		if err != nil || run.Status != "succeeded" || run.Cluster.Phase != "" {
			t.Fatalf("terminal run: %+v, %v", run, err)
		}
		event, _, err := store.ClaimCompletion(ctx)
		if i == 0 && !errors.Is(err, runstore.ErrQueueEmpty) {
			t.Fatalf("event before sweep completion: %v", err)
		}
		if i == 1 && (err != nil || event.ResourceID != sweep.ID || event.Succeeded != 2 || event.Failed != 0) {
			t.Fatalf("sweep completion: %+v, %v", event, err)
		}
	}
}
