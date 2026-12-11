# Worldsweep

**One hypothesis. Many worlds.**

Run the same machine learning experiment across different settings and random seeds. Worldsweep shows you the plan before it runs, compares the results against a baseline, and can test the winner on fresh data.

Start on a laptop with the built-in CPU lab. Bring a GPU workload to Docker or Kubernetes when you need more compute.

[Quickstart](#run-your-first-experiment) · [Read the results](#what-did-we-learn) · [Connect an agent](#work-with-an-agent) · [HTTP API](#use-the-http-api) · [GPU setup](docs/operations.md) · [Custom workloads](docs/workloads.md)

![Independent validation on four synthetic datasets. Quadratic features beat linear features on every seed, with a mean gain of 41.21 percentage points.](docs/validation.svg)

## Run your first experiment

On macOS or Linux, install **Go 1.26+** and **PostgreSQL** with `initdb` and `pg_ctl` on your PATH. From the repository root, run as a regular user.

```sh
./scripts/lab.sh
```

1. Open [127.0.0.1:8080](http://127.0.0.1:8080). Choose **New experiment** and keep the CPU template.
2. Select **Review plan**. Check the baseline, settings, seeds and time budget. The default plan allows 24 initial runs and up to eight validation runs.
3. Click **Approve & run**. Watch the comparison fill in. Open a run ID to inspect its curve, weights and predictions.
4. Choose **View validation** to see whether the winner held up on four independent seeds.

The launcher builds a Go binary and starts a private Postgres instance with a Unix socket. It limits Go to two logical processors and trains **one small model at a time**. The dataset is generated locally. No GPU, Docker, Python, cloud credentials or model downloads are needed. The first Go build may fetch dependencies.

**Ctrl+C** stops the API, CPU worker and database. History survives in `.worldsweep/lab/`. If port 8080 is busy, use `WORLDSWEEP_PORT=8088 ./scripts/lab.sh`.

## What did we learn?

The [example experiment](examples/cpu.json) asks whether a classifier can tell which points lie inside a noisy circle. A linear model can draw a straight boundary. Adding squared coordinates lets the same training algorithm learn a curved boundary.

We tried three feature sets and two learning rates. Every configuration saw the same first two seeds. The worker kept the baseline and dropped candidates more than five percentage points behind the leader after the pilot. **Six of 24 planned runs were skipped.**

| Round | Seeds | Linear baseline | Quadratic leader | Paired gain |
| --- | --- | ---: | ---: | ---: |
| Search | 7, 19, 42, 61 | 55.18% | 97.75% | +42.58 pp |
| Independent validation | 101–104 | 55.18% | 96.39% | +41.21 pp |

These are measured CPU results from the included trainer. Both models used a learning rate of 0.05. Gains use unrounded values. The chart shows each validation pair. The result supports quadratic features for **this synthetic task**. Four seeds offer limited evidence about generalisation.

Each seed generates 640 training points, 128 early-stopping points and 256 held-out points. Training restores the best weights after six epochs without improvement or a maximum of 32 epochs. The run curve tracks early-stopping accuracy. The report scores the held-out points.

### Read a comparison

- **Pairs** counts successful seeds shared with the first configuration. A leader must cover all requested seeds and meet the mean accuracy floor.
- **Δ pp** is the mean accuracy difference from baseline in percentage points. **SD pp** measures how much that difference varied across seeds. A single pair has no sample SD.
- **◆** marks configurations where no other fully paired configuration is at least as good on both accuracy and throughput and better on one.
- **Pruned** means the pilot stopped further runs. **Failed** and **cancelled** runs can be retried in a linked sweep. The original records remain intact.

To try another question, fork the plan, remove `validation_seeds`, set `strategy` to `grid` and change `objective` to `throughput`. Which configuration is fastest above the accuracy floor? Treat timings from tiny laptop runs as noisy.

## Compare GPU allocation policies

Open [Compute](http://127.0.0.1:8080/#/compute) in the running lab. Select a policy, step through events and click a GPU to see which job holds it. Try **Add 4 A100s** and **Compare policies** with the same seed to see how extra capacity affects the same jobs. Quotas stay fixed until you edit them.

For a smaller example, replay [three jobs on two GPUs](examples/allocation.json) through the API.

```sh
curl -fsS http://127.0.0.1:8080/v1/simulations \
  -H 'Content-Type: application/json' \
  --data-binary @examples/allocation.json
```

Vision has two hour-long jobs ready at minute zero. Language has an urgent ten-minute job arriving at minute ten. Each team has a quota of one GPU.

| Policy | Language starts | All jobs finish | What happens |
| --- | ---: | ---: | --- |
| Strict quotas | 10 min | 120 min | Vision runs one job at a time. |
| Borrow idle GPUs | 60 min | 70 min | Vision uses both GPUs and Language waits for one to free up. |
| Priority reclaim | 10 min | 70 min | Language takes back a GPU. Vision resumes its interrupted job at minute 20. |

All three use 130 GPU-minutes and cost a simulated $6.50. The model charges for busy time only, assumes one GPU per job and treats checkpoints as instantaneous. Average wait covers time to first start for jobs that started. Set `budget_cents` to cap spending or leave it at zero for unlimited time. The simulator runs in memory without submitting jobs or contacting Kueue.

## Work with an agent

Keep the lab running. Build the local MCP adapter in another terminal.

```sh
go build -p 1 -o ./bin/ ./cmd/worldsweep-mcp
```

Point your MCP client at `./bin/worldsweep-mcp` over stdio. See [opencode.json](opencode.json). The adapter defaults to `http://127.0.0.1:8080`. Override it with `WORLDSWEEP_API_URL`.

> Use Worldsweep to compare linear and quadratic features at learning rate 0.05. Use CPU seeds 7, 19 and 42. Reserve seeds 101, 102 and 103 for validation. Allow three seconds per run and 36 compute seconds total. Show me the plan and wait for approval.

| Task | MCP tools |
| --- | --- |
| Discover and estimate | `list_workloads`, `preview_sweep` |
| Start or stop work | `submit_sweep`, `cancel_sweep` |
| Recover context after closing chat | `list_sweeps`, `get_sweep` |
| Inspect a run | `get_training_metrics`, `get_run_logs` |
| Prepare a new plan | `fork_sweep`, `retry_failed_runs`, `suggest_next_experiment` |

The last three tools return previews. Only submission queues a new plan. An approved CPU plan with `validation_seeds` can launch one extra round automatically. A failed or cancelled initial round, or a result below the floor, prevents that launch.

## Use the HTTP API

With the lab running, inspect the plan first.

```sh
api=http://127.0.0.1:8080/v1
curl -fsS "$api/experiments/preview" -H 'Content-Type: application/json' \
  --data-binary @examples/cpu.json
```

After review, use a fresh UUID. Reuse it with the same spec for safe retries. Changing the plan under an existing ID returns HTTP 409.

```sh
id=$(uuidgen)
curl -fsS -X PUT "$api/sweeps/$id" -H 'Content-Type: application/json' \
  --data-binary @examples/cpu.json
curl -fsS "$api/sweeps/$id/report"
```

| Endpoint under `/v1` | Purpose |
| --- | --- |
| `GET /workloads` | Read supported parameters and limits. Worker availability is separate. |
| `GET /sweeps?limit=10` | List recent sweeps and status counts. |
| `GET /sweeps/{id}` | Recover the approved plan and ordered run IDs. |
| `GET /sweeps/{id}/report` | Fetch comparisons, metrics, failures and any validation link in one snapshot. |
| `GET /runs/{id}` | Inspect a run, environment, available logs, curve and artifacts. |
| `POST /sweeps/{id}/cancel` | Cancel queued runs and ask workers to stop active runs. Cancel a linked validation sweep separately if already started. |
| `GET /sweeps/{id}/followup?mode=retry` | Prepare a new spec. Also accepts `fork` and `validate`. |
| `PUT /runs/{id}` | Queue one standalone run. |

The HTTP API is intended for trusted clients. Keep it on loopback or behind authenticated access. Direct HTTP submission does not verify human approval.

## Go further

| Goal | Start here |
| --- | --- |
| Use an existing Postgres database | Set `WORLDSWEEP_DATABASE_URL` and run `go run ./cmd/worldsweep -cpu`. Omit `-cpu` for an API with separate GPU workers. |
| Preview without a database | Run `go run ./cmd/worldsweep` with the database variable unset. Only health, workload discovery and preview are available. |
| Run a GPU smoke test | [Docker and Kubernetes guide](docs/operations.md) · [CIFAR-10 example](examples/cifar10-smoke-sweep.json) |
| Register your own trainer | [Workload contract, budgets and outputs](docs/workloads.md) |
| Operate the service | [Completion delivery](docs/operations.md#completion-and-delivery) · [Team queues](docs/operations.md#how-kueue-shares-the-gpu-pool) · [Telemetry](docs/operations.md#operational-telemetry) |

## Develop and test

The [planner](internal/experiment/) expands a grid in stable order. The [API](internal/api/) stores the sweep and its runs in one [Postgres transaction](internal/runstore/sweep.go). [Workers](internal/worker/) execute the plan. [Analysis](internal/results/analysis.go) supplies the same comparisons to the dashboard, MCP and completion inbox.

```sh
go test -p 1 ./...
go vet ./...
```

Set `WORLDSWEEP_TEST_DATABASE_URL` to a **disposable Postgres database** for the integration suite. Without it, database tests skip. The [CI workflow](.github/workflows/test.yml) provides Postgres and enables the race detector. No test needs a GPU or a live cluster.
