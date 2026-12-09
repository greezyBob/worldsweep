# Worldsweep

**One hypothesis. Many worlds.**

Worldsweep turns a research question into a reviewable GPU experiment, runs the approved plan in the background, and delivers the results. A worker can run the same workload in Docker on a local GPU or submit it to a Kubernetes cluster with Kueue.

[Follow a request](#how-a-request-flows) · [See the team queues](#how-kueue-shares-the-gpu-pool) · [Observe operations](#operational-telemetry) · [Run locally](#run-locally-with-docker) · [Run against a cluster](#run-against-a-kubernetes-gpu-cluster)

## How a request flows

```mermaid
sequenceDiagram
    actor Researcher
    participant MCP as MCP adapter
    participant API as Worldsweep API
    participant DB as Postgres
    participant Worker
    participant Kueue
    participant K8s as Kubernetes
    participant Receiver as Webhook receiver

    Researcher->>MCP: Preview an experiment
    MCP->>API: POST /v1/experiments/preview
    API-->>MCP: Expanded plan
    MCP-->>Researcher: Show plan and wait for approval
    Researcher->>MCP: Approve
    MCP->>API: PUT /v1/sweeps/{id}
    API->>DB: Save sweep and queued runs together
    API-->>MCP: Sweep ID and run IDs
    MCP-->>Researcher: Submission accepted
    Worker->>DB: Claim queued runs
    Worker->>K8s: Create suspended Jobs labeled with a LocalQueue
    Kueue->>K8s: Unsuspend Jobs as quota becomes available
    Note over K8s: Schedule training Pods on GPU nodes
    Worker->>K8s: Observe Job status and read Pod logs
    Worker->>DB: Save outcomes and record completion in the outbox
    opt Webhook configured
        API->>DB: Lease a pending completion event
        API->>Receiver: POST completion event
        Receiver-->>API: 2xx acknowledgement
        API->>DB: Mark event delivered
    end
```

1. **Preview and approve.** Plan an experiment to train the same small image classifier two ways: with standard 32-bit calculations and with mixed precision. The goal is to see whether mixed precision speeds up training or saves GPU memory while keeping accuracy comparable. Review the proposed runs before submitting them.

2. **Save the plan.** The [HTTP API](internal/api/) writes the training run config to Postgres in one transaction.

3. **Execute.** The [worker](internal/worker/) polls the database for new runs and claims them. It creates one Kubernetes Job per run and puts it in a Kueue queue. When GPU quota is available, Kueue lets Kubernetes start the Job.

4. **Store the results.** The [worker](internal/worker/) is also polling kubernetes for finished runs. When a run completed, the worker saves its result or failure in the database.

### Completion and notification

1. **Record completion.** When the worker saves a standalone run’s result or failure, it also records a `run.completed` event. For a sweep, it records one `sweep.completed` event when the last run finishes, even if some runs failed. The result and event are saved together in Postgres. The table that holds these events is called the **outbox**.
2. **Send the notification.** If `WORLDSWEEP_WEBHOOK_URL` is set on the API, the [webhook dispatcher](internal/webhook/) checks the outbox for pending events and sends them to that URL. Results are already available in the API, even if the receiver is down.
3. **Confirm or retry.** The receiver replies with a success status (`2xx`) after accepting the notification, and the dispatcher marks it delivered. If delivery fails, the dispatcher tries again with the same `event_id`, so the receiver can recognize a duplicate.

## Run experiments from an agent with MCP

The [MCP adapter](cmd/worldsweep-mcp/) connects an agent to Worldsweep. Describe the experiment in plain language and ask the agent to create a plan and show you the proposed runs. Once you approve the plan, the agent can submit it. You can close the chat while the runs finish and ask the agent for the results later.

## How Kueue shares the GPU pool

[Vision](deploy/kueue/teams/vision.yaml) and [Language](deploy/kueue/teams/language.yaml) each have their own `gpu` LocalQueue. Both feed the same [`worldsweep-gpu` ClusterQueue](deploy/kueue/shared/gpu-pool.yaml), which gives the teams a shared budget of **two GPUs total**. Each run requests one GPU, so up to two runs can be admitted across both teams.

```mermaid
flowchart LR
    V["Vision LocalQueue<br/>worldsweep-vision/gpu"] --> CQ["ClusterQueue: worldsweep-gpu<br/>2 GPUs shared"]
    L["Language LocalQueue<br/>worldsweep-language/gpu"] --> CQ
```

Both teams have the same weight. With [GPU fair sharing enabled](#configure-gpu-fair-sharing), Kueue favors the team that has recently held less GPU capacity when both have work waiting.

## Operational telemetry

Set `OTEL_EXPORTER_OTLP_ENDPOINT` to an existing collector’s **OTLP HTTP** endpoint, such as `http://localhost:4318`, in each API or worker process you want to observe. [`cmd/worldsweep/telemetry.go`](cmd/worldsweep/telemetry.go) installs the Go OpenTelemetry trace and metric providers at startup and flushes them on shutdown. Without the endpoint, no telemetry is exported. Structured JSON logs go to stderr independently.

| Operation | What’s exported |
| --- | --- |
| HTTP API | Request spans and HTTP metrics on preview, run, and sweep routes. |
| Docker worker | `worker.execute` spans and `worldsweep.worker.execution.duration`. |
| Kubernetes worker | `worker.kubernetes.reconcile` and child `worker.kubernetes.kubectl` spans, with `worldsweep.worker.kubernetes.reconcile.duration` and `worldsweep.worker.kubernetes.command.duration` histograms. These time worker operations, not quota wait or GPU training time. |
| Webhook dispatcher | `outbox.deliver` spans with event ID, attempt, and HTTP response status when available; `worldsweep.outbox.delivery.attempts` and `worldsweep.outbox.delivery.duration` by event type and outcome. |
| Completion outbox | While the dispatcher runs, `worldsweep.outbox.pending` counts undelivered events, including leased events and scheduled retries. `worldsweep.outbox.oldest_pending.age` measures the oldest undelivered event in seconds, or zero when empty. Use the max across API replicas sharing a database rather than summing these gauges. |

Durations are in seconds. Run and event IDs are kept out of metric labels. Submission, worker reconciliation, and webhook delivery happen asynchronously, so they show up as separate traces.

## Run Worldsweep

Use Go 1.26+. To use an MCP client, build the stdio adapter with `go build -o ./bin/ ./cmd/worldsweep-mcp`. The included [`opencode.json`](opencode.json) registers it locally. The adapter defaults to `http://127.0.0.1:8080`; set `WORLDSWEEP_API_URL` to point it at a different API. For a preview without Postgres, run `go run ./cmd/worldsweep` and ask the adapter to preview a sweep, or call the HTTP endpoint directly:

```sh
curl -X POST http://127.0.0.1:8080/v1/experiments/preview -H "Content-Type: application/json" --data-binary "@examples/cifar10-precision.json"
```

Use `curl.exe` in Windows PowerShell. For the Postgres-backed test suite, set `WORLDSWEEP_TEST_DATABASE_URL` to a disposable database and run `go test ./...`.

### Submit through HTTP

With either stack running, preview the smoke sweep and send the same spec with `PUT` after approval:

```powershell
$api = "http://127.0.0.1:8080/v1"
$file = "examples/cifar10-smoke-sweep.json"
Invoke-RestMethod "$api/experiments/preview" -Method Post -ContentType application/json -InFile $file
$id = [guid]::NewGuid()
Invoke-RestMethod "$api/sweeps/$id" -Method Put -ContentType application/json -InFile $file
```

To submit a standalone run, use `examples/cifar10-smoke.json` and `PUT /v1/runs/{id}`.

### Run locally with Docker

On Windows, use PowerShell, Python 3.11+, and Docker Desktop with WSL 2 and working NVIDIA GPU passthrough. Set `WORLDSWEEP_DB_PASSWORD` (reuse the original password if you already have a Postgres volume). With ports 55432, 8080, and 8081 available, run from the repository root:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/local.ps1
```

The script starts Postgres, the API, a watching Docker worker, and a local completion receiver. It prepares the CIFAR-10 subsets and builds the workload image. The first dataset download is about 170 MB; use `-Archive C:\path\to\cifar-10-binary.tar.gz` to reuse a download. It builds the MCP adapter if missing; rebuild it after code changes.

Keep the terminal open and submit a sweep from a separate MCP client or [through HTTP](#submit-through-http). You can close the client after you have a sweep ID. The local receiver prints results and writes reports to `.worldsweep/inbox/`, which needs a filesystem with hard-link support such as NTFS. Ctrl+C stops the API, worker, and receiver. `docker compose stop postgres` also stops the database; the volume and reports persist.

<details>
<summary>Run the local components separately</summary>

Start Postgres and the API with `WORLDSWEEP_DB_PASSWORD` set:

```powershell
docker compose up -d postgres
$password = [uri]::EscapeDataString($env:WORLDSWEEP_DB_PASSWORD)
$env:WORLDSWEEP_DATABASE_URL = "postgres://worldsweep:${password}@127.0.0.1:55432/worldsweep?sslmode=disable"
go run ./cmd/worldsweep
```

In a worker terminal with the same `WORLDSWEEP_DATABASE_URL`, prepare the [workload](workloads/cifar10-smoke/). `prepare.py` verifies the archive’s SHA-256 before extracting the training and validation subsets:

```powershell
$archive = Join-Path $env:TEMP "cifar-10-binary.tar.gz"
curl.exe -fL "https://www.cs.toronto.edu/~kriz/cifar-10-binary.tar.gz" -o $archive
python workloads/cifar10-smoke/prepare.py $archive
docker build -t worldsweep/cifar10-smoke:v1 workloads/cifar10-smoke
$image = docker image inspect --format '{{.Id}}' worldsweep/cifar10-smoke:v1
go run ./cmd/worldsweep -worker-image $image -watch
```

Without `-watch`, the local worker processes at most one run and exits. Stopped containers are available through `docker logs worldsweep-RUN_ID`.

</details>

### Run against a Kubernetes GPU cluster

1. **Prepare the cluster.** Install NVIDIA drivers and the NVIDIA device plugin, and verify that the GPU nodes advertise `nvidia.com/gpu`. Install [Kueue](https://kueue.sigs.k8s.io/docs/getting-started/installation/) with the `batch/job` integration and the `kueue.x-k8s.io/v1beta2` API. The sample assumes no extra GPU-node tolerations and a CNI that enforces NetworkPolicy. Label each GPU node in the pool and apply the manifests as an administrator:

   ```sh
   kubectl --context=GPU_CONTEXT label node GPU_NODE worldsweep.dev/gpu-pool=nvidia
   kubectl --context=GPU_CONTEXT apply -f deploy/kueue/shared/
   kubectl --context=GPU_CONTEXT apply -f deploy/kueue/teams/
   ```

   If upgrading from the original single-namespace example, drain its runs before changing the namespace selector. Bind the worker identity in each team namespace:

   ```sh
   kubectl --context=GPU_CONTEXT -n worldsweep-vision create rolebinding worldsweep-worker --clusterrole=worldsweep-worker --user=VISION_WORKER_IDENTITY
   kubectl --context=GPU_CONTEXT -n worldsweep-language create rolebinding worldsweep-worker --clusterrole=worldsweep-worker --user=LANGUAGE_WORKER_IDENTITY
   ```

2. **Publish the workload.** Prepare the CIFAR-10 subsets using `prepare.py` as in the local instructions, then push a Linux image to a registry the cluster can pull from. Use the registry manifest digest from the push, not the local Docker image ID.

   ```sh
   docker build --platform linux/amd64 -t REGISTRY/PROJECT/cifar10-smoke:v1 workloads/cifar10-smoke
   docker push REGISTRY/PROJECT/cifar10-smoke:v1
   ```

3. **Start a separate API and worker per team.** Set `WORLDSWEEP_DATABASE_URL` to the team’s database in both processes. Start the API with `go run ./cmd/worldsweep -addr 127.0.0.1:8080`. In a separate terminal with `kubectl` on its PATH, start the Vision worker:

   ```sh
   go run ./cmd/worldsweep -cluster-image REGISTRY/PROJECT/cifar10-smoke@sha256:DIGEST -kube-context VISION_WORKER_CONTEXT -kube-namespace worldsweep-vision -kueue-queue gpu -watch
   ```

   Use a separate database and worker context for Language and set `-kube-namespace worldsweep-language`. On the same host, give its API a different listen address such as `127.0.0.1:8082`. Workers currently claim from a database-wide submission queue, so sharing a database would let either worker claim the other team’s jobs. Without `-watch`, a cluster worker performs one reconciliation pass. Keep its context, namespace, and queue stable across restarts.

4. **Submit and inspect.** Point the MCP adapter at the chosen team’s API, or [submit through HTTP](#submit-through-http). Inspect the Workload for quota status, the Pod for scheduling, and the logs for training output:

   ```sh
   kubectl --context=GPU_CONTEXT -n worldsweep-vision get localqueues,workloads,jobs,pods
   kubectl --context=GPU_CONTEXT get clusterqueue worldsweep-gpu
   kubectl --context=GPU_CONTEXT -n worldsweep-vision logs job/worldsweep-RUN_ID -c train
   ```

   Keep Jobs and Pods until Worldsweep has collected their terminal results. If a previously observed Job is removed before collection, the worker records a failure instead of launching another attempt.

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

To add a team, copy a manifest in [`deploy/kueue/teams/`](deploy/kueue/teams/), change the namespace, and keep the label and queue reference that point to `worldsweep-gpu`. Apply the file, bind the team’s worker identity, and start its API and worker with a separate database.
