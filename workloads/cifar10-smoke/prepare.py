"""Prepare fixed, disjoint train/validation subsets for the smoke image."""

import hashlib
from pathlib import Path
import sys
import tarfile

archive = Path(sys.argv[1])
with archive.open("rb") as source:
    if hashlib.file_digest(source, "sha256").hexdigest() != (
        "c4a38c50a1bc5f3a1c5537f2155ab9d68f9f25eb1ed8d9ddda3db29a59bca1dd"
    ):
        raise ValueError("CIFAR-10 binary archive checksum mismatch")

with tarfile.open(archive, "r:gz") as data:
    batch = data.extractfile("cifar-10-batches-bin/data_batch_1.bin")
    for name, count in [("train", 1024), ("validation", 256)]:
        subset = batch.read(count * 3073)
        if len(subset) != count * 3073:
            raise ValueError("incomplete CIFAR-10 batch")
        Path(__file__).with_name(f"{name}.bin").write_bytes(subset)
