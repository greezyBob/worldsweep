// worldsweep-mcp exposes the Worldsweep HTTP API to local MCP clients over stdio.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/results"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	base := os.Getenv("WORLDSWEEP_API_URL")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		fmt.Fprintln(os.Stderr, "WORLDSWEEP_API_URL must be an absolute HTTP(S) base URL")
		os.Exit(2)
	}
	api := apiClient{strings.TrimRight(base, "/"), &http.Client{Timeout: 10 * time.Second}}
	if err := newServer(api).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type apiClient struct {
	base string
	http *http.Client
}

func (a apiClient) request(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("contact Worldsweep API: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var problem struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&problem)
		return fmt.Errorf("Worldsweep API: %s: %s", resp.Status, problem.Error)
	}
	return json.NewDecoder(resp.Body).Decode(output)
}

type previewInput struct {
	Spec experiment.Spec `json:"spec" jsonschema:"Experiment spec. For a local smoke sweep use workload cifar10-cnn-smoke-v1, grid precision fp32 and/or fp16, explicit seeds, one GPU per run, and a timeout up to 120 seconds."`
}

type reviewedSweep struct {
	SweepID     string          `json:"sweep_id"`
	Fingerprint string          `json:"fingerprint"`
	Spec        experiment.Spec `json:"spec"`
}

type previewOutput struct {
	Estimate experiment.Estimate `json:"estimate"`
	Image    string              `json:"image,omitempty"`
	Command  []string            `json:"command,omitempty"`

	Submission reviewedSweep    `json:"submission"`
	RunCount   int              `json:"run_count"`
	Runs       []experiment.Run `json:"runs"`
}

func fingerprint(id string, spec experiment.Spec) (string, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte(id+"\n"), data...))), nil
}

type sweepIDs struct {
	ID     string   `json:"id"`
	RunIDs []string `json:"run_ids"`
}

func newServer(a apiClient) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "worldsweep", Version: "1.0.0"}, &mcp.ServerOptions{Instructions: "Preview first and show the user the exact plan. Only call submit_sweep after the user approves that preview. Reuse the submission object for retries. Jobs run asynchronously."})
	mcp.AddTool(s, &mcp.Tool{Name: "preview_sweep", Description: "Expand a structured experiment spec without queuing jobs. Return the reviewed submission object and ordered runs.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, a.preview)
	mcp.AddTool(s, &mcp.Tool{Name: "submit_sweep", Description: "Queue the exact submission object from an approved preview. Retrying with that same object returns the same IDs."}, a.submit)
	mcp.AddTool(s, &mcp.Tool{Name: "get_sweep", Description: "Read the experiment report, paired comparisons, recommendation, status, metrics and failures.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, a.get)
	mcp.AddTool(s, &mcp.Tool{Name: "list_sweeps", Description: "Find recent sweeps on this instance, newest first. Returns names, IDs, submission times and run status counts. Use get_sweep for metrics.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, a.list)
	addResearchTools(s, a)
	return s
}

type listInput struct {
	Limit *int `json:"limit,omitempty" jsonschema:"Number of sweeps to return (1 to 50; default 10)."`
}

func (a apiClient) list(ctx context.Context, _ *mcp.CallToolRequest, in listInput) (*mcp.CallToolResult, results.SweepHistory, error) {
	path := "/v1/sweeps"
	if in.Limit != nil {
		path += "?limit=" + strconv.Itoa(*in.Limit)
	}
	var out results.SweepHistory
	err := a.request(ctx, "GET", path, nil, &out)
	return nil, out, err
}

func (a apiClient) preview(ctx context.Context, _ *mcp.CallToolRequest, in previewInput) (*mcp.CallToolResult, previewOutput, error) {
	var plan experiment.Plan
	if err := a.request(ctx, "POST", "/v1/experiments/preview", in.Spec, &plan); err != nil {
		return nil, previewOutput{}, err
	}
	id := uuid.NewString()
	hash, err := fingerprint(id, plan.Spec)
	return nil, previewOutput{plan.Estimate(), plan.Image, plan.Command, reviewedSweep{id, hash, plan.Spec}, plan.RunCount, plan.Runs}, err
}

func (a apiClient) submit(ctx context.Context, _ *mcp.CallToolRequest, in reviewedSweep) (*mcp.CallToolResult, sweepIDs, error) {
	var result sweepIDs
	id, err := uuid.Parse(in.SweepID)
	if err != nil {
		return nil, result, fmt.Errorf("invalid sweep_id: %w", err)
	}
	hash, err := fingerprint(id.String(), in.Spec)
	if err != nil {
		return nil, result, err
	}
	if hash != in.Fingerprint {
		return nil, result, fmt.Errorf("submission differs from preview; preview the changed spec and ask for approval again")
	}
	err = a.request(ctx, "PUT", "/v1/sweeps/"+id.String(), in.Spec, &result)
	return nil, result, err
}

type lookup struct {
	SweepID string `json:"sweep_id"`
}

func (a apiClient) get(ctx context.Context, _ *mcp.CallToolRequest, in lookup) (*mcp.CallToolResult, results.Summary, error) {
	id, err := uuid.Parse(in.SweepID)
	if err != nil {
		return nil, results.Summary{}, fmt.Errorf("invalid sweep_id: %w", err)
	}
	reader := results.Reader{Base: a.base, Client: a.http}
	out, err := reader.Sweep(ctx, id.String())
	return nil, out, err
}
