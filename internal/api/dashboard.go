package api

import (
	"embed"
	"net/http"
)

//go:embed web/*
var assets embed.FS

func dashboard(mux *http.ServeMux) {
	for _, file := range []string{"index.html", "app.js", "compute.js", "compute.css", "style.css", "orbit.jpg", "icons/parallax.svg", "icons/branches.svg", "icons/superposition.svg", "icons/horizon.svg"} {
		path := "/" + file
		if file == "index.html" {
			path = "/{$}"
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
			http.ServeFileFS(w, r, assets, "web/"+file)
		})
	}
}
