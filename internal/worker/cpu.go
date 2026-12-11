package worker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"math/rand/v2"
	"runtime"
	"strconv"
	"time"

	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
)

// RunCPU shares the API's store, never launches external programs, and sleeps
// between jobs to keep interactive machines responsive.
func RunCPU(ctx context.Context, s *runstore.Store) {
	for ctx.Err() == nil {
		err := s.WithSlot(ctx, experiment.CPU, func(r runstore.Record) (json.RawMessage, string, error) {
			if r.Cancel {
				return nil, "cancelled", nil
			}
			work, stop := context.WithTimeout(ctx, time.Duration(r.Plan.Spec.TimeoutSeconds)*time.Second)
			defer stop()
			data, err := train(work, r.Plan.Runs[0], func(curve []Point) error { return s.Progress(work, r.ID, curve) })
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runstore.ErrCancelled) {
				return nil, err.Error(), nil
			}
			return data, "", err
		})
		if err != nil && !errors.Is(err, runstore.ErrQueueEmpty) && !errors.Is(err, runstore.ErrSlotBusy) && ctx.Err() == nil {
			slog.Error("CPU worker", "error", err)
		}
		delay := 150 * time.Millisecond
		if err != nil {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

type Point struct {
	Epoch    int     `json:"epoch"`
	Accuracy float64 `json:"accuracy"`
	Loss     float64 `json:"loss"`
}

type sample struct {
	x [6]float64
	y float64
}

func train(ctx context.Context, run experiment.Run, progress func([]Point) error) (json.RawMessage, error) {
	rng := rand.New(rand.NewPCG(uint64(run.Seed), 17))
	rate, err := strconv.ParseFloat(run.Parameters["learning_rate"], 64)
	if err != nil {
		return nil, err
	}
	var data [1024]sample
	for i := range data {
		x, y := rng.Float64()*2-1, rng.Float64()*2-1
		d := sample{x: [6]float64{1, x, y}}
		if x*x+y*y+0.04*rng.NormFloat64() < 0.63 {
			d.y = 1
		}
		switch run.Parameters["features"] {
		case "quadratic":
			d.x[3], d.x[4], d.x[5] = x*x, y*y, x*y
		case "fourier":
			d.x[3], d.x[4] = math.Cos(math.Pi*x), math.Cos(math.Pi*y)
		}
		data[i] = d
	}
	var weights [6]float64
	predict := func(d sample) float64 {
		var z float64
		for i, a := range d.x {
			z += weights[i] * a
		}
		return 1 / (1 + math.Exp(-z))
	}
	var curve []Point
	var elapsed time.Duration
	best, stale := -1.0, 0
	var saved [6]float64
	// 640 train, 128 for early stopping and 256 untouched test examples.
	for epoch := 1; epoch <= 32; epoch++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := time.Now()
		for _, d := range data[:640] {
			delta := rate * (d.y - predict(d))
			for i, a := range d.x {
				weights[i] += delta * a
			}
		}
		elapsed += time.Since(start)
		p := Point{Epoch: epoch}
		for _, d := range data[640:768] {
			v := predict(d)
			if math.Round(v) == d.y {
				p.Accuracy += 1.0 / 128
			}
			p.Loss -= math.Log(math.Max(1e-12, 1-math.Abs(v-d.y))) / 128
		}
		curve = append(curve, p)
		if p.Accuracy > best {
			best = p.Accuracy
			saved = weights
			stale = 0
		} else {
			stale++
		}
		if epoch%4 == 0 || stale == 6 {
			if err := progress(curve); err != nil {
				return nil, err
			}
		}
		if stale == 6 {
			break
		}
	}
	weights = saved
	correct := 0
	var predictions []int
	for _, d := range data[768:] {
		v := math.Round(predict(d))
		predictions = append(predictions, int(v))
		if v == d.y {
			correct++
		}
	}
	return json.Marshal(map[string]any{
		"validation_accuracy": float64(correct) / 256, "training_images_per_second": float64(len(curve)*640) / elapsed.Seconds(),
		"training_seconds": elapsed.Seconds(), "epochs": len(curve), "early_stopped": stale == 6,
		"artifacts":   map[string]any{"weights": weights, "validation_predictions": predictions},
		"environment": map[string]string{"runtime": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH, "dataset": "noisy-disk-v1", "trainer": experiment.CPU},
	})
}
