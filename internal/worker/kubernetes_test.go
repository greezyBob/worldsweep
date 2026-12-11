package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/greezyBob/worldsweep/internal/experiment"
	"github.com/greezyBob/worldsweep/internal/runstore"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestClusterJobLifecycle(t *testing.T) {
	ctx := t.Context()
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
	create := func(_ context.Context, input []byte, args ...string) ([]byte, error) {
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
	state, err := observeClusterJob(ctx, create, record, clusterJob{})
	if err != nil || state.UID != "job-uid" || state.Phase != "waiting_for_admission" {
		t.Fatalf("wanted suspended Job, got %+v, %v", state, err)
	}
	record.Cluster.UID = state.UID

	job.Spec.Suspend = false
	state, err = observeClusterJob(ctx, nil, record, job)
	if err != nil || state.Phase != "admitted" {
		t.Fatalf("wanted admitted Job, got %+v, %v", state, err)
	}

	if err := json.Unmarshal([]byte(`{"conditions":[{"type":"Complete","status":"True"}]}`), &job.Status); err != nil {
		t.Fatal(err)
	}
	result := fmt.Sprintf(`{"validation_accuracy":0.5,"training_images_per_second":10,"peak_allocated_gpu_bytes":100,"artifacts":{"validation_predictions":[%s0]}}`, strings.Repeat("0,", 255))
	collect := func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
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
	state, err = observeClusterJob(ctx, collect, record, job)
	if err != nil || string(state.Result) != result || state.Failure != "" {
		t.Fatalf("wanted training result, got %+v, %v", state, err)
	}

	state, err = observeClusterJob(ctx, nil, record, clusterJob{})
	if err != nil || state.Failure == "" || state.UID != "job-uid" {
		t.Fatalf("wanted missing Job failure without recreating it, got %+v, %v", state, err)
	}
}

func TestKubectlFailureEmitsChildSpanAndDuration(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { meter.Shutdown(context.Background()) })
	duration, err := meter.Meter("worldsweep.worker").Float64Histogram("worldsweep.worker.kubernetes.command.duration")
	if err != nil {
		t.Fatal(err)
	}
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { provider.Shutdown(context.Background()) })
	tracer := provider.Tracer("worldsweep.worker")
	ctx, parent := tracer.Start(t.Context(), "reconcile")
	defer parent.End()
	unavailable := errors.New("cluster unavailable")
	command := instrumentKubectl(tracer, duration, func(context.Context, []byte, ...string) ([]byte, error) {
		return nil, unavailable
	})
	if _, err := command(ctx, nil, "get", "jobs"); !errors.Is(err, unavailable) {
		t.Fatalf("command error changed: %v", err)
	}
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "worker.kubernetes.kubectl" ||
		spans[0].Parent().SpanID() != parent.SpanContext().SpanID() || spans[0].Status().Code != codes.Error {
		t.Fatalf("expected failed command span under reconciliation, got %v", spans)
	}
	var data metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			if measurement.Name != "worldsweep.worker.kubernetes.command.duration" {
				continue
			}
			points := measurement.Data.(metricdata.Histogram[float64]).DataPoints
			want := attribute.NewSet(attribute.String("kubectl.verb", "get"), attribute.String("outcome", "error"))
			if len(points) == 1 && points[0].Count == 1 && points[0].Attributes.Equals(&want) {
				return
			}
			t.Fatalf("unexpected command duration: %+v", points)
		}
	}
	t.Fatal("missing command duration")
}

func TestRegisteredTrainingJob(t *testing.T) {
	r := runstore.Record{ID: "abc", Image: "custom", Cluster: &runstore.ClusterRun{ClusterTarget: runstore.ClusterTarget{Queue: "gpu"}, Job: "worldsweep-abc"},
		Plan: experiment.Plan{Command: []string{"python", "train.py"}, Runs: []experiment.Run{{Seed: 13, Parameters: map[string]string{"batch": "64", "model": "small"}}}}}
	var job clusterJob
	state, err := observeClusterJob(t.Context(), func(_ context.Context, input []byte, args ...string) ([]byte, error) {
		var obj struct {
			Spec struct {
				Template struct {
					Spec struct{ Containers []struct{ Command []string } }
				}
			}
		}
		if err := json.Unmarshal(input, &obj); err != nil {
			t.Fatal(err)
		}
		if cmd := obj.Spec.Template.Spec.Containers[0].Command; !slices.Equal(cmd, []string{"python", "train.py", "--seed", "13", "--batch=64", "--model=small"}) {
			t.Fatal(cmd)
		}
		if err := json.Unmarshal(input, &job); err != nil {
			t.Fatal(err)
		}
		job.Metadata.UID = "uid"
		return json.Marshal(job)
	}, r, job)
	if err != nil || state.Phase != "waiting_for_admission" {
		t.Fatal(state, err)
	}
	r.Cluster.UID = state.UID
	r.Cancel = true
	deleted := false
	state, err = observeClusterJob(t.Context(), func(_ context.Context, _ []byte, args ...string) ([]byte, error) {
		deleted = slices.Equal(args[:3], []string{"delete", "job", "worldsweep-abc"})
		return nil, nil
	}, r, job)
	if err != nil || !deleted || state.Failure != "cancelled" {
		t.Fatal(state, err)
	}
}
