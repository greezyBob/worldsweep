package worker

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
)

func TestClusterJobLifecycle(t *testing.T) {
	record := runstore.Record{
		ID:    "acef78e9-7f25-4987-bf34-69371f222dee",
		Image: "registry.example/cifar@sha256:" + strings.Repeat("a", 64),
		Plan: experiment.Plan{
			Spec: experiment.Spec{GPUsPerRun: 1, TimeoutSeconds: 120},
			Runs: []experiment.Run{{Seed: 7, Parameters: map[string]string{"precision": "fp16"}}},
		},
		Cluster: &runstore.ClusterRun{ClusterTarget: runstore.ClusterTarget{Namespace: "worldsweep", Queue: "gpu"}},
	}
	record.Cluster.Job = "worldsweep-" + record.ID
	var job clusterJob
	create := func(input []byte, args ...string) ([]byte, error) {
		if !slices.Equal(args, []string{"create", "-f", "-", "-o", "json"}) {
			t.Fatalf("unexpected kubectl command: %v", args)
		}
		var submitted struct {
			Kind string
			Spec struct {
				Suspend               bool
				ActiveDeadlineSeconds int
				Template              struct {
					Spec struct {
						Containers []struct {
							Command   []string
							Resources struct{ Requests, Limits map[string]string }
						}
					}
				}
			}
		}
		if err := json.Unmarshal(input, &submitted); err != nil {
			t.Fatal(err)
		}
		if submitted.Kind != "Job" || !submitted.Spec.Suspend || submitted.Spec.ActiveDeadlineSeconds != 120 ||
			len(submitted.Spec.Template.Spec.Containers) != 1 {
			t.Fatalf("incorrect Job specification: %s", input)
		}
		container := submitted.Spec.Template.Spec.Containers[0]
		if container.Resources.Requests["nvidia.com/gpu"] != "1" || container.Resources.Limits["nvidia.com/gpu"] != "1" ||
			!slices.Equal(container.Command, []string{"python", "/smoke/train.py", "--seed", "7", "--precision", "fp16"}) {
			t.Fatalf("incorrect training container: %s", input)
		}
		if err := json.Unmarshal(input, &job); err != nil {
			t.Fatal(err)
		}
		job.Metadata.UID = "job-uid"
		return json.Marshal(job)
	}
	state, err := observeClusterJob(create, record, clusterJob{})
	if err != nil || state.UID != "job-uid" || state.Phase != "waiting_for_admission" {
		t.Fatalf("wanted suspended Job, got %+v, %v", state, err)
	}
	record.Cluster.UID = state.UID

	job.Spec.Suspend = false
	state, err = observeClusterJob(nil, record, job)
	if err != nil || state.Phase != "admitted" {
		t.Fatalf("wanted admitted Job, got %+v, %v", state, err)
	}

	if err := json.Unmarshal([]byte(`{"conditions":[{"type":"Complete","status":"True"}]}`), &job.Status); err != nil {
		t.Fatal(err)
	}
	result := fmt.Sprintf(`{"validation_accuracy":0.5,"training_images_per_second":10,"peak_allocated_gpu_bytes":100,"artifacts":{"validation_predictions":[%s0]}}`, strings.Repeat("0,", 255))
	collect := func(_ []byte, args ...string) ([]byte, error) {
		switch {
		case slices.Equal(args, []string{"get", "pods", "-l", "batch.kubernetes.io/controller-uid=job-uid", "--field-selector=status.phase=Succeeded", "-o", "json"}):
			return []byte(`{"items":[{"metadata":{"name":"training-pod"}}]}`), nil
		case slices.Equal(args, []string{"logs", "pod/training-pod", "-c", "train"}):
			return []byte("library warning\n" + result + "\n"), nil
		default:
			t.Fatalf("unexpected kubectl command: %v", args)
			return nil, nil
		}
	}
	state, err = observeClusterJob(collect, record, job)
	if err != nil || string(state.Result) != result || state.Failure != "" {
		t.Fatalf("wanted training result, got %+v, %v", state, err)
	}

	state, err = observeClusterJob(nil, record, clusterJob{})
	if err != nil || state.Failure == "" || state.UID != "job-uid" {
		t.Fatalf("wanted missing Job failure without recreating it, got %+v, %v", state, err)
	}
}
