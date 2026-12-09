# Worldsweep

**One hypothesis. Many worlds.**

Worldsweep is an agent-first scheduler for GPU experiments. The goal is for an agent to turn a research question into a reviewable plan, submit the runs, and deliver the results asynchronously.

## Run on a Kubernetes GPU cluster

Worldsweep stores approved runs in Postgres and submits one suspended Kubernetes `Job` per run. Kueue handles admission against shared GPU, CPU, and memory quota; Kubernetes schedules each admitted Job on a GPU node. The API, MCP approval flow, metrics, and completion webhooks work the same as in local mode.

1. Start with a Kubernetes cluster running NVIDIA drivers and the NVIDIA device plugin (nodes should advertise `nvidia.com/gpu`). Install [Kueue](https://kueue.sigs.k8s.io/docs/getting-started/installation/) with the `batch/job` integration and the `kueue.x-k8s.io/v1beta2` API enabled. The example assumes GPU nodes don't need additional taint tolerations and a CNI that enforces NetworkPolicy.
2. In your administrator kubeconfig context, label the GPU nodes you want in the resource flavor and apply the shared queue and team manifests:

   ```sh
   kubectl --context=GPU_CONTEXT label node GPU_NODE worldsweep.dev/gpu-pool=nvidia
   kubectl --context=GPU_CONTEXT apply -f deploy/kueue/shared/
   kubectl --context=GPU_CONTEXT apply -f deploy/kueue/teams/
   ```

   Repeat the label command for each node in the pool. `worldsweep-vision/gpu` and `worldsweep-language/gpu` share the `worldsweep-gpu` `ClusterQueue`. The example admits up to two runs total across both teams, each requesting one GPU, one CPU, and 2 GiB of memory. Set the quota to match your pool in [`deploy/kueue/shared/gpu-pool.yaml`](deploy/kueue/shared/gpu-pool.yaml). Admission reserves quota; a Job can still wait for a matching node. If upgrading from the single-namespace example, let its existing runs finish before applying the new namespace selector.

   Bind the [`worldsweep-worker` ClusterRole](deploy/kueue/shared/worker-rbac.yaml) with a **namespaced RoleBinding** for each team's worker identity:

   ```sh
   kubectl --context=GPU_CONTEXT -n worldsweep-vision create rolebinding worldsweep-worker --clusterrole=worldsweep-worker --user=VISION_WORKER_IDENTITY
   kubectl --context=GPU_CONTEXT -n worldsweep-language create rolebinding worldsweep-worker --clusterrole=worldsweep-worker --user=LANGUAGE_WORKER_IDENTITY
   ```

   Both `LocalQueue`s have weight `1`. The `ClusterQueue` opts into usage-based admission fair sharing. To make it effective, add `admissionFairSharing` to [Kueue's controller configuration](https://kueue.sigs.k8s.io/docs/concepts/admission_fair_sharing/) and roll out that configuration. For GPU-based accounting in this example, merge this block into `controller_manager_config.yaml` (or under `managerConfig.structuredOverrides` when using the current Helm chart):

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

3. Prepare the CIFAR-10 subsets as in [the local workload instructions](#execute-one-queued-run), then build and push the Linux image to a registry your GPU nodes can pull from. Use the **registry manifest digest** reported by the push (the local Docker image ID is different).

   ```sh
   docker build --platform linux/amd64 -t REGISTRY/PROJECT/cifar10-smoke:v1 workloads/cifar10-smoke
   docker push REGISTRY/PROJECT/cifar10-smoke:v1
   ```

4. Run an API and worker with a **separate Postgres database per team**. Set `WORLDSWEEP_DATABASE_URL` to that team's database in both processes. Start the API with `go run ./cmd/worldsweep -addr 127.0.0.1:8080`, then start the worker with `kubectl` on its PATH. For Vision:

   ```sh
   go run ./cmd/worldsweep -cluster-image REGISTRY/PROJECT/cifar10-smoke@sha256:DIGEST -kube-context VISION_WORKER_CONTEXT -kube-namespace worldsweep-vision -kueue-queue gpu -watch
   ```

   For Language, use its own database, worker context, and `-kube-namespace worldsweep-language`. If both APIs run on the same host, give Language a different listen address, such as `127.0.0.1:8082`, and point each MCP adapter's `WORLDSWEEP_API_URL` at its team's API. Separate databases matter because workers claim from their database's submission queue, which has no per-team routing. Without `-watch`, the worker performs one reconciliation pass and exits. Keep the same context, namespace, and queue settings across restarts to resume existing Jobs.

5. [Submit a sweep](#submit-a-six-run-local-sweep) through its `PUT` example or [use MCP](#control-a-sweep-from-an-mcp-client). The run API and MCP `get_sweep` expose `cluster.job` and `cluster.phase` (`dispatching`, `waiting_for_admission`, or `admitted`) while a run is in progress. `admitted` can include Pod scheduling or image pull time. Time waiting for Kueue quota does not consume the Job's active deadline.

   ```sh
   kubectl --context=GPU_CONTEXT -n worldsweep-vision get localqueues,workloads,jobs,pods
   kubectl --context=GPU_CONTEXT get clusterqueue worldsweep-gpu
   kubectl --context=GPU_CONTEXT -n worldsweep-vision logs job/worldsweep-RUN_ID -c train
   ```

   Jobs and Pods are retained for result collection and debugging. Delete completed Jobs after Worldsweep shows the terminal result. If a previously observed Job is removed before collection, Worldsweep records a failure instead of launching another attempt.

### Add another team to the shared GPU pool

Copy [`deploy/kueue/teams/vision.yaml`](deploy/kueue/teams/vision.yaml) to a new file under `deploy/kueue/teams/` and replace `worldsweep-vision` with the new namespace everywhere in that file. Keep the namespace label `worldsweep.dev/gpu-queue: worldsweep-gpu` and the `LocalQueue`'s `spec.clusterQueue: worldsweep-gpu`. The queue can still be called `gpu` because the name is scoped to its namespace. Apply the new file, bind the worker identity in that namespace, and run an API and worker for the team's database. The shared `ClusterQueue` manifest only needs to change if you want to change the pool's quota or policy.

## Local stack: submit, disconnect, read the result

On Windows, use Docker Desktop with WSL 2 and working NVIDIA GPU passthrough, Go 1.26+, Python 3.11+, and PowerShell. Set `WORLDSWEEP_DB_PASSWORD` in the operator terminal (reuse the original password for an existing Postgres volume). With ports 55432, 8080 and 8081 available, run from the repository root:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/local.ps1
```

This command starts Postgres, the API, a watching worker, and a local completion receiver. It builds the Go services and workload image, prepares the CIFAR-10 subsets if missing, and builds the MCP adapter on first use. On a fresh checkout the dataset download is about 170 MB and the PyTorch image is larger; only 1,024 training images and 256 validation images are used per run. To reuse a downloaded archive, add `-Archive C:\path\to\cifar-10-binary.tar.gz`. To update an existing MCP binary after code changes, rebuild it as described below.

Leave that **operator terminal** open. In a separate MCP client, ask for a preview of FP32 and FP16 at seed 7, approve the two-run plan, and close the client after receiving the sweep ID. The worker finishes without the chat. The receiver prints the result in the operator terminal and writes one text report per event to `.worldsweep/inbox/`, including the sweep ID, success count, per-run accuracy, throughput, and peak allocated memory. Retries use the same file. This inbox needs a filesystem supporting hard links (e.g. NTFS).

Ctrl+C in the operator terminal stops the API, worker, and receiver. Postgres and the report files persist. Use `docker compose stop postgres` to stop the database too. To deliver elsewhere instead of using the local inbox, run the components separately and configure the [webhook receiver](#completion-webhooks).

## Try the experiment preview

With Go 1.26 or newer, start the local API:

```sh
go run ./cmd/worldsweep
```

From another terminal at the repo root:

```sh
curl -X POST http://127.0.0.1:8080/v1/experiments/preview -H "Content-Type: application/json" --data-binary "@examples/cifar10-precision.json"
```

Use `curl.exe` in Windows PowerShell. The example returns six planned runs: FP32 and FP16 at each of three seeds. Grid values are strings, seeds are unsigned 32-bit integers, and each run requests one GPU. Previews are deterministic and limited to 256 runs per request. This endpoint expands the spec without launching a workload.

Set `OTEL_EXPORTER_OTLP_ENDPOINT` to your collector's OTLP HTTP URL (for example, `http://localhost:4318`) to export preview request traces and HTTP metrics. The API writes structured JSON logs to stderr.

## First experiment

### Control a sweep from an MCP client

Build the Go stdio adapter from the repository root: `go build -o ./bin/ ./cmd/worldsweep-mcp`. The included `opencode.json` registers that binary as the project-local `worldsweep` MCP server. Other MCP clients can launch the same binary over stdio. Set `WORLDSWEEP_API_URL` in the adapter environment to use an API other than `http://127.0.0.1:8080`. For submission, start the Postgres-backed API; for execution, start a [cluster worker](#run-on-a-kubernetes-gpu-cluster) or [local Docker worker](#execute-one-queued-run).

Ask: **“Compare FP32 and FP16 at seed 7 on the small CIFAR-10 workload. Show me the plan first.”** `preview_sweep` returns ordered runs and a `submission` object. After the researcher approves, pass that exact object to `submit_sweep`; retries reuse its ID. The fingerprint detects changes to the ID or reviewed spec. It does not authenticate a caller or constitute human approval. `get_sweep` takes the sweep ID and returns one status/metrics row per run; full artifacts remain available through the HTTP API.

From a fresh chat, ask “Find the latest sweep on this instance and compare its results.” `list_sweeps` returns instance-wide history ordered by submission time, including sweeps submitted before the tool existed. Use `get_sweep` with a returned ID for per-run metrics. The equivalent HTTP request is `GET /v1/sweeps?limit=10` (default 10; range 1–50). Standalone runs are not sweeps.

### Queue one local smoke run

`examples/cifar10-smoke.json` selects the small CNN workload: one FP32 epoch, 1,024 training images in batches of 32, and 256 held-out images. The submission API persists the plan as `queued`. The preview endpoint still works without Postgres.

From PowerShell, set `WORLDSWEEP_DB_PASSWORD` to a local development password before starting Postgres for the first time. Reuse that password with the same Docker volume.

```powershell
docker compose up -d postgres
$password = [uri]::EscapeDataString($env:WORLDSWEEP_DB_PASSWORD)
$env:WORLDSWEEP_DATABASE_URL = "postgres://worldsweep:${password}@127.0.0.1:55432/worldsweep?sslmode=disable"
go run ./cmd/worldsweep
```

Preview, review, then approve by sending the same spec with `PUT` in a second terminal:

```powershell
$api = "http://127.0.0.1:8080/v1"
$file = "examples/cifar10-smoke.json"
Invoke-RestMethod "$api/experiments/preview" -Method Post -ContentType application/json -InFile $file
$id = [guid]::NewGuid()
Invoke-RestMethod "$api/runs/$id" -Method Put -ContentType application/json -InFile $file
Invoke-RestMethod "$api/runs/$id"
```

Retry with the same ID to retrieve the original run. Reusing that ID for a different supported plan returns `409`. The Postgres-backed API test runs with `go test ./...` when `WORLDSWEEP_TEST_DATABASE_URL` points at a disposable database.

### Execute one queued run

Use Python 3.11+ to prepare the fixed subsets once. `prepare.py` verifies the official binary archive against its SHA-256 before reading it. Only the selected images go into the workload container.

```powershell
$archive = Join-Path $env:TEMP "cifar-10-binary.tar.gz"
curl.exe -fL "https://www.cs.toronto.edu/~kriz/cifar-10-binary.tar.gz" -o $archive
python workloads/cifar10-smoke/prepare.py $archive
docker build -t worldsweep/cifar10-smoke:v1 workloads/cifar10-smoke
$image = docker image inspect --format '{{.Id}}' worldsweep/cifar10-smoke:v1
go run ./cmd/worldsweep -worker-image $image
```

Run the worker with the same `WORLDSWEEP_DATABASE_URL` as the API. By default it claims at most one run and exits. Add `-watch` to keep it running in a separate terminal. It checks Postgres once per second when idle and claims the next run immediately after finishing one. Ctrl+C stops the worker. A Postgres session lock coordinates the local GPU slot. On restart, the worker checks the named container before starting or collecting it. The container enforces the submitted timeout. Terminal status, the image ID, metrics and the 256 predicted class IDs are available via `GET /v1/runs/{id}`. The stopped container remains available for `docker logs worldsweep-<run-id>`.

### Submit a six-run local sweep

`examples/cifar10-smoke-sweep.json` compares FP32 and FP16 mixed precision (autocast and gradient scaling) at seeds 7, 19, and 42. Each child uses the same 32 training batches and 256 held-out images. With the API running and the image built above:

```powershell
$file = "examples/cifar10-smoke-sweep.json"
Invoke-RestMethod "$api/experiments/preview" -Method Post -ContentType application/json -InFile $file
$sweepId = [guid]::NewGuid()
$sweep = Invoke-RestMethod "$api/sweeps/$sweepId" -Method Put -ContentType application/json -InFile $file
```

The sweep and its children are queued in one transaction. Repeat the `PUT` with the same ID and spec to retrieve the same run IDs in preview order. Start one persistent worker before or after submission:

```powershell
go run ./cmd/worldsweep -worker-image $image -watch
```

Read each run's current status and results from the API terminal:

```powershell
(Invoke-RestMethod "$api/sweeps/$sweepId").run_ids | ForEach-Object {
    Invoke-RestMethod "$api/runs/$_"
}
```

### Completion webhooks

Set `WORLDSWEEP_WEBHOOK_URL` in the **API** process to an operator-controlled HTTP(S) endpoint. Workers record a completion event in Postgres together with terminal status, even when delivery is disabled. Starting the API with a receiver configured drains pending events. Existing runs completed before the outbox was introduced are not replayed.

The receiver gets one logical `sweep.completed` event after all children finish (including failures), or `run.completed` for a standalone run. The JSON POST includes `event_id`, `type`, `resource_id`, `completed_at`, `succeeded`, `failed`, and `resource_path` relative to the API. Return `2xx` after accepting the event and deduplicate on `event_id`. Delivery is at least once. Failures retry with exponential backoff capped at five minutes; abandoned deliveries become eligible again after 30 seconds. Results are readable while delivery is pending.

Example payload for a two-run sweep with one failed child:

```json
{
  "event_id": "2c7bc285-af31-433c-9c13-1f1f631fb484",
  "type": "sweep.completed",
  "resource_id": "297a275c-4faa-4822-a5bf-e06bb3b0af87",
  "completed_at": "2026-12-08T15:04:05Z",
  "succeeded": 1,
  "failed": 1,
  "resource_path": "/v1/sweeps/297a275c-4faa-4822-a5bf-e06bb3b0af87"
}
```

A self-hosted integration needs only an HTTP receiver and the base URL of its Worldsweep API. Resolve `resource_path` against that base URL; for a sweep, read `run_ids` and fetch each `/v1/runs/{id}`. The receiver decides where to send the summary (for example, a chat message or a dashboard). The v1 dispatcher uses one destination per API deployment; receivers can forward events to multiple consumers. Webhook requests are currently unsigned, so this first version assumes a trusted receiver connection.
