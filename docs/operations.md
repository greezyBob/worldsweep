# Running GPU experiments

[Back to the lab](../README.md) · [Workload contract](workloads.md)

For a Mac without an NVIDIA GPU, use the CPU lab in the README. The following paths require separate GPU infrastructure. The smoke image downloads a large CUDA base. The CPU launcher never builds it.

## Prepare a workload image

The [Windows launcher](../scripts/local.ps1) handles dataset preparation, Docker build, Compose Postgres, API, inbox and worker. Set `WORLDSWEEP_DB_PASSWORD` and run `./scripts/local.ps1` in PowerShell with Docker GPU support, Go, Python 3.11+ and curl.exe. Use the smoke template in the dashboard. Ctrl+C stops the local processes. Use `docker compose stop postgres` to stop the database.

For manual setup on a GPU host, start from the repository root. The preparation script checks the archive digest and extracts disjoint 1,024-image training and 256-image validation subsets.

```sh
curl -fL https://www.cs.toronto.edu/~kriz/cifar-10-binary.tar.gz -o /tmp/cifar-10-binary.tar.gz
python3 workloads/cifar10-smoke/prepare.py /tmp/cifar-10-binary.tar.gz
docker build -t worldsweep/cifar10-smoke:local workloads/cifar10-smoke
go build -o ./bin/ ./cmd/worldsweep ./cmd/worldsweep-inbox
```

Use a dedicated Postgres database. Set `WORLDSWEEP_DATABASE_URL` in both the API and worker environments. Run `./bin/worldsweep` in one terminal and **one** of the following worker types in another. Deploy all binaries together when upgrading. The store applies additive schema changes on startup.

## Run locally with Docker

```sh
image=$(docker image inspect --format '{{.Id}}' worldsweep/cifar10-smoke:local)
./bin/worldsweep -worker-image "$image" -watch
```

The Docker worker uses GPU 0 and one database slot. It reattaches to the same named container after interruption. Check that the host has NVIDIA container support. The trainer warms up on a model copy, then times one short training pass. Use this smoke test to verify execution and collection. A production benchmark needs representative data and longer repeated measurements.

## Run against a Kubernetes GPU cluster

1. Install Kueue with the API versions and fair-sharing features used by the [manifests](../deploy/kueue/). Provide GPU nodes advertising `nvidia.com/gpu` and labeled `worldsweep.dev/gpu-pool=nvidia`.
2. Review and apply the shared pool, worker role and the relevant team file to the intended context. Bind the `worldsweep-worker` ClusterRole through a namespaced RoleBinding to the worker identity. Job deletion enables cancellation. The sample manifests do not create credentials.
3. Push the image to a registry accessible to the cluster. Pin the registry digest in `WORLDSWEEP_IMAGE`, for example `registry.example.org/team/train@sha256:<64 hex digits>`. Set `WORLDSWEEP_CONTEXT` to the intended kubectl context.
4. Run the worker outside the cluster using that kubeconfig and the team's database.

```sh
./bin/worldsweep -cluster-image "$WORLDSWEEP_IMAGE" \
  -kube-context "$WORLDSWEEP_CONTEXT" -kube-namespace worldsweep-vision \
  -kueue-queue gpu -watch
```

Jobs start suspended. Kueue controls admission. Set `max_parallel_runs` to cap in-flight cluster Jobs per sweep, including suspended Jobs. Set `admission_timeout_seconds` to limit initial suspension, up to seven days. A zero or absent value leaves admission unbounded. The active deadline comes from `timeout_seconds`.

Workers poll via kubectl, use a shared snapshot per pass and reconcile up to three runs concurrently. Per-run database session locks release on disconnect. A transient cluster error is retried on the next pass. An interrupted run keeps its original image. Inspect `cluster.phase` on the run if work appears stuck. Keep finished Jobs and Pod logs until results are durable in Postgres. Operators manage container and Job retention.

## Completion and delivery

