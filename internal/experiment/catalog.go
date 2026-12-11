package experiment

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
)

const CPU = "classifier-cpu-v1"
const Smoke = "cifar10-cnn-smoke-v1"

type Workload struct {
	Name    string              `json:"name"`
	Grid    map[string][]string `json:"grid"`
	GPUs    int                 `json:"gpus"`
	MaxRuns int                 `json:"max_runs"`
	Timeout int                 `json:"max_timeout_seconds"`
	Image   string              `json:"image,omitempty"`
	Command []string            `json:"command,omitempty"`
}

var catalog = map[string]Workload{
	CPU:   {CPU, map[string][]string{"features": {"linear", "quadratic", "fourier"}, "learning_rate": {"0.01", "0.05", "0.2", "0.8"}}, 0, 48, 10, "", nil},
	Smoke: {Smoke, map[string][]string{"precision": {"fp32", "fp16"}}, 1, 6, 120, "", nil},
}

func Catalog() []Workload {
	var out []Workload
	for _, k := range slices.Sorted(maps.Keys(catalog)) {
		out = append(out, catalog[k])
	}
	return out
}

// LoadRegistry runs once at startup. Only the operator supplies executable code.
func LoadRegistry(path string) error {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var entries []Workload
	if err = json.Unmarshal(data, &entries); err != nil {
		return err
	}
	ident := regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_-]*$")
	digest := regexp.MustCompile(`^([^\s@]+@)?sha256:[a-f0-9]{64}$`)
	for _, w := range entries {
		if _, exists := catalog[w.Name]; exists || !ident.MatchString(w.Name) || !digest.MatchString(w.Image) || len(w.Command) == 0 || w.Command[0] == "" || w.GPUs != 1 || w.MaxRuns < 1 || w.MaxRuns > maxRuns || w.Timeout < 1 || w.Timeout > 86400 {
			return fmt.Errorf("invalid or duplicate workload %q", w.Name)
		}
		for k, v := range w.Grid {
			if !ident.MatchString(k) || k == "seed" || len(v) == 0 {
				return fmt.Errorf("invalid parameter %q", k)
			}
		}
		catalog[w.Name] = w
	}
	return nil
}

type Estimate struct {
	Extra      int      `json:"max_validation_runs,omitempty"`
	MaxSeconds int      `json:"max_compute_seconds"`
	GPUSeconds int      `json:"gpu_seconds"`
	Cost       *float64 `json:"estimated_max_usd,omitempty"`
}

func (p Plan) Estimate() Estimate {
	extra := 2 * len(p.Spec.Validate)
	seconds := (extra + p.RunCount) * p.Spec.TimeoutSeconds
	e := Estimate{Extra: extra, MaxSeconds: seconds, GPUSeconds: seconds * p.Spec.GPUsPerRun}
	if p.Spec.HourlyUSD > 0 || e.GPUSeconds == 0 {
		cost := float64(e.GPUSeconds) * p.Spec.HourlyUSD / 3600
		e.Cost = &cost
	}
	return e
}

func Review(spec Spec) (Plan, error) {
	p, err := Preview(spec)
	if err != nil {
		return p, err
	}
	s := p.Spec
	w, ok := catalog[s.Workload]
	if !ok {
		return Plan{}, fmt.Errorf("unknown workload %q, see /v1/workloads", s.Workload)
	}
	if s.GPUsPerRun != w.GPUs || p.RunCount > w.MaxRuns || s.TimeoutSeconds > w.Timeout {
		return Plan{}, fmt.Errorf("%s requires %d GPUs, at most %d runs and at most %ds per run", w.Name, w.GPUs, w.MaxRuns, w.Timeout)
	}
	if len(s.Grid) != len(w.Grid) {
		return Plan{}, fmt.Errorf("expected grid keys %s", strings.Join(slices.Sorted(maps.Keys(w.Grid)), ", "))
	}
	for k, values := range w.Grid {
		if len(s.Grid[k]) == 0 {
			return Plan{}, fmt.Errorf("missing parameter %s", k)
		}
		for _, v := range s.Grid[k] {
			if !slices.Contains(values, v) {
				return Plan{}, fmt.Errorf("invalid %s %q, choose from %v", k, v, values)
			}
		}
	}
	if s.MaxParallel < 0 || s.MaxParallel > w.MaxRuns || s.AdmissionSeconds < 0 || s.AdmissionSeconds > 604800 || s.Workload == CPU && (s.MaxParallel > 1 || s.AdmissionSeconds > 0) {
		return Plan{}, fmt.Errorf("invalid parallelism or admission timeout for workload")
	}
	if s.Parent != "" {
		if _, err := uuid.Parse(s.Parent); err != nil {
			return Plan{}, fmt.Errorf("invalid parent sweep ID")
		}
	}
	if s.Objective != "" && s.Objective != "accuracy" && s.Objective != "throughput" {
		return Plan{}, fmt.Errorf("objective must be accuracy or throughput")
	}
	if s.MinAccuracy < 0 || s.MinAccuracy > 1 || s.HourlyUSD < 0 || s.HourlyUSD > 1e6 || s.MaxUSD < 0 || s.BudgetSeconds < 0 {
		return Plan{}, fmt.Errorf("invalid accuracy threshold, rate or budget")
	}
	if s.Strategy != "" && s.Strategy != "grid" && !(s.Strategy == "adaptive" && s.Workload == CPU && len(s.Seeds) >= 3 && s.Objective != "throughput") {
		return Plan{}, fmt.Errorf("adaptive requires CPU accuracy and at least three seeds")
	}
	if len(s.Validate) > 0 {
		if s.Workload != CPU || len(s.Only) > 0 || p.RunCount < 2*len(s.Seeds) || len(s.Validate) != len(s.Seeds) || s.BudgetSeconds == 0 {
			return Plan{}, fmt.Errorf("automatic validation needs a full CPU grid with at least two configurations, a compute budget and one fresh validation seed per seed")
		}
		seen := slices.Clone(s.Seeds)
		for _, v := range s.Validate {
			if slices.Contains(seen, v) {
				return Plan{}, fmt.Errorf("duplicate validation seed %d", v)
			}
			seen = append(seen, v)
		}
	}
	e := p.Estimate()
	if s.BudgetSeconds > 0 && e.MaxSeconds > s.BudgetSeconds {
		return Plan{}, fmt.Errorf("plan requires up to %d compute seconds, over budget", e.MaxSeconds)
	}
	if s.MaxUSD > 0 && (e.Cost == nil || *e.Cost > s.MaxUSD) {
		return Plan{}, fmt.Errorf("provide a GPU hourly rate and sufficient dollar budget")
	}
	if w.Image != "" {
		data, err := json.Marshal(w)
		if err != nil {
			return Plan{}, err
		}
		revision := fmt.Sprintf("%x", sha256.Sum256(data))
		if s.Revision != "" && s.Revision != revision {
			return Plan{}, fmt.Errorf("workload definition changed, review a new plan")
		}
		p.Spec.Revision = revision
	} else if s.Revision != "" {
		return Plan{}, fmt.Errorf("unexpected workload revision")
	}
	p.Image = w.Image
	p.Command = w.Command
	return p, nil
}

// Custom images have dedicated workers. Never send the default trainer to them.
func CustomImage(image string) bool {
	for _, w := range catalog {
		if w.Image != "" && w.Image == image {
			return true
		}
	}
	return false
}
