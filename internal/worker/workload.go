package worker

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"

	"github.com/greezyBob/worldsweep/internal/runstore"
)

func workloadCommand(record runstore.Record) []string {
	run := record.Plan.Runs[0]
	if len(record.Plan.Command) > 0 {
		args := append(slices.Clone(record.Plan.Command), "--seed", strconv.FormatUint(uint64(run.Seed), 10))
		for _, k := range slices.Sorted(maps.Keys(run.Parameters)) {
			args = append(args, "--"+k+"="+run.Parameters[k])
		}
		return args
	}
	args := []string{"python", "/smoke/train.py", "--seed", strconv.FormatUint(uint64(run.Seed), 10)}
	if run.Parameters["precision"] == "fp16" {
		args = append(args, "--precision", "fp16")
	}
	return args
}

func validWorkloadResult(output []byte, custom bool) bool {
	var result struct {
		Seconds    float64  `json:"training_seconds"`
		Accuracy   *float64 `json:"validation_accuracy"`
		Throughput float64  `json:"training_images_per_second"`
		Peak       int64    `json:"peak_allocated_gpu_bytes"`
		Artifacts  struct {
			Predictions []int `json:"validation_predictions"`
		} `json:"artifacts"`
	}
	return len(output) <= 1<<20 && json.Unmarshal(output, &result) == nil && result.Accuracy != nil && *result.Accuracy >= 0 && *result.Accuracy <= 1 &&
		result.Seconds >= 0 && result.Seconds <= 86400 && result.Throughput > 0 && result.Throughput < 1e20 && (custom || (result.Peak > 0 && len(result.Artifacts.Predictions) == 256))
}
