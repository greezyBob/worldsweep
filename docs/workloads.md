# Workload contract

[Back to the lab](../README.md) · [GPU worker setup](operations.md)

## Plan a sweep

`GET /v1/workloads` lists the definitions known to the API. Each grid key is required. A sweep expands the Cartesian product of values and seeds. Keys are sorted, values keep their supplied order and seeds vary fastest. The first configuration is the baseline.

| Field | Meaning |
| --- | --- |
| `name`, `workload` | Experiment title and versioned workload name |
| `seeds`, `grid` | Unique unsigned 32-bit seeds and arrays of allowed strings |
| `gpus_per_run`, `timeout_seconds` | Zero GPUs for the built-in classifier, one for container workloads. Timeout is per run. |
| `objective`, `min_accuracy` | Maximise `accuracy` (default) or `throughput` subject to a mean accuracy floor between 0 and 1. |
| `strategy` | `grid` runs every selected combination. CPU `adaptive` requires at least three seeds and optimises accuracy. |
| `validation_seeds` | Optional CPU follow-up, one distinct new seed per initial seed. Requires a full grid with two or more configurations and a compute budget. |
| `max_compute_seconds` | Upper bound on the sum of planned timeouts, including the largest automatic validation round. |
| `gpu_hourly_usd`, `max_usd` | User-supplied rate and optional admission budget. GPU dollar limits require a positive rate. |
| `max_parallel_runs`, `admission_timeout_seconds` | Kubernetes dispatch cap and initial queue deadline. Local CPU and Docker workers each have a single slot. |
| `parent_sweep_id`, `only_ordinals` | Follow-up provenance and an increasing list of one-based positions in the full grid. Fork a full grid by removing the selection before editing dimensions. |

The CPU lab permits up to 48 initial runs and 10 seconds each. The CIFAR smoke workload permits six and 120 seconds each. Preview caps the full grid at 256 runs and 16 keys. Automatic validation fixes the learning settings of the leader and baseline and changes only the seeds. If the baseline wins, it runs once per validation seed. A manually approved retry or fork has its own budget.

**Cost model.** The planner multiplies the run count by timeout, GPUs per run and hourly price divided by 3,600. Missing GPU pricing remains unknown. The report separately totals measured training seconds when available. Neither figure includes provider billing increments, idle nodes, startup, storage, network charges or interrupted attempts. Use provider-side controls for a hard spending limit.

## Register a GPU trainer

Use the regular API and worker commands in the [operations guide](operations.md). Set `WORLDSWEEP_REGISTRY` to the same operator-controlled JSON file on both processes before startup. The private laptop launcher deliberately ignores this variable. The following definition is illustrative. Replace the digest with the immutable image you built.

```json
[
  {
    "name": "resnet-v3",
    "image": "registry.example.org/team/resnet@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "command": ["python", "/app/train.py"],
    "grid": {
      "batch": ["32", "64"],
      "precision": ["fp32", "fp16"]
    },
    "gpus": 1,
    "max_runs": 32,
    "max_timeout_seconds": 1800
  }
]
```

Use a registry digest for Kubernetes or a local `sha256:<64 hex digits>` image ID for Docker. Configure a dedicated worker with the same image. Docker images must include `/usr/bin/timeout`. The cluster example runs as UID 10001 with no network access under the supplied NetworkPolicy. Package the data with the image.

The API accepts registered names and allowlisted parameters. Workers receive an argument vector without shell expansion. For seed 7, the example invocation is `python /app/train.py --seed 7 --batch=32 --precision=fp16`.

For HTTP submission, preview the spec and PUT the returned **spec** object, including `workload_revision`. A change to the registered definition requires a new preview. Keep old images available for interrupted work.

## Return metrics and artifacts

Print one compact JSON result on the last stdout line, up to 1 MiB. The shared report expects fractional accuracy and positive sample throughput. The historical field name `training_images_per_second` is used for samples per second. Optional fields include measured training seconds, peak GPU bytes, environment metadata and small JSON artifacts.

```json
{"validation_accuracy":0.91,"training_images_per_second":1450,"training_seconds":32.2,"peak_allocated_gpu_bytes":3421000000,"environment":{"dataset":"images-v2","commit":"abc123"},"artifacts":{"confusion_matrix":[[42,4],[5,49]]}}
```

For progress, print and flush lines such as `{"epoch":3,"accuracy":0.86,"loss":0.27}`. Custom workers sample the latest 40 log lines and keep a rolling snapshot of up to 16 KiB. Sampling can miss short jobs. Plain text can appear in the dashboard or MCP, so keep secrets out of logs. Store large checkpoints externally and include stable references and checksums in the result.
