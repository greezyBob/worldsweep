package experiment

import (
	"reflect"
	"strings"
	"testing"
)

func TestPreviewExpandsGridInStableOrder(t *testing.T) {
	spec := Spec{
		Name: "Precision comparison", Workload: "cifar10-resnet", GPUsPerRun: 1, TimeoutSeconds: 600,
		Seeds: []uint32{7, 19},
		Grid: map[string][]string{
			"precision": {"fp32", "fp16"},
			"optimizer": {"adamw", "sgd"},
		},
	}
	plan, err := Preview(spec)
	if err != nil {
		t.Fatal(err)
	}
	want := []Run{
		{1, 7, map[string]string{"optimizer": "adamw", "precision": "fp32"}},
		{2, 19, map[string]string{"optimizer": "adamw", "precision": "fp32"}},
		{3, 7, map[string]string{"optimizer": "adamw", "precision": "fp16"}},
		{4, 19, map[string]string{"optimizer": "adamw", "precision": "fp16"}},
		{5, 7, map[string]string{"optimizer": "sgd", "precision": "fp32"}},
		{6, 19, map[string]string{"optimizer": "sgd", "precision": "fp32"}},
		{7, 7, map[string]string{"optimizer": "sgd", "precision": "fp16"}},
		{8, 19, map[string]string{"optimizer": "sgd", "precision": "fp16"}},
	}
	if plan.RunCount != len(want) || !reflect.DeepEqual(plan.Runs, want) {
		t.Fatalf("got %d runs: %+v", plan.RunCount, plan.Runs)
	}
	children := plan.SingleRunPlans()
	if len(children) != len(want) {
		t.Fatalf("got %d child plans, want %d", len(children), len(want))
	}
	for i, child := range children {
		expected := want[i]
		expected.Ordinal = 1
		if !reflect.DeepEqual(child.Runs, []Run{expected}) {
			t.Fatalf("child %d: got %+v, want %+v", i, child.Runs, expected)
		}
		replanned, err := Preview(child.Spec)
		if err != nil || !reflect.DeepEqual(child, replanned) {
			t.Fatalf("child %d spec does not reproduce its plan: %+v, %v", i, child, err)
		}
	}
}

func TestPreviewRejectsOversizedGrid(t *testing.T) {
	spec := Spec{
		Name: "Large sweep", Workload: "cifar10-resnet", GPUsPerRun: 1, TimeoutSeconds: 600,
		Seeds: []uint32{7, 19},
		Grid:  map[string][]string{"precision": make([]string, maxRuns/2+1)},
	}
	if _, err := Preview(spec); err == nil || !strings.Contains(err.Error(), "exceeds the limit") {
		t.Fatalf("expected the run cap error, got %v", err)
	}
}
