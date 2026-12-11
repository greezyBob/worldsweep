package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/greezyBob/worldsweep/internal/api"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/results"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReviewedSweepThroughMCP(t *testing.T) {
	dsn := os.Getenv("WORLDSWEEP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires disposable Postgres")
	}
	ctx := t.Context()
	store, err := runstore.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	httpServer := httptest.NewServer(api.WithRuns(store))
	defer httpServer.Close()
	server := newServer(apiClient{httpServer.URL, httpServer.Client()})
	st, ct := mcp.NewInMemoryTransports()
	session, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name string, in, out any, expectError string) {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: in})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			if text, ok := res.Content[0].(*mcp.TextContent); ok && expectError != "" && strings.Contains(text.Text, expectError) {
				return
			}
			t.Fatalf("%s: unexpected error: %+v", name, res.Content)
		}
		if expectError != "" {
			t.Fatalf("%s: expected error %q", name, expectError)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	spec := experiment.Spec{Name: " test ", Workload: "cifar10-cnn-smoke-v1", Seeds: []uint32{7}, Grid: map[string][]string{"precision": {"fp32", "fp16"}}, GPUsPerRun: 1, TimeoutSeconds: 120}
	var p previewOutput
	call("preview_sweep", previewInput{spec}, &p, "")
	if p.Submission.Spec.Name != "test" || p.RunCount != 2 {
		t.Fatalf("unexpected preview: %+v", p)
	}
	changed := p.Submission
	changed.Spec.Seeds = []uint32{19}
	call("submit_sweep", changed, nil, "differs from preview")
	call("get_sweep", lookup{p.Submission.SweepID}, nil, "404")
	var first, retry sweepIDs
	call("submit_sweep", p.Submission, &first, "")
	call("submit_sweep", p.Submission, &retry, "")
	if len(first.RunIDs) != 2 || first.ID != p.Submission.SweepID || !reflect.DeepEqual(first, retry) {
		t.Fatalf("unexpected submission: %+v, retry: %+v", first, retry)
	}
	var result results.Summary
	var history results.SweepHistory
	call("list_sweeps", listInput{}, &history, "")
	found := false
	for i, entry := range history.Sweeps {
		if i > 0 && entry.SubmittedAt.After(history.Sweeps[i-1].SubmittedAt) {
			t.Fatal("history is not newest first")
		}
		if entry.ID == first.ID {
			found = true
			if entry.Name != "test" || entry.SubmittedAt.IsZero() || entry.Queued != 2 || entry.Running+entry.Succeeded+entry.Failed != 0 {
				t.Fatalf("unexpected history: %+v", entry)
			}
			call("get_sweep", lookup{entry.ID}, &result, "")
		}
	}
	if !found {
		t.Fatal("submitted sweep missing from history")
	}
	limit := 1
	call("list_sweeps", listInput{Limit: &limit}, &history, "")
	if len(history.Sweeps) != 1 {
		t.Fatal("limit did not restrict history")
	}
	limit = 51
	call("list_sweeps", listInput{Limit: &limit}, nil, "400")
	if len(result.Runs) != 2 {
		t.Fatal(result)
	}
	for i, r := range result.Runs {
		if r.Status != "queued" || r.ID != first.RunIDs[i] || r.Seed != 7 || r.Parameters["precision"] != spec.Grid["precision"][i] || r.Metrics != nil {
			t.Fatalf("unexpected row: %+v", r)
		}
	}

	var catalog catalogOutput
	call("list_workloads", struct{}{}, &catalog, "")
	if len(catalog.Workloads) < 2 {
		t.Fatal(catalog)
	}
	var run details
	call("get_training_metrics", runLookup{first.RunIDs[0]}, &run, "")
	if run.Status != "queued" {
		t.Fatal(run)
	}
	call("cancel_sweep", lookup{first.ID}, &result, "")
	if !result.Report.Complete || result.Runs[0].Status != "cancelled" {
		t.Fatal(result)
	}
	var next previewOutput
	call("retry_failed_runs", lookup{first.ID}, &next, "")
	if next.Submission.Spec.Parent != first.ID || next.RunCount != 2 {
		t.Fatal(next)
	}
	call("get_sweep", lookup{next.Submission.SweepID}, nil, "404")
}