Workers commit the terminal result and outbox event together. A sweep emits one event after every child is terminal. A linked validation sweep has a separate event. The API retries failed deliveries with the same event ID. Deduplicate on that ID.

To write reports to `.worldsweep/inbox`, run `./bin/worldsweep-inbox -api http://127.0.0.1:8080 -addr 127.0.0.1:8081` and start the API with `WORLDSWEEP_WEBHOOK_URL=http://127.0.0.1:8081/completion`. The local CPU script isolates itself from external delivery and telemetry settings.

## How Kueue shares the GPU pool


[Vision](../deploy/kueue/teams/vision.yaml) and [Language](../deploy/kueue/teams/language.yaml) each have their own `gpu` LocalQueue. Both feed the same [`worldsweep-gpu` ClusterQueue](../deploy/kueue/shared/gpu-pool.yaml), which gives the teams a shared budget of **two GPUs total**. Each run requests one GPU, so up to two runs can be admitted across both teams.

```mermaid
flowchart LR
    V["Vision LocalQueue<br/>worldsweep-vision/gpu"] --> CQ["ClusterQueue: worldsweep-gpu<br/>2 GPUs shared"]
    L["Language LocalQueue<br/>worldsweep-language/gpu"] --> CQ
```

Both teams have the same weight.

#### Configure GPU fair sharing

The ClusterQueue opts into usage-based admission fair sharing. Enable GPU-based accounting in the [Kueue controller configuration](https://kueue.sigs.k8s.io/docs/concepts/admission_fair_sharing/) by merging this block into `controller_manager_config.yaml` (or under `managerConfig.structuredOverrides` in Helm) and rolling out the change. CPU and memory still count against admission quotas.

```yaml
admissionFairSharing:
  usageHalfLifeTime: "24h"
  usageSamplingInterval: "5m"
  resourceWeights:
    nvidia.com/gpu: 1.0
    cpu: 0.0
    memory: 0.0
    pods: 0.0
```

#### Add a team

To add a team, copy a manifest in [`deploy/kueue/teams/`](../deploy/kueue/teams/), change the namespace, and keep the label and queue reference that point to `worldsweep-gpu`. Apply the file, bind the team’s worker identity, and start its API and worker with a separate database.

## Operational telemetry

Set `OTEL_EXPORTER_OTLP_ENDPOINT` to an existing collector’s **OTLP HTTP** endpoint, such as `http://localhost:4318`, in each API or worker process you want to observe. [`cmd/worldsweep/telemetry.go`](../cmd/worldsweep/telemetry.go) installs the Go OpenTelemetry trace and metric providers at startup and flushes them on shutdown. Without the endpoint, no telemetry is exported. Structured JSON logs go to stderr independently.

| Operation | What’s exported |
| --- | --- |
| HTTP API | Request spans and HTTP metrics on preview, run, and sweep routes. |
| Docker worker | `worker.execute` spans and `worldsweep.worker.execution.duration`. |
| Kubernetes worker | `worker.kubernetes.reconcile` and child `worker.kubernetes.kubectl` spans, with `worldsweep.worker.kubernetes.reconcile.duration` and `worldsweep.worker.kubernetes.command.duration` histograms. These time worker operations, not quota wait or GPU training time. |
| Webhook dispatcher | `outbox.deliver` spans with event ID, attempt, and HTTP response status when available; `worldsweep.outbox.delivery.attempts` and `worldsweep.outbox.delivery.duration` by event type and outcome. |
| Completion outbox | While the dispatcher runs, `worldsweep.outbox.pending` counts undelivered events, including leased events and scheduled retries. `worldsweep.outbox.oldest_pending.age` measures the oldest undelivered event in seconds, or zero when empty. Use the max across API replicas sharing a database rather than summing these gauges. |

Durations are in seconds. Run and event IDs are kept out of metric labels. Submission, worker reconciliation, and webhook delivery happen asynchronously, so they show up as separate traces.
