package worker

import (
	"encoding/json"
	"strconv"

	"github.com/greezyBob/worldsweep/internal/runstore"
)

func workloadCommand(record runstore.Record) []string {
	run := record.Plan.Runs[0]
	args := []string{"python", "/smoke/train.py", "--seed", strconv.FormatUint(uint64(run.Seed), 10)}
	if run.Parameters["precision"] == "fp16" {
		args = append(args, "--precision", "fp16")
	}
	return args
}

func validWorkloadResult(output []byte) bool {
	var result struct {
		Accuracy   *float64 `json:"validation_accuracy"`
		Throughput float64  `json:"training_images_per_second"`
		Peak       int64    `json:"peak_allocated_gpu_bytes"`
		Artifacts  struct {
			Predictions []int `json:"validation_predictions"`
		} `json:"artifacts"`
	}
	return json.Unmarshal(output, &result) == nil && result.Accuracy != nil && *result.Accuracy >= 0 && *result.Accuracy <= 1 &&
		result.Throughput > 0 && result.Peak > 0 && len(result.Artifacts.Predictions) == 256
}
