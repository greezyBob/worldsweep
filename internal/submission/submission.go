// Package submission validates approved experiment specs and queues their runs.
package submission

import (
	"context"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
)

// InvalidSpec means the spec cannot be submitted for local execution.
type InvalidSpec struct{ Reason string }

func (e *InvalidSpec) Error() string { return e.Reason }

func SubmitRun(ctx context.Context, store *runstore.Store, id uuid.UUID, spec experiment.Spec) (runstore.Record, bool, error) {
	plan, err := executablePlan(spec, 1)
	if err != nil {
		return runstore.Record{}, false, err
	}
	return store.Put(ctx, id.String(), plan)
}

func SubmitSweep(ctx context.Context, store *runstore.Store, id uuid.UUID, spec experiment.Spec) (runstore.Sweep, bool, error) {
	plan, err := executablePlan(spec, 256)
	if err != nil {
		return runstore.Sweep{}, false, err
	}
	return store.PutSweep(ctx, id.String(), plan, plan.SingleRunPlans())
}

func executablePlan(spec experiment.Spec, maxRuns int) (experiment.Plan, error) {
	plan, err := experiment.Review(spec)
	if err != nil {
		return experiment.Plan{}, &InvalidSpec{err.Error()}
	}
	if plan.Spec.Revision != spec.Revision {
		return experiment.Plan{}, &InvalidSpec{"preview this workload first and submit the returned spec with workload_revision"}
	}
	if plan.RunCount > maxRuns {
		return experiment.Plan{}, &InvalidSpec{"submit exactly one run to this endpoint"}
	}
	return plan, nil
}
