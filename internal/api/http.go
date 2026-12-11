package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

func Handler() http.Handler {
	return WithRuns(nil)
}

func WithRuns(store *runstore.Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("POST /v1/experiments/preview", otelhttp.NewHandler(http.HandlerFunc(preview), "POST /v1/experiments/preview"))
	mux.HandleFunc("GET /v1/workloads", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, experiment.Catalog()) })
	if store != nil {
		registerRuns(mux, store)
		dashboard(mux)
		reports(mux, store)
	}
	return http.NewCrossOriginProtection().Handler(mux)
}

func preview(w http.ResponseWriter, r *http.Request) {
	spec, ok := readSpec(w, r)
	if !ok {
		return
	}
	plan, err := experiment.Review(spec)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		experiment.Plan
		Estimate experiment.Estimate `json:"estimate"`
	}{plan, plan.Estimate()})
}

func readSpec(w http.ResponseWriter, r *http.Request) (experiment.Spec, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	var spec experiment.Spec
	if err := decoder.Decode(&spec); err != nil {
		writeDecodeError(w, err)
		return experiment.Spec{}, false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = errors.New("expected a single JSON object")
		}
		writeDecodeError(w, err)
		return experiment.Spec{}, false
	}

	return spec, true
}

func writeDecodeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		status = http.StatusRequestEntityTooLarge
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
