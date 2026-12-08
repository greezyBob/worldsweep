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
	plan, err := executablePlan(spec, 6)
	if err != nil {
		return runstore.Sweep{}, false, err
	}
	return store.PutSweep(ctx, id.String(), plan, plan.SingleRunPlans())
}

func executablePlan(spec experiment.Spec, maxRuns int) (experiment.Plan, error) {
	plan, err := experiment.Preview(spec)
	if err != nil {
		return experiment.Plan{}, &InvalidSpec{err.Error()}
	}
	spec = plan.Spec
	const workloadRule = "submission requires cifar10-cnn-smoke-v1, fp32 or fp16 precision, and a timeout of at most 120 seconds"
	if spec.Workload != "cifar10-cnn-smoke-v1" || len(spec.Grid) != 1 || len(spec.Grid["precision"]) == 0 || spec.TimeoutSeconds > 120 {
		return experiment.Plan{}, &InvalidSpec{workloadRule}
	}
	for _, precision := range spec.Grid["precision"] {
		if precision != "fp32" && precision != "fp16" {
			return experiment.Plan{}, &InvalidSpec{workloadRule}
		}
	}
	if plan.RunCount > maxRuns {
		return experiment.Plan{}, &InvalidSpec{"submit exactly one run or a sweep of up to six runs"}
	}
	return plan, nil
}
