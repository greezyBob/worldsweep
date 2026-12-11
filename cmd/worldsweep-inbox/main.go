// worldsweep-inbox receives completion webhooks and publishes local text reports.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/greezyBob/worldsweep/internal/results"
)

type completion struct {
	ID          uuid.UUID `json:"event_id"`
	Type        string    `json:"type"`
	ResourceID  uuid.UUID `json:"resource_id"`
	CompletedAt time.Time `json:"completed_at"`
}

func inbox(reader results.Reader, dir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /completion", func(w http.ResponseWriter, r *http.Request) {
		var event completion
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&event); err != nil || event.ID == uuid.Nil || event.ResourceID == uuid.Nil || (event.Type != "run.completed" && event.Type != "sweep.completed") {
			http.Error(w, "invalid completion event", 400)
			return
		}
		path := filepath.Join(dir, event.ID.String()+".txt")
		if _, err := os.Stat(path); err == nil {
			w.WriteHeader(204)
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			http.Error(w, "inbox unavailable", 500)
			return
		}
		id := event.ResourceID.String()
		var rows []results.Row
		var analysis results.Report
		var err error
		if event.Type == "sweep.completed" {
			var sweep results.Summary
			sweep, err = reader.Sweep(r.Context(), id)
			rows = sweep.Runs
			analysis = sweep.Report
		} else {
			var row results.Row
			row, err = reader.Run(r.Context(), id)
			rows = []results.Row{row}
		}
		if err != nil {
			log.Printf("read %s: %v", id, err)
			http.Error(w, "results unavailable", 502)
			return
		}
		succeeded := 0
		for _, row := range rows {
			if row.Status == "succeeded" {
				succeeded++
			}
		}
		var report bytes.Buffer
		fmt.Fprintf(&report, "%s %s: %d/%d succeeded at %s\n", event.Type, id, succeeded, len(rows), event.CompletedAt.UTC().Format(time.RFC3339))
		if analysis.Complete {
			fmt.Fprintln(&report, analysis.Recommendation)
			fmt.Fprintln(&report, analysis.Next)
		}
		for _, row := range rows {
			fmt.Fprintf(&report, "\n%s  seed=%d  %v  %s", row.ID, row.Seed, row.Parameters, row.Status)
			if m := row.Metrics; m != nil {
				fmt.Fprintf(&report, "  validation accuracy %.2f%%  %.0f samples/s", 100*m.Accuracy, m.Throughput)
				if m.PeakBytes > 0 {
					fmt.Fprintf(&report, "  peak allocated %.1f MiB", float64(m.PeakBytes)/(1<<20))
				}
			}
			if row.Error != "" {
				fmt.Fprintf(&report, "  %s", row.Error)
			}
			report.WriteByte('\n')
		}
		if err := publish(path, report.Bytes()); err != nil {
			log.Printf("publish %s: %v", path, err)
			http.Error(w, "inbox unavailable", 500)
			return
		}
		log.Printf("%s", report.Bytes())
		w.WriteHeader(204)
	})
	return mux
}

func publish(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	// Publish the complete file only if this event hasn't won a concurrent retry.
	err = os.Link(tmp.Name(), path)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8081", "local webhook listener")
	base := flag.String("api", "http://127.0.0.1:8080", "Worldsweep API base URL")
	dir := flag.String("dir", ".worldsweep/inbox", "completion report directory")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0700); err != nil {
		log.Fatal(err)
	}
	reader := results.Reader{Base: strings.TrimRight(*base, "/"), Client: &http.Client{Timeout: 5 * time.Second}}
	server := http.Server{Addr: *addr, Handler: inbox(reader, *dir), ReadTimeout: 10 * time.Second, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(server.ListenAndServe())
}
