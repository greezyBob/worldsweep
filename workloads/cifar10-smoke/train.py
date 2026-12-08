import argparse
import json
from pathlib import Path
import time

import torch
from torch import nn


def load(name):
    records = torch.frombuffer(
        bytearray(Path(f"/smoke/{name}.bin").read_bytes()), dtype=torch.uint8
    ).reshape(-1, 3073).cuda()
    images = records[:, 1:].reshape(-1, 3, 32, 32).float().div_(255)
    return images, records[:, 0].long()


parser = argparse.ArgumentParser()
parser.add_argument("--seed", required=True, type=int)
parser.add_argument("--precision", choices=["fp32", "fp16"], default="fp32")
args = parser.parse_args()
torch.manual_seed(args.seed)
torch.backends.cudnn.allow_tf32 = False
torch.backends.cuda.matmul.allow_tf32 = False
torch.cuda.reset_peak_memory_stats()
train, labels = load("train")
validation, expected = load("validation")
model = nn.Sequential(
    nn.Conv2d(3, 16, 3, padding=1), nn.ReLU(), nn.MaxPool2d(2),
    nn.Conv2d(16, 32, 3, padding=1), nn.ReLU(), nn.AdaptiveAvgPool2d(1),
    nn.Flatten(), nn.Linear(32, 10),
).cuda()
optimizer = torch.optim.Adam(model.parameters(), lr=0.001)
mixed = args.precision == "fp16"
scaler = torch.amp.GradScaler("cuda", enabled=mixed)
torch.cuda.synchronize()
start = time.perf_counter()
for batch in torch.randperm(len(train), device="cuda").split(32):
    optimizer.zero_grad()
    with torch.autocast("cuda", dtype=torch.float16, enabled=mixed):
        loss = nn.functional.cross_entropy(model(train[batch]), labels[batch])
    scaler.scale(loss).backward()
    scaler.step(optimizer)
    scaler.update()
torch.cuda.synchronize()
duration = time.perf_counter() - start
model.eval()
with torch.inference_mode(), torch.autocast("cuda", dtype=torch.float16, enabled=mixed):
    predictions = torch.cat([model(x).argmax(1) for x in validation.split(32)])
print(json.dumps({
    "validation_accuracy": (predictions == expected).float().mean().item(),
    "training_images_per_second": len(train) / duration,
    "peak_allocated_gpu_bytes": torch.cuda.max_memory_allocated(),
    "artifacts": {"validation_predictions": predictions.tolist()},
}))
