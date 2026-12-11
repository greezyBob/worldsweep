package results

import "time"

type SweepHistory struct {
	Sweeps []SweepEntry `json:"sweeps"`
}

type SweepEntry struct {
	Cancelled   int       `json:"cancelled"`
	Pruned      int       `json:"pruned"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	SubmittedAt time.Time `json:"submitted_at"`
	Queued      int       `json:"queued"`
	Running     int       `json:"running"`
	Succeeded   int       `json:"succeeded"`
	Failed      int       `json:"failed"`
}
