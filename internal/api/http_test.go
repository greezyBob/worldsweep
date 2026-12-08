package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/greezyBob/worldsweep/internal/api"
)

func TestPreviewExperiment(t *testing.T) {
	example, err := os.ReadFile("../../examples/cifar10-precision.json")
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/experiments/preview", bytes.NewReader(example))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	api.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", response.Code, response.Body)
	}

	type run struct {
		Seed       uint32            `json:"seed"`
		Parameters map[string]string `json:"parameters"`
	}
	var plan struct {
		RunCount int   `json:"run_count"`
		Runs     []run `json:"runs"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	want := []run{
		{7, map[string]string{"precision": "fp32"}},
		{19, map[string]string{"precision": "fp32"}},
		{42, map[string]string{"precision": "fp32"}},
		{7, map[string]string{"precision": "fp16"}},
		{19, map[string]string{"precision": "fp16"}},
		{42, map[string]string{"precision": "fp16"}},
	}
	if plan.RunCount != len(want) || !reflect.DeepEqual(plan.Runs, want) {
		t.Fatalf("expected six FP32 and FP16 runs across the same seeds, got %+v", plan)
	}
}

func TestPreviewExperimentRejectsInvalidInput(t *testing.T) {
	handler := api.Handler()
	for _, tc := range []struct {
		name, body, message string
		status              int
	}{
		{"malformed JSON", `{"name":`, "", http.StatusBadRequest},
		{"unsupported GPU count", `{"name":"compare","workload":"cifar10-resnet","seeds":[7],"gpus_per_run":2,"timeout_seconds":600}`, "gpus_per_run must be 1", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/experiments/preview", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != tc.status {
				t.Fatalf("expected %d, got %d: %s", tc.status, response.Code, response.Body)
			}
			var problem struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
				t.Fatal(err)
			}
			if problem.Error == "" {
				t.Fatal("expected a JSON error message")
			}
			if tc.message != "" && problem.Error != tc.message {
				t.Fatalf("expected error %q, got %q", tc.message, problem.Error)
			}
		})
	}
}
