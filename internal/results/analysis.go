package results

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/greezyBob/worldsweep/internal/experiment"
)

type Comparison struct {
	Parameters map[string]string `json:"parameters"`
	N          int               `json:"n"`
	Pairs      int               `json:"pairs"`
	Accuracy   float64           `json:"accuracy"`
	Speed      float64           `json:"speed"`
	Peak       float64           `json:"mean_peak_bytes"`
	Delta      float64           `json:"paired_accuracy_delta"`
	SD         *float64          `json:"paired_delta_sd,omitempty"`
	SpeedDelta float64           `json:"paired_speed_delta"`
	Pareto     bool              `json:"pareto"`
}
type Report struct {
	TrainingSeconds float64             `json:"training_seconds"`
	Measured        int                 `json:"timed_runs"`
	TrainingCost    *float64            `json:"training_cost_usd,omitempty"`
	Groups          []Comparison        `json:"groups"`
	Recommendation  string              `json:"recommendation"`
	Next            string              `json:"next"`
	Best            int                 `json:"best_index"`
	Complete        bool                `json:"complete"`
	Estimate        experiment.Estimate `json:"estimate"`
}

func Analyze(plan experiment.Plan, rows []Row) Report {
	r := Report{Best: -1, Complete: true, Estimate: plan.Estimate(), Recommendation: "Waiting for complete seed coverage.", Next: "Wait for active runs to finish."}
	groups := map[string]int{}
	baseline := map[uint32]*Metrics{}
	var sums []float64
	var failed bool
	for _, row := range rows {
		key, _ := json.Marshal(row.Parameters)
		i, ok := groups[string(key)]
		if !ok {
			i = len(groups)
			groups[string(key)] = i
			r.Groups = append(r.Groups, Comparison{Parameters: row.Parameters})
			sums = append(sums, 0)
		}
		if row.Status == "queued" || row.Status == "running" {
			r.Complete = false
		}
		if row.Status == "failed" || row.Status == "cancelled" {
			failed = true
		}
		m := row.Metrics
		if m == nil || row.Status != "succeeded" {
			continue
		}
		if m.TrainingSeconds > 0 {
			r.TrainingSeconds += m.TrainingSeconds
			r.Measured++
		}
		if i == 0 {
			baseline[row.Seed] = m
		}
		g := &r.Groups[i]
		g.N++
		g.Accuracy += m.Accuracy
		g.Speed += m.Throughput
		g.Peak += float64(m.PeakBytes)
		if b := baseline[row.Seed]; b != nil {
			d := m.Accuracy - b.Accuracy
			g.Pairs++
			g.Delta += d
			sums[i] += d * d
			g.SpeedDelta += m.Throughput - b.Throughput
		}
	}
	for i := range r.Groups {
		g := &r.Groups[i]
		if g.N == 0 {
			continue
		}
		n := float64(g.N)
		g.Accuracy /= n
		g.Speed /= n
		g.Peak /= n
		if g.Pairs > 0 {
			p := float64(g.Pairs)
			g.Delta /= p
			g.SpeedDelta /= p
			if p > 1 {
				sd := math.Sqrt(math.Max(0, (sums[i]-p*g.Delta*g.Delta)/(p-1)))
				g.SD = &sd
			}
		}
	}
	if r.Measured > 0 && plan.Spec.HourlyUSD > 0 {
		cost := r.TrainingSeconds * float64(plan.Spec.GPUsPerRun) * plan.Spec.HourlyUSD / 3600
		r.TrainingCost = &cost
	}
	if !r.Complete {
		return r
	}
	spec := plan.Spec
	score := func(g Comparison) float64 {
		if spec.Objective == "throughput" {
			return g.Speed
		}
		return g.Accuracy
	}
	for i := range r.Groups {
		g := &r.Groups[i]
		if g.Pairs != len(spec.Seeds) {
			continue
		}
		g.Pareto = true
		for _, other := range r.Groups {
			if other.Pairs == g.Pairs && other.Accuracy >= g.Accuracy && other.Speed >= g.Speed && (other.Accuracy > g.Accuracy || other.Speed > g.Speed) {
				g.Pareto = false
				break
			}
		}
		if g.Accuracy >= spec.MinAccuracy && (r.Best < 0 || score(*g) > score(r.Groups[r.Best])) {
			r.Best = i
		}
	}
	r.Recommendation = "No fully paired configuration meets the accuracy threshold."
	r.Next = "Review the threshold or try another configuration."
	if r.Best >= 0 {
		g := r.Groups[r.Best]
		var labels []string
		for _, k := range slices.Sorted(maps.Keys(g.Parameters)) {
			labels = append(labels, strings.ReplaceAll(k, "_", " ")+" "+g.Parameters[k])
		}
		params := strings.Join(labels, ", ")
		r.Recommendation = fmt.Sprintf("Best observed %s · %.2f%% accuracy (%+.2f points vs baseline) across %d paired seeds.", params, 100*g.Accuracy, 100*g.Delta, g.Pairs)
		if spec.Objective == "throughput" {
			r.Recommendation += fmt.Sprintf(" %.0f samples/s (%+.0f vs baseline).", g.Speed, g.SpeedDelta)
		}
		r.Next = "Validate the leader against the baseline on fresh seeds before adopting it."
	}
	if failed {
		r.Next = "Inspect incomplete configurations and retry failed runs before drawing conclusions."
	}
	return r
}

// FollowUp prepares a new reviewable experiment. Never mutate historical runs.
func (s Summary) FollowUp(mode string) (experiment.Spec, error) {
	spec := s.Spec
	spec.Parent = s.ID
	spec.Validate = nil
	switch mode {
	case "fork":
		return spec, nil
	case "retry":
		spec.Strategy = "grid"
		spec.Only = nil
		for i, row := range s.Runs {
			if row.Status == "failed" || row.Status == "cancelled" {
				ordinal := i + 1
				if len(s.Spec.Only) > 0 {
					ordinal = s.Spec.Only[i]
				}
				spec.Only = append(spec.Only, ordinal)
			}
		}
		if len(spec.Only) == 0 {
			return spec, fmt.Errorf("no failed or cancelled runs")
		}
	case "validate":
		if s.Report.Best < 0 {
			return spec, fmt.Errorf("no eligible leader")
		}
		spec.Strategy = "grid"
		spec.Name = "Validation · " + spec.Name
		spec.Only = nil
		used := map[uint32]bool{}
		for _, seed := range spec.Seeds {
			used[seed] = true
		}
		spec.Seeds = s.Spec.Validate
		for seed := uint32(1); len(spec.Seeds) < len(s.Spec.Seeds); seed++ {
			if !used[seed] {
				spec.Seeds = append(spec.Seeds, seed)
			}
		}
		plan, err := experiment.Preview(spec)
		if err != nil {
			return spec, err
		}
		for i, run := range plan.Runs {
			if maps.Equal(run.Parameters, s.Report.Groups[0].Parameters) || maps.Equal(run.Parameters, s.Report.Groups[s.Report.Best].Parameters) {
				spec.Only = append(spec.Only, i+1)
			}
		}
	default:
		return spec, fmt.Errorf("expected fork, retry or validate")
	}
	return spec, nil
}
