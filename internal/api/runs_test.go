package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/api"
	"github.com/greezyBob/worldsweep/internal/runstore"
)

func submissionHandler(t *testing.T) http.Handler {
	t.Helper()
	url := os.Getenv("WORLDSWEEP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set WORLDSWEEP_TEST_DATABASE_URL to a disposable Postgres database")
	}
	store, err := runstore.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return api.WithRuns(store)
}

func TestRunSubmission(t *testing.T) {
	handler := submissionHandler(t)
	path := "/v1/runs/" + uuid.NewString()
	request := func(method string, body []byte, status int) []byte {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, path, bytes.NewReader(body)))
		if response.Code != status {
			t.Fatalf("%s: got %d: %s, want %d", method, response.Code, response.Body, status)
		}
		return response.Body.Bytes()
	}
	smoke, err := os.ReadFile("../../examples/cifar10-smoke.json")
	if err != nil {
		t.Fatal(err)
	}
	request("PUT", bytes.Replace(smoke, []byte("[7]"), []byte("[7,19]"), 1), 422)
	request("GET", nil, 404)
	created := request("PUT", smoke, 201)
	var record runstore.Record
	if err := json.Unmarshal(created, &record); err != nil {
		t.Fatal(err)
	}
	if record.Status != "queued" || "/v1/runs/"+record.ID != path || record.Plan.RunCount != 1 || record.Plan.Runs[0].Seed != 7 {
		t.Fatalf("unexpected submission: %s", created)
	}
	if !bytes.Equal(created, request("PUT", smoke, 200)) {
		t.Fatal("retry changed the run")
	}
	request("PUT", bytes.Replace(smoke, []byte("[7]"), []byte("[19]"), 1), 409)
	if !bytes.Equal(created, request("GET", nil, 200)) {
		t.Fatal("stored run differs from approved submission")
	}
}

func TestSweepSubmission(t *testing.T) {
	handler := submissionHandler(t)
	path := "/v1/sweeps/" + uuid.NewString()
	spec, err := os.ReadFile("../../examples/cifar10-smoke-sweep.json")
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, body []byte, status int) []byte {
		t.Helper()
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(method, path, bytes.NewReader(body)))
		if res.Code != status {
			t.Fatalf("%s %s: got %d: %s", method, path, res.Code, res.Body)
		}
		return res.Body.Bytes()
	}
	request("PUT", path, bytes.Replace(spec, []byte("19, 42"), []byte("19, 42, 55"), 1), 422)
	request("GET", path, nil, 404)
	body := request("PUT", path, spec, 201)
	request("PUT", path, bytes.Replace(spec, []byte("comparison"), []byte("changed"), 1), 409)
	if !bytes.Equal(body, request("PUT", path, spec, 200)) || !bytes.Equal(body, request("GET", path, nil, 200)) {
		t.Fatal("sweep changed on retry")
	}
	var sweep runstore.Sweep
	if err := json.Unmarshal(body, &sweep); err != nil {
		t.Fatal(err)
	}
	if len(sweep.RunIDs) != 6 {
		t.Fatalf("expected six run IDs: %v", sweep.RunIDs)
	}
	for i, id := range sweep.RunIDs {
		var rec runstore.Record
		if err := json.Unmarshal(request("GET", "/v1/runs/"+id, nil, 200), &rec); err != nil {
			t.Fatal(err)
		}
		run := rec.Plan.Runs[0]
		if rec.Plan.RunCount != 1 || rec.Status != "queued" || run.Seed != []uint32{7, 19, 42}[i%3] || run.Parameters["precision"] != []string{"fp32", "fp16"}[i/3] {
			t.Fatalf("unexpected child %d: %+v", i, rec)
		}
	}
}
