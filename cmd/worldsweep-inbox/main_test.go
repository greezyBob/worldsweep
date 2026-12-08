package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greezyBob/worldsweep/internal/results"
)

func TestFailedRunReportAfterAPIRecovers(t *testing.T) {
	const runID = "297a275c-4faa-4822-a5bf-e06bb3b0af87"
	const event = `{"type":"run.completed","event_id":"2c7bc285-af31-433c-9c13-1f1f631fb484","resource_id":"` + runID + `","completed_at":"2026-12-08T15:04:05Z"}`
	reads := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		if reads == 1 {
			w.WriteHeader(503)
			return
		}
		if r.URL.Path != "/v1/runs/"+runID {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		fmt.Fprintf(w, `{"id":%q,"status":"failed","error":"timed out","plan":{"runs":[{"seed":7,"parameters":{"precision":"fp32"}}]}}`, runID)
	}))
	defer api.Close()
	dir := t.TempDir()
	handler := inbox(results.Reader{Base: api.URL, Client: api.Client()}, dir)
	for _, status := range []int{502, 204, 204} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("POST", "/completion", strings.NewReader(event)))
		if response.Code != status {
			t.Fatalf("got %d, want %d", response.Code, status)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || reads != 2 {
		t.Fatalf("files=%v reads=%d err=%v", files, reads, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil || !strings.Contains(string(data), "0/1 succeeded") || !strings.Contains(string(data), "timed out") {
		t.Fatalf("report=%s err=%v", data, err)
	}
}
