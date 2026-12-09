// Package results reads compact result rows from the public Worldsweep API.
package results

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/greezyBob/worldsweep/internal/experiment"
)

type Metrics struct {
	Accuracy   float64 `json:"validation_accuracy"`
	Throughput float64 `json:"training_images_per_second"`
	PeakBytes  int64   `json:"peak_allocated_gpu_bytes"`
}

type ClusterStatus struct {
	Namespace string `json:"namespace"`
	Queue     string `json:"queue"`
	Job       string `json:"job"`
	Phase     string `json:"phase,omitempty"`
}

type Row struct {
	ID         string            `json:"id"`
	Seed       uint32            `json:"seed"`
	Parameters map[string]string `json:"parameters"`
	Status     string            `json:"status"`
	Metrics    *Metrics          `json:"metrics,omitempty"`
	Error      string            `json:"error,omitempty"`
	Cluster    *ClusterStatus    `json:"cluster,omitempty"`
}

type Summary struct {
	ID   string `json:"id"`
	Runs []Row  `json:"runs"`
}

type Reader struct {
	Base   string
	Client *http.Client
}

func (r Reader) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", r.Base+path, nil)
	if err != nil {
		return err
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Worldsweep API: %s: %s", resp.Status, path)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (r Reader) Run(ctx context.Context, id string) (Row, error) {
	var run struct {
		ID      string          `json:"id"`
		Status  string          `json:"status"`
		Error   string          `json:"error"`
		Plan    experiment.Plan `json:"plan"`
		Result  *Metrics        `json:"result"`
		Cluster *ClusterStatus  `json:"cluster"`
	}
	err := r.get(ctx, "/v1/runs/"+url.PathEscape(id), &run)
	if err != nil {
		return Row{}, err
	}
	if len(run.Plan.Runs) != 1 {
		return Row{}, fmt.Errorf("expected one run in plan %s", id)
	}
	spec := run.Plan.Runs[0]
	return Row{
		ID: run.ID, Seed: spec.Seed, Parameters: spec.Parameters, Status: run.Status,
		Metrics: run.Result, Error: run.Error, Cluster: run.Cluster,
	}, nil
}

func (r Reader) Sweep(ctx context.Context, id string) (Summary, error) {
	var sweep struct {
		RunIDs []string `json:"run_ids"`
	}
	if err := r.get(ctx, "/v1/sweeps/"+url.PathEscape(id), &sweep); err != nil {
		return Summary{}, err
	}
	out := Summary{ID: id}
	for _, runID := range sweep.RunIDs {
		row, err := r.Run(ctx, runID)
		if err != nil {
			return Summary{}, err
		}
		out.Runs = append(out.Runs, row)
	}
	return out, nil
}
