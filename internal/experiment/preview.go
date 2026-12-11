package experiment

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	maxRuns           = 256
	maxGridParameters = 16
)

type Spec struct {
	Revision         string `json:"workload_revision,omitempty"`
	MaxParallel      int    `json:"max_parallel_runs,omitempty"`
	AdmissionSeconds int    `json:"admission_timeout_seconds,omitempty"`

	Validate      []uint32 `json:"validation_seeds,omitempty"`
	Only          []int    `json:"only_ordinals,omitempty"`
	Parent        string   `json:"parent_sweep_id,omitempty"`
	Objective     string   `json:"objective,omitempty"`
	MinAccuracy   float64  `json:"min_accuracy,omitempty"`
	Strategy      string   `json:"strategy,omitempty"`
	HourlyUSD     float64  `json:"gpu_hourly_usd,omitempty"`
	MaxUSD        float64  `json:"max_usd,omitempty"`
	BudgetSeconds int      `json:"max_compute_seconds,omitempty"`

	Name           string              `json:"name"`
	Workload       string              `json:"workload"`
	Seeds          []uint32            `json:"seeds"`
	Grid           map[string][]string `json:"grid"`
	GPUsPerRun     int                 `json:"gpus_per_run"`
	TimeoutSeconds int                 `json:"timeout_seconds"`
}

type Run struct {
	Ordinal    int               `json:"ordinal"`
	Seed       uint32            `json:"seed"`
	Parameters map[string]string `json:"parameters"`
}

type Plan struct {
	Image   string   `json:"image,omitempty"`
	Command []string `json:"command,omitempty"`

	Spec     Spec  `json:"spec"`
	RunCount int   `json:"run_count"`
	Runs     []Run `json:"runs"`
}

// SingleRunPlans narrows each previewed combination to a standalone plan in
// sweep order. Within each standalone plan the only run has ordinal one.
func (p Plan) SingleRunPlans() []Plan {
	children := make([]Plan, 0, len(p.Runs))
	for _, run := range p.Runs {
		spec := p.Spec
		spec.Only = nil
		spec.Validate = nil
		spec.Seeds = []uint32{run.Seed}
		spec.Grid = make(map[string][]string, len(run.Parameters))
		for key, value := range run.Parameters {
			spec.Grid[key] = []string{value}
		}
		run.Ordinal = 1
		run.Parameters = maps.Clone(run.Parameters)
		children = append(children, Plan{Image: p.Image, Command: p.Command, Spec: spec, RunCount: 1, Runs: []Run{run}})
	}
	return children
}

func Preview(spec Spec) (Plan, error) {
	spec.Name = strings.TrimSpace(spec.Name)
	spec.Workload = strings.TrimSpace(spec.Workload)
	if spec.Name == "" || spec.Workload == "" {
		return Plan{}, fmt.Errorf("name and workload are required")
	}
	if spec.GPUsPerRun != 1 && !(spec.GPUsPerRun == 0 && spec.Workload == CPU) {
		return Plan{}, fmt.Errorf("gpus_per_run must be 1")
	}
	if spec.TimeoutSeconds < 1 {
		return Plan{}, fmt.Errorf("timeout_seconds must be positive")
	}
	if len(spec.Seeds) == 0 {
		return Plan{}, fmt.Errorf("at least one seed is required")
	}
	if len(spec.Seeds) > maxRuns {
		return Plan{}, fmt.Errorf("preview exceeds the limit of %d runs", maxRuns)
	}
	if len(spec.Grid) > maxGridParameters {
		return Plan{}, fmt.Errorf("grid exceeds the limit of %d parameters", maxGridParameters)
	}
	seeds := make(map[uint32]struct{}, len(spec.Seeds))
	for _, seed := range spec.Seeds {
		if _, exists := seeds[seed]; exists {
			return Plan{}, fmt.Errorf("duplicate seed: %d", seed)
		}
		seeds[seed] = struct{}{}
	}

	keys := slices.Sorted(maps.Keys(spec.Grid))
	runCount := len(spec.Seeds)
	for _, key := range keys {
		values := spec.Grid[key]
		if strings.TrimSpace(key) != key || key == "" || key == "seed" {
			return Plan{}, fmt.Errorf("invalid grid parameter name: %q", key)
		}
		if len(values) == 0 {
			return Plan{}, fmt.Errorf("grid parameter %q needs at least one value", key)
		}
		if len(values) > maxRuns/runCount {
			return Plan{}, fmt.Errorf("preview exceeds the limit of %d runs", maxRuns)
		}
		seen := make(map[string]struct{}, len(values))
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return Plan{}, fmt.Errorf("grid parameter %q contains a blank value", key)
			}
			if _, exists := seen[value]; exists {
				return Plan{}, fmt.Errorf("grid parameter %q has duplicate value %q", key, value)
			}
			seen[value] = struct{}{}
		}
		runCount *= len(values)
	}

	runs := make([]Run, 0, runCount)
	for index := range runCount {
		seed := spec.Seeds[index%len(spec.Seeds)]
		combination := index / len(spec.Seeds)
		parameters := make(map[string]string, len(keys))
		for _, key := range slices.Backward(keys) {
			values := spec.Grid[key]
			parameters[key] = values[combination%len(values)]
			combination /= len(values)
		}
		runs = append(runs, Run{Ordinal: index + 1, Seed: seed, Parameters: parameters})
	}
	if len(spec.Only) > 0 {
		if spec.Strategy == "adaptive" {
			return Plan{}, fmt.Errorf("selected runs require grid strategy")
		}
		selected := make([]Run, 0, len(spec.Only))
		last := 0
		for _, i := range spec.Only {
			if i <= last || i > runCount {
				return Plan{}, fmt.Errorf("only_ordinals must be increasing and within grid")
			}
			last = i
			run := runs[i-1]
			run.Ordinal = len(selected) + 1
			selected = append(selected, run)
		}
		runs = selected
	}
	return Plan{Spec: spec, RunCount: len(runs), Runs: runs}, nil
}
