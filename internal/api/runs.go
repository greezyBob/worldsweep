package api

import (
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"github.com/greezyBob/worldsweep/internal/submission"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

func registerRuns(mux *http.ServeMux, store *runstore.Store) {
	const listRoute = "GET /v1/sweeps"
	mux.Handle(listRoute, otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := 10
		if values, ok := r.URL.Query()["limit"]; ok {
			var err error
			limit, err = strconv.Atoi(values[0])
			if err != nil || len(values) != 1 || limit < 1 || limit > 50 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be one integer between 1 and 50"})
				return
			}
		}
		history, err := store.ListSweeps(r.Context(), limit)
		if err != nil {
			slog.ErrorContext(r.Context(), "list sweeps failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "run store unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, history)
	}), listRoute))
	for _, resource := range []string{"runs", "sweeps"} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := uuid.Parse(r.PathValue("id"))
			if err != nil {
				writeJSON(w, 400, map[string]string{"error": "expected a UUID run ID"})
				return
			}
			var record any
			status := http.StatusOK
			if r.Method == http.MethodPut {
				spec, ok := readSpec(w, r)
				if !ok {
					return
				}
				var created bool
				if resource == "sweeps" {
					record, created, err = submission.SubmitSweep(r.Context(), store, id, spec)
				} else {
					record, created, err = submission.SubmitRun(r.Context(), store, id, spec)
				}
				if created {
					status = http.StatusCreated
					w.Header().Set("Location", "/v1/"+resource+"/"+id.String())
				}
			} else if resource == "sweeps" {
				record, err = store.GetSweep(r.Context(), id.String())
			} else {
				record, err = store.Get(r.Context(), id.String())
			}
			var invalid *submission.InvalidSpec
			switch {
			case errors.As(err, &invalid):
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": invalid.Error()})
			case errors.Is(err, sql.ErrNoRows):
				writeJSON(w, 404, map[string]string{"error": "run not found"})
			case errors.Is(err, runstore.ErrConflict):
				writeJSON(w, 409, map[string]string{"error": err.Error()})
			case err != nil:
				slog.ErrorContext(r.Context(), "run store request failed", "run_id", id.String(), "error", err)
				writeJSON(w, 500, map[string]string{"error": "run store unavailable"})
			default:
				writeJSON(w, status, record)
			}
		})
		for _, route := range []string{"PUT /v1/" + resource + "/{id}", "GET /v1/" + resource + "/{id}"} {
			mux.Handle(route, otelhttp.NewHandler(handler, route))
		}
	}
}
