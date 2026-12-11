package api_test

import (
	"github.com/greezyBob/worldsweep/internal/api"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardAssets(t *testing.T) {
	h := api.WithRuns(&runstore.Store{})
	for path, kind := range map[string]string{"/": "text/html", "/orbit.jpg": "image/jpeg", "/style.css": "text/css", "/compute.css": "text/css", "/compute.js": "text/javascript", "/app.js": "text/javascript", "/icons/parallax.svg": "image/svg+xml", "/icons/branches.svg": "image/svg+xml", "/icons/superposition.svg": "image/svg+xml", "/icons/horizon.svg": "image/svg+xml"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), kind) || w.Body.Len() == 0 {
			t.Errorf("%s: got %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
}
