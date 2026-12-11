package api_test

import (
	"math"
	"reflect"
	"testing"

	"github.com/greezyBob/worldsweep/internal/api"
	"github.com/greezyBob/worldsweep/internal/simulation"
)

func contention() simulation.Scenario {
	return simulation.Scenario{
		Pools: []simulation.Pool{{Model: "A100", Count: 2, HourlyCents: 300}},
		Teams: []simulation.Team{{Name: "Vision", Quota: 1}, {Name: "Language", Quota: 1}},
		Jobs: []simulation.Job{
			{Team: "Vision", Duration: 60, Checkpoint: true},
			{Team: "Vision", Duration: 60, Checkpoint: true},
			{Team: "Language", Duration: 10, Arrival: 10, Priority: 3},
		},
	}
}

func TestSimulationPolicies(t *testing.T) {
	h := api.Handler()
	var results, again []simulation.Result
	for _, out := range []*[]simulation.Result{&results, &again} {
		request(t, h, "POST", "/v1/simulations", contention(), 200, out)
	}
	if len(results) != 3 || !reflect.DeepEqual(results, again) {
		t.Fatalf("unstable replay: %+v", results)
	}
	for i, r := range results {
		if r.Policy != []string{"strict", "borrow", "reclaim"}[i] || r.Completed != 3 || r.End != []int{120, 70, 70}[i] || r.Cost != 6.5 || r.GPUminutes != 130 || r.Stop != "complete" {
			t.Fatal(r)
		}
		if r.Wait == nil || math.Abs(*r.Wait-[]float64{20, 50.0 / 3, 0}[i]) > 1e-6 {
			t.Fatal(r)
		}
	}
	r := results[2]
	if r.Preemptions != 1 || r.Segments[0].Reason != "preempted" || r.Segments[0].End != 10 {
		t.Fatal(r)
	}
	s := contention()
	for i := range s.Jobs {
		s.Jobs[i].Checkpoint = false
	}
	request(t, h, "POST", "/v1/simulations", s, 200, &results)
	if results[2].Preemptions != 0 {
		t.Fatal(results[2])
	}
}

func TestSimulationOutageAndBudget(t *testing.T) {
	h := api.Handler()
	s := contention()
	s.Pools = []simulation.Pool{{Model: "A100", Count: 1, HourlyCents: 300}, {Model: "H100", Count: 1, HourlyCents: 600}}
	s.Jobs = s.Jobs[:1]
	s.Jobs[0].Model = "H100"
	s.Outage = &simulation.Outage{GPU: 1, Start: 10, End: 15}
	var results []simulation.Result
	for _, checkpoint := range []bool{true, false} {
		s.Jobs[0].Checkpoint = checkpoint
		request(t, h, "POST", "/v1/simulations", s, 200, &results)
		for _, r := range results {
			want := 75
			if checkpoint {
				want = 65
			}
			if r.End != want || r.Segments[0].GPU != 1 || r.Segments[0].Reason != "outage" || r.Segments[1].Start != 15 {
				t.Fatal(r)
			}
		}
	}
	s.Budget = 227
	request(t, h, "POST", "/v1/simulations", s, 200, &results)
	for _, r := range results {
		if r.Stop != "budget" || r.End != 27 || r.Cost != 2.2 || r.Completed != 0 {
			t.Fatal(r)
		}
	}
	s.Budget = 1
	request(t, h, "POST", "/v1/simulations", s, 200, &results)
	if len(results[0].Segments) != 0 || results[0].Wait != nil || results[0].Cost != 0 {
		t.Fatal(results)
	}
	s.Jobs[0].Model = "unknown"
	request(t, h, "POST", "/v1/simulations", s, 422, nil)
	s = contention()
	s.Teams[0].Quota = 2
	request(t, h, "POST", "/v1/simulations", s, 422, nil)
	request(t, h, "POST", "/v1/simulations", map[string]bool{"submit": true}, 400, nil)
}
