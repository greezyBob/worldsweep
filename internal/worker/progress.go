package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/greezyBob/worldsweep/internal/runstore"
)

// Progress is optional. Keep a small rolling snapshot so chat and dashboard
// clients never have to download or parse the full container log.
func captureProgress(ctx context.Context, store *runstore.Store, id string, data []byte) {
	if len(data) > 16384 {
		data = data[len(data)-16384:]
	}
	var points []Point
	var logs []string
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || len(line) > 2048 {
			continue
		}
		var p Point
		if json.Unmarshal(line, &p) == nil && p.Epoch > 0 && p.Accuracy >= 0 && p.Accuracy <= 1 {
			points = append(points, p)
		} else if !json.Valid(line) {
			logs = append(logs, strings.ToValidUTF8(strings.ReplaceAll(string(line), "\x00", ""), "?"))
		}
	}
	if len(points) > 0 || len(logs) > 0 {
		store.SaveOutput(ctx, id, points, strings.Join(logs, "\n"))
	}
}
