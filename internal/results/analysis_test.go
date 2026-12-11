package results_test

import (
	"math"
	"testing"

	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/results"
)

func TestPairedThroughputRecommendation(t *testing.T) {
	plan := experiment.Plan{Spec: experiment.Spec{Objective: "throughput", MinAccuracy: .9, Seeds: []uint32{1, 2}}}
	row := func(name string, seed uint32, accuracy, speed float64) results.Row {
		return results.Row{Seed: seed, Parameters: map[string]string{"model": name}, Status: "succeeded", Metrics: &results.Metrics{Accuracy: accuracy, Throughput: speed}}
	}
	rows := []results.Row{
		row("baseline", 1, .95, 20), row("baseline", 2, .93, 30),
		row("fast", 1, .94, 40), row("fast", 2, .90, 60),
		row("inaccurate", 1, .50, 100), row("inaccurate", 2, .52, 110),
		row("partial", 2, .99, 200),
	}
	report := results.Analyze(plan, rows)
	if report.Best != 1 || report.Groups[3].Pareto || report.Groups[3].SD != nil {
		t.Fatal(report)
	}
	fast := report.Groups[1]
	if fast.SpeedDelta != 25 || math.Abs(fast.Delta+.02) > 1e-8 || fast.SD == nil || math.Abs(*fast.SD-math.Sqrt(.0002)) > 1e-8 {
		t.Fatal(fast)
	}
	rows[0].Status = "failed"
	if r := results.Analyze(plan, rows); r.Best != -1 {
		t.Fatal(r)
	}
}
