package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/greezyBob/worldsweep/internal/runstore"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
)

func docker(ctx context.Context, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, output)
	}
	return strings.TrimSpace(string(output)), nil
}

// RunDocker processes queued runs using the host's Docker GPU slot.
func RunDocker(ctx context.Context, logger *slog.Logger, databaseURL, image string, watch bool) error {
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(image) {
		return fmt.Errorf("worker-image must be an immutable local Docker image ID")
	}
	if databaseURL == "" {
		return fmt.Errorf("worker requires WORLDSWEEP_DATABASE_URL")
	}
	store, err := runstore.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer store.Close()
	duration, err := otel.Meter("worldsweep.worker").Float64Histogram("worldsweep.worker.execution.duration", metric.WithUnit("s"))
	if err != nil {
		return err
	}
	execute := func(record runstore.Record) (json.RawMessage, string, error) {
		ctx, span := otel.Tracer("worldsweep.worker").Start(ctx, "worker.execute")
		defer span.End()
		span.SetAttributes(attribute.String("run.id", record.ID), attribute.String("run.image", record.Image))
		logger.Info("executing run", "run_id", record.ID, "image", record.Image)
		start := time.Now()
		result, failure, err := executeContainer(ctx, record)
		outcome := "succeeded"
		if err != nil {
			outcome = "interrupted"
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		} else if failure != "" {
			outcome = "failed"
			span.SetStatus(codes.Error, failure)
		}
		elapsed := time.Since(start)
		duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attribute.String("outcome", outcome)))
		logger.Info("execution observed", "run_id", record.ID, "outcome", outcome, "duration", elapsed, "failure", failure, "error", err)
		return result, failure, err
	}
	logger.Info("worker ready", "image", image, "watch", watch)
	for ctx.Err() == nil {
		err := store.WithSlot(ctx, image, execute)
		if ctx.Err() != nil {
			break
		}
		if !watch {
			if errors.Is(err, runstore.ErrQueueEmpty) {
				return nil
			}
			return err
		}
		if err == nil {
			continue // Finished a run; immediately try the next one.
		}
		delay := time.Second
		if !errors.Is(err, runstore.ErrQueueEmpty) && !errors.Is(err, runstore.ErrSlotBusy) {
			delay = 5 * time.Second
			logger.Error("worker will retry", "error", err, "delay", delay)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
	return nil
}

func executeContainer(ctx context.Context, record runstore.Record) (json.RawMessage, string, error) {
	name := "worldsweep-" + record.ID
	// Container-side timeout also applies when the worker disconnects.
	ctx, cancel := context.WithTimeout(ctx, time.Duration(record.Plan.Spec.TimeoutSeconds)*time.Second+time.Minute)
	defer cancel()
	found, err := docker(ctx, "ps", "-aq", "--filter", "name=^/"+name+"$")
	if err != nil {
		return nil, "", err
	}
	if found == "" {
		args := []string{"create", "--name", name, "--network", "none", "--gpus", "device=0",
			"--entrypoint", "/usr/bin/timeout", record.Image, "--kill-after=5", strconv.Itoa(record.Plan.Spec.TimeoutSeconds)}
		args = append(args, workloadCommand(record)...)
		_, err = docker(ctx, args...)
		if err != nil {
			return nil, "", err
		}
	}
	state, err := docker(ctx, "inspect", "--format", "{{.Image}} {{.State.Status}}", name)
	if err != nil {
		return nil, "", err
	}
	switch state {
	case record.Image + " created":
		if _, err := docker(ctx, "start", name); err != nil {
			return nil, "", err
		}
	case record.Image + " running", record.Image + " exited":
		// Reattach to the same attempt after worker interruption.
	default:
		return nil, "", fmt.Errorf("unexpected container image/state: %s", state)
	}
	code, err := docker(ctx, "wait", name)
	if err != nil {
		return nil, "", err
	}
	if code != "0" {
		logs, err := docker(ctx, "logs", "--tail", "10", name)
		if err != nil {
			return nil, "", err
		}
		return nil, fmt.Sprintf("container exited %s: %s", code, logs), nil
	}
	// Only stdout is the result contract; library warnings belong on stderr.
	output, err := exec.CommandContext(ctx, "docker", "logs", name).Output()
	if err != nil {
		return nil, "", err
	}
	if !validWorkloadResult(output) {
		return nil, "invalid smoke workload result", nil
	}
	return output, "", nil
}
