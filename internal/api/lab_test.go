package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/api"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/results"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"github.com/greezyBob/worldsweep/internal/worker"
)

func request(t *testing.T, h http.Handler, method, path string, in any, status int, out any) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(body)))
	if w.Code != status {
		t.Fatalf("%s %s got %d: %s", method, path, w.Code, w.Body)
	}
	if out != nil {
		if err = json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}
func cpuExample(t *testing.T) experiment.Spec {
	t.Helper()
	b, err := os.ReadFile("../../examples/cpu.json")
	if err != nil {
		t.Fatal(err)
	}
	var s experiment.Spec
	if err = json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestApprovalIncludesBothRounds(t *testing.T) {
	h := api.Handler()
	spec := cpuExample(t)
	var p struct {
		Estimate experiment.Estimate `json:"estimate"`
	}
	request(t, h, "POST", "/v1/experiments/preview", spec, 200, &p)
	if p.Estimate.Extra != 8 || p.Estimate.MaxSeconds != 96 || p.Estimate.GPUSeconds != 0 {
		t.Fatal(p)
	}
	spec.BudgetSeconds--
	request(t, h, "POST", "/v1/experiments/preview", spec, 422, nil)
	spec.BudgetSeconds++
	spec.Validate[0] = spec.Seeds[0]
	request(t, h, "POST", "/v1/experiments/preview", spec, 422, nil)
	spec = experiment.Spec{Name: "gpu", Workload: experiment.Smoke, Grid: map[string][]string{"precision": {"fp32"}}, Seeds: []uint32{7}, GPUsPerRun: 1, TimeoutSeconds: 120, HourlyUSD: 3, MaxUSD: 0.09}
	request(t, h, "POST", "/v1/experiments/preview", spec, 422, nil)
	spec.MaxUSD = 0.1
	request(t, h, "POST", "/v1/experiments/preview", spec, 200, nil)
}

func TestCPULab(t *testing.T) {
	url := os.Getenv("WORLDSWEEP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable Postgres")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, err := runstore.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := api.WithRuns(s)
	request(t, h, "GET", "/", nil, 200, nil)
	spec := cpuExample(t)
	path := "/v1/sweeps/" + uuid.NewString()
	spec.BudgetSeconds--
	request(t, h, "PUT", path, spec, 422, nil)
	spec.BudgetSeconds++
	request(t, h, "PUT", path, spec, 201, nil)
	request(t, h, "PUT", path, spec, 200, nil)
	done := make(chan struct{})
	go func() { defer close(done); worker.RunCPU(ctx, s) }()
	defer func() { cancel(); <-done }()
	wait := func(path string) results.Summary {
		for {
			var r results.Summary
			request(t, h, "GET", path+"/report", nil, 200, &r)
			if r.Report.Complete {
				return r
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out: %+v", r.Report)
			case <-time.After(120 * time.Millisecond):
			}
		}
	}
	r := wait(path)
	if r.ValidationID == "" || r.Report.Best < 0 || len(r.Runs) != 24 {
		t.Fatalf("unexpected report: %+v", r)
	}
	pruned := 0
	for _, row := range r.Runs {
		if row.Status == "pruned" {
			pruned++
		}
	}
	if pruned == 0 || r.Report.Groups[0].Pairs != 4 {
		t.Fatal(r.Report)
	}
	validation := wait("/v1/sweeps/" + r.ValidationID)
	if validation.Spec.Parent != r.ID || validation.ValidationID != "" || len(validation.Runs) != 8 || validation.Runs[0].Seed != 101 || validation.Report.Best != 1 {
		t.Fatal(validation)
	}
	var record runstore.Record
	request(t, h, "GET", "/v1/runs/"+validation.Runs[0].ID, nil, 200, &record)
	if len(record.Curve) == 0 || !bytes.Contains(record.Result, []byte("weights")) || record.Finished == nil {
		t.Fatal(record)
	}
}

func TestCancelAndRetry(t *testing.T) {
	h := submissionHandler(t)
	spec := cpuExample(t)
	path := "/v1/sweeps/" + uuid.NewString()
	request(t, h, "PUT", path, spec, 201, nil)
	var r results.Summary
	for range 2 {
		request(t, h, "POST", path+"/cancel", nil, 200, &r)
	}
	if !r.Report.Complete || r.ValidationID != "" || r.Runs[0].Status != "cancelled" {
		t.Fatal(r)
	}
	var retry experiment.Spec
	request(t, h, "GET", path+"/followup?mode=retry", nil, 200, &retry)
	if len(retry.Only) != 24 || retry.Parent != r.ID || len(retry.Validate) != 0 {
		t.Fatal(retry)
	}
	request(t, h, "POST", "/v1/experiments/preview", retry, 200, nil)
}

func TestRegisteredWorkloadApproval(t *testing.T) {
	h := submissionHandler(t)
	name := "trainer-" + uuid.NewString()
	image := "example.org/ml/trainer@sha256:" + strings.Repeat("b", 64)
	grid := map[string][]string{"batch": {"32", "64"}}
	registry := []experiment.Workload{{Name: name, Image: image, Command: []string{"python", "train.py"}, GPUs: 1, Timeout: 30, MaxRuns: 4, Grid: grid}}
	path := t.TempDir() + "/registry.json"
	data, err := json.Marshal(registry)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = experiment.LoadRegistry(path); err != nil {
		t.Fatal(err)
	}
	spec := experiment.Spec{Name: "training", Workload: name, Seeds: []uint32{7}, Grid: grid, GPUsPerRun: 1, TimeoutSeconds: 20}
	var p experiment.Plan
	request(t, h, "POST", "/v1/experiments/preview", spec, 200, &p)
	if p.Image != image || p.Spec.Revision == "" || p.RunCount != 2 {
		t.Fatal(p)
	}
	sweep := "/v1/sweeps/" + uuid.NewString()
	request(t, h, "PUT", sweep, spec, 422, nil)
	spec.Revision = "changed"
	request(t, h, "PUT", sweep, spec, 422, nil)
	var saved runstore.Sweep
	request(t, h, "PUT", sweep, p.Spec, 201, &saved)
	var record runstore.Record
	request(t, h, "GET", "/v1/runs/"+saved.RunIDs[1], nil, 200, &record)
	if record.Plan.Image != image || record.Plan.Runs[0].Parameters["batch"] != "64" {
		t.Fatal(record)
	}
}
