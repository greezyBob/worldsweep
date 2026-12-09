package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/greezyBob/worldsweep/internal/runstore"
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

type kubectl func(input []byte, args ...string) ([]byte, error)

func (k kubectl) read(out any, args ...string) error {
	data, err := k(nil, append(args, "-o", "json")...)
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
	var kube kubectl = func(input []byte, args ...string) ([]byte, error) {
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
	if _, err := kube(nil, "get", "localqueues.kueue.x-k8s.io", target.Queue, "-o", "name"); err != nil {
		return fmt.Errorf("check Kueue LocalQueue: %w", err)
	}
	store, err := runstore.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer store.Close()
	logger.Info("cluster worker ready", "context", target.Context, "namespace", target.Namespace, "queue", target.Queue)
	for ctx.Err() == nil {
		var jobs map[string]clusterJob
		var listErr error
		attemptedList := false
		err := store.ReconcileCluster(ctx, target, image, func(record runstore.Record) (runstore.ClusterObservation, error) {
			// List inside the reconciliation lock so a restarted worker can't
			// mistake a stale snapshot for deletion of a previously seen Job.
			if !attemptedList {
				jobs, listErr = listClusterJobs(kube)
				attemptedList = true
			}
			if listErr != nil {
				return runstore.ClusterObservation{}, listErr
			}
			return observeClusterJob(kube, record, jobs[record.Cluster.Job])
		})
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

func listClusterJobs(kube kubectl) (map[string]clusterJob, error) {
	var list struct{ Items []clusterJob }
	if err := kube.read(&list, "get", "jobs", "-l", managedBy+"=worldsweep"); err != nil {
		return nil, err
	}
	jobs := make(map[string]clusterJob, len(list.Items))
	for _, job := range list.Items {
		jobs[job.Metadata.Name] = job
	}
	return jobs, nil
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

func observeClusterJob(kube kubectl, record runstore.Record, job clusterJob) (runstore.ClusterObservation, error) {
	state := runstore.ClusterObservation{UID: record.Cluster.UID}
	if state.UID != "" && state.UID != job.Metadata.UID {
		state.Failure = "Kubernetes Job was removed or replaced before results were collected"
		return state, nil
	}
	if job.Metadata.UID == "" {
		manifest, err := newClusterJob(record)
		if err != nil {
			return state, err
		}
		output, err := kube(manifest, "create", "-f", "-", "-o", "json")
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
	for _, condition := range job.Status.Conditions {
		if condition.Status != "True" {
			continue
		}
		switch condition.Type {
		case "Failed":
			state.Failure = strings.TrimSpace("Kubernetes Job failed: " + condition.Reason + " " + condition.Message)
			return state, nil
		case "Complete":
			return collectClusterResult(kube, state)
		}
	}
	state.Phase = "admitted"
	if job.Spec.Suspend {
		state.Phase = "waiting_for_admission"
	}
	return state, nil
}

func collectClusterResult(kube kubectl, state runstore.ClusterObservation) (runstore.ClusterObservation, error) {
	var pods struct {
		Items []struct{ Metadata struct{ Name string } }
	}
	if err := kube.read(&pods, "get", "pods", "-l", "batch.kubernetes.io/controller-uid="+state.UID,
		"--field-selector=status.phase=Succeeded"); err != nil {
		return state, err
	}
	if len(pods.Items) != 1 {
		state.Failure = "expected one succeeded Pod for completed Kubernetes Job"
		return state, nil
	}
	logs, err := kube(nil, "logs", "pod/"+pods.Items[0].Metadata.Name, "-c", "train")
	if err != nil {
		return state, err
	}
	// Kubernetes logs multiplex stdout and stderr; the workload prints the
	// complete result on a single line.
	for line := range bytes.SplitSeq(logs, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if validWorkloadResult(line) {
			state.Result = line
			return state, nil
		}
	}
	state.Failure = "invalid smoke workload result"
	return state, nil
}
