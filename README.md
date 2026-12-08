# Worldsweep

**One hypothesis. Many worlds.**

Worldsweep is an agent-first scheduler for GPU experiments. The goal is for an agent to turn a research question into a reviewable plan, submit the runs, and deliver the results asynchronously.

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

Run the same small CIFAR-10 training sweep on a local RTX 3070 Ti and a short-lived cloud GPU. Compare validation accuracy, training throughput, and peak allocated GPU memory. Use Go for the API and worker, and PyTorch inside the workload image.

Build order: persist an approved plan, execute one container at a time, capture results and notify the researcher, then validate the same image on a rented GPU. OpenCode will use the same planning and submission contract over MCP. Kubernetes and Kueue can provide shared queue admission once the local execution path works.
