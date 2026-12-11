package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/greezyBob/worldsweep/internal/runstore"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	managedBy = "app.kubernetes.io/managed-by"
	runLabel  = "worldsweep.dev/run-id"
	queueName = "kueue.x-k8s.io/queue-name"
)

var (
	registryDigest = regexp.MustCompile(`^[^@\s]+/[^@\s]+@sha256:[0-9a-f]{64}$`)
	dnsLabel       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

type kubectl func(ctx context.Context, input []byte, args ...string) ([]byte, error)

func (k kubectl) read(ctx context.Context, out any, args ...string) error {
	data, err := k(ctx, nil, append(args, "-o", "json")...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode kubectl %s response: %w", args[0], err)
	}
	return nil
}

// RunKubernetes dispatches queued runs to Kueue and reconciles their Jobs.
func RunKubernetes(ctx context.Context, logger *slog.Logger, target runstore.ClusterTarget, databaseURL, image string, watch bool) error {
	if !registryDigest.MatchString(image) {
		return fmt.Errorf("cluster-image must be a registry image pinned by sha256 digest")
	}
	if strings.TrimSpace(target.Context) == "" || !dnsLabel.MatchString(target.Namespace) || !dnsLabel.MatchString(target.Queue) {
		return fmt.Errorf("cluster worker requires -kube-context and DNS-label names for -kube-namespace and -kueue-queue")
	}
	if databaseURL == "" {
		return fmt.Errorf("cluster worker requires WORLDSWEEP_DATABASE_URL")
	}
	tracer := otel.Tracer("worldsweep.worker")
	meter := otel.Meter("worldsweep.worker")
	reconcileDuration, err := meter.Float64Histogram("worldsweep.worker.kubernetes.reconcile.duration", metric.WithUnit("s"))
	if err != nil {
		return err
	}
	commandDuration, err := meter.Float64Histogram("worldsweep.worker.kubernetes.command.duration", metric.WithUnit("s"))
	if err != nil {
		return err
	}
	kube := instrumentKubectl(tracer, commandDuration, func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
		return runKubectl(ctx, target, input, args...)
	})
	if _, err := kube(ctx, nil, "get", "localqueues.kueue.x-k8s.io", target.Queue, "-o", "name"); err != nil {
		return fmt.Errorf("check Kueue LocalQueue: %w", err)
	}
	store, err := runstore.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer store.Close()
	logger.Info("cluster worker ready", "context", target.Context, "namespace", target.Namespace, "queue", target.Queue)
	for ctx.Err() == nil {
		started := time.Now()
		reconcileCtx, span := tracer.Start(ctx, "worker.kubernetes.reconcile", trace.WithAttributes(
			attribute.String("k8s.namespace.name", target.Namespace), attribute.String("kueue.localqueue.name", target.Queue)))
		snapshot := sync.OnceValues(func() (map[string]clusterJob, error) {
			var list struct{ Items []clusterJob }
			if err := kube.read(reconcileCtx, &list, "get", "jobs", "-l", managedBy+"=worldsweep,"+queueName+"="+target.Queue); err != nil {
				return nil, err
			}
			jobs := make(map[string]clusterJob, len(list.Items))
			for _, job := range list.Items {
				jobs[job.Metadata.Name] = job
			}
			return jobs, nil
		})
		err := store.ReconcileConcurrent(reconcileCtx, target, image, func(record runstore.Record) (runstore.ClusterObservation, error) {
			jobs, err := snapshot()
			if err != nil {
				return runstore.ClusterObservation{}, err
			}
			job := jobs[record.Cluster.Job]
			// Another replica may have dispatched after our snapshot. Verify before
			// reporting a missing job or acting on a cancellation or admission timeout.
			if record.Cancel || record.Plan.Spec.AdmissionSeconds > 0 || record.Cluster.UID != job.Metadata.UID {
				var list struct{ Items []clusterJob }
				if err = kube.read(reconcileCtx, &list, "get", "jobs", "-l", managedBy+"=worldsweep,"+runLabel+"="+record.ID); err != nil {
					return runstore.ClusterObservation{}, err
				}
				job = clusterJob{}
				for _, candidate := range list.Items {
					if candidate.Metadata.Name == record.Cluster.Job {
						job = candidate
						break
					}
				}
			}
			state, err := observeClusterJob(reconcileCtx, kube, record, job)
			if err == nil && len(record.Plan.Command) > 0 && state.UID != "" && !record.Cancel && (state.Phase == "admitted" || state.Result != nil || state.Failure != "") {
				logs, e := kube(reconcileCtx, nil, "logs", "job/"+record.Cluster.Job, "-c", "train", "--tail=40", "--limit-bytes=16384", "--pod-running-timeout=1s")
				if e == nil {
					captureProgress(reconcileCtx, store, record.ID, logs)
				}
			}
			return state, err
		})
		outcome := kubernetesOutcome(ctx, err)
		if outcome == "error" {
			span.SetStatus(codes.Error, "reconciliation failed")
		}
		reconcileDuration.Record(reconcileCtx, time.Since(started).Seconds(), metric.WithAttributes(attribute.String("outcome", outcome)))
		span.End()
		if ctx.Err() != nil {
			return nil
		}
		if !watch {
			return err
		}
		if err != nil {
			logger.Error("cluster reconciliation will retry", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
	return nil
}

func runKubectl(ctx context.Context, target runstore.ClusterTarget, input []byte, args ...string) ([]byte, error) {
	request, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(request, "kubectl", append([]string{
		"--context=" + target.Context, "--namespace=" + target.Namespace, "--request-timeout=15s",
	}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("kubectl %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}

func instrumentKubectl(tracer trace.Tracer, duration metric.Float64Histogram, command kubectl) kubectl {
	return func(ctx context.Context, input []byte, args ...string) ([]byte, error) {
		operation := attribute.String("kubectl.verb", args[0])
		started := time.Now()
		ctx, span := tracer.Start(ctx, "worker.kubernetes.kubectl", trace.WithAttributes(operation))
		defer span.End()
		output, err := command(ctx, input, args...)
		outcome := kubernetesOutcome(ctx, err)
		if outcome == "error" {
			span.SetStatus(codes.Error, "kubectl command failed")
		}
		duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(operation, attribute.String("outcome", outcome)))
		return output, err
	}
}

func kubernetesOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return "succeeded"
	case ctx.Err() != nil:
		return "canceled"
	default:
		return "error"
	}
}

type clusterJob struct {
	Metadata struct {
		Name   string
		UID    string
		Labels map[string]string
	}
	Spec struct {
		Suspend  bool
		Template struct {
			Spec struct {
				Containers []struct{ Name, Image string }
			}
		}
	}
	Status struct {
		Conditions []struct{ Type, Status, Reason, Message string }
	}
}

func newClusterJob(record runstore.Record) ([]byte, error) {
	labels := map[string]string{managedBy: "worldsweep", runLabel: record.ID}
	gpu := fmt.Sprint(record.Plan.Spec.GPUsPerRun)
	return json.Marshal(map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{
			"name": record.Cluster.Job, "namespace": record.Cluster.Namespace,
			"labels": map[string]string{managedBy: "worldsweep", runLabel: record.ID, queueName: record.Cluster.Queue},
		},
		"spec": map[string]any{
			"suspend": true, "backoffLimit": 0, "activeDeadlineSeconds": record.Plan.Spec.TimeoutSeconds,
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{
					"restartPolicy": "Never", "automountServiceAccountToken": false,
					"securityContext": map[string]any{
						"runAsNonRoot": true, "runAsUser": 10001,
						"seccompProfile": map[string]string{"type": "RuntimeDefault"},
					},
					"containers": []map[string]any{{
						"name": "train", "image": record.Image, "command": workloadCommand(record),
						"resources": map[string]any{
							"requests": map[string]string{"cpu": "1", "memory": "2Gi", "nvidia.com/gpu": gpu},
							"limits":   map[string]string{"nvidia.com/gpu": gpu},
						},
						"securityContext": map[string]any{
							"allowPrivilegeEscalation": false, "capabilities": map[string][]string{"drop": {"ALL"}},
						},
					}},
				},
			},
		},
	})
}

func observeClusterJob(ctx context.Context, kube kubectl, record runstore.Record, job clusterJob) (runstore.ClusterObservation, error) {
	state := runstore.ClusterObservation{UID: record.Cluster.UID}
	if state.UID != "" && state.UID != job.Metadata.UID {
		state.Failure = "Kubernetes Job was removed or replaced before results were collected"
		return state, nil
	}
	limit := record.Plan.Spec.AdmissionSeconds
	expired := limit > 0 && record.Started != nil && time.Since(*record.Started) >= time.Duration(limit)*time.Second && record.Cluster.Phase != "admitted"
	if job.Metadata.UID == "" {
		if expired {
			state.Failure = "admission timed out"
			return state, nil
		}
		if record.Cancel {
			state.Failure = "cancelled"
			return state, nil
		}
		manifest, err := newClusterJob(record)
		if err != nil {
			return state, err
		}
		output, err := kube(ctx, manifest, "create", "-f", "-", "-o", "json")
		if err != nil {
			return state, err
		}
		if err := json.Unmarshal(output, &job); err != nil {
			return state, err
		}
	}
	containers := job.Spec.Template.Spec.Containers
	if job.Metadata.UID == "" || job.Metadata.Labels[runLabel] != record.ID ||
		job.Metadata.Labels[queueName] != record.Cluster.Queue ||
		len(containers) == 0 || containers[0].Name != "train" || containers[0].Image != record.Image {
		return state, fmt.Errorf("unexpected Kubernetes Job %s; check its labels and image", record.Cluster.Job)
	}
	state.UID = job.Metadata.UID
	if record.Cancel || expired && job.Spec.Suspend {
		_, err := kube(ctx, nil, "delete", "job", record.Cluster.Job, "--ignore-not-found", "--cascade=foreground", "--wait=true", "--timeout=12s")
		state.Failure = "cancelled"
		if !record.Cancel {
			state.Failure = "admission timed out"
		}
		return state, err
	}
	for _, condition := range job.Status.Conditions {
		if condition.Status != "True" {
			continue
		}
		switch condition.Type {
		case "Failed":
			state.Failure = strings.TrimSpace("Kubernetes Job failed: " + condition.Reason + " " + condition.Message)
			return state, nil
		case "Complete":
			return collectClusterResult(ctx, kube, state, len(record.Plan.Command) > 0)
		}
	}
	state.Phase = "admitted"
	if job.Spec.Suspend {
		state.Phase = "waiting_for_admission"
	}
	return state, nil
}

func collectClusterResult(ctx context.Context, kube kubectl, state runstore.ClusterObservation, custom bool) (runstore.ClusterObservation, error) {
	var pods struct {
		Items []struct{ Metadata struct{ Name string } }
	}
	if err := kube.read(ctx, &pods, "get", "pods", "-l", "batch.kubernetes.io/controller-uid="+state.UID,
		"--field-selector=status.phase=Succeeded"); err != nil {
		return state, err
	}
	if len(pods.Items) != 1 {
		state.Failure = "expected one succeeded Pod for completed Kubernetes Job"
		return state, nil
	}
	logs, err := kube(ctx, nil, "logs", "pod/"+pods.Items[0].Metadata.Name, "-c", "train")
	if err != nil {
		return state, err
	}
	// Kubernetes logs multiplex stdout and stderr; the workload prints the
	// complete result on a single line.
	for _, line := range slices.Backward(bytes.Split(logs, []byte("\n"))) {
		line = bytes.TrimSpace(line)
		if validWorkloadResult(line, custom) {
			state.Result = line
			return state, nil
		}
	}
	state.Failure = "invalid workload result"
	return state, nil
}
