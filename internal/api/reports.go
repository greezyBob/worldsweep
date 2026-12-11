package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/runstore"
)

func reports(mux *http.ServeMux, s *runstore.Store) {
	const followUp = "GET /v1/sweeps/{id}/followup"
	for _, path := range []string{"GET /v1/sweeps/{id}/report", followUp, "POST /v1/sweeps/{id}/cancel"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			id, err := uuid.Parse(r.PathValue("id"))
			if err != nil {
				writeJSON(w, 400, map[string]string{"error": "invalid sweep ID"})
				return
			}
			if r.Method == "POST" {
				err = s.Cancel(r.Context(), id.String())
			}
			if err == nil {
				report, e := s.Report(r.Context(), id.String())
				err = e
				if err == nil {
					if path == followUp {
						mode := r.URL.Query().Get("mode")
						spec, err := report.FollowUp(mode)
						if err != nil {
							writeJSON(w, 422, map[string]string{"error": err.Error()})
							return
						}
						writeJSON(w, 200, spec)
						return
					}
					writeJSON(w, 200, report)
					return
				}
			}
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, 404, map[string]string{"error": "sweep not found"})
				return
			}
			writeJSON(w, 500, map[string]string{"error": "sweep unavailable"})
		})
	}
}
