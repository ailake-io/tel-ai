#!/usr/bin/env python3
"""Compare the Go Engine with small in-memory Python and TypeScript references."""

from __future__ import annotations

import argparse
import json
import re
import subprocess
import sys
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def run_json(command: list[str]) -> dict[str, object]:
    output = subprocess.check_output(command, cwd=ROOT, text=True)
    return json.loads(output.strip().splitlines()[-1])


def go_results(iterations: int) -> tuple[dict[str, float], str]:
    output = subprocess.check_output(
        [
            "go", "test", "-run", "^$", "-bench", "^BenchmarkAgentRun(NoTools|WithParallelTools)$",
            f"-benchtime={iterations}x", "-benchmem", "./core",
        ],
        cwd=ROOT,
        text=True,
    )
    names = {"BenchmarkAgentRunNoTools": "no_tools", "BenchmarkAgentRunWithParallelTools": "parallel_tools"}
    results: dict[str, float] = {}
    allocations: list[str] = []
    for line in output.splitlines():
        match = re.match(r"^(BenchmarkAgentRun(?:NoTools|WithParallelTools))-\d+\s+\d+\s+([\d.]+)\s+ns/op(?:\s+(\d+)\s+B/op\s+(\d+)\s+allocs/op)?$", line.strip())
        if not match:
            continue
        key = names[match.group(1)]
        results[key] = float(match.group(2))
        if match.group(3) is not None:
            allocations.append(f"{key}: {match.group(3)} B/op, {match.group(4)} allocs/op")
    if set(results) != {"no_tools", "parallel_tools"}:
        raise RuntimeError(f"could not parse Go benchmark output:\n{output}")
    return results, "; ".join(allocations)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--iterations", type=int, default=10_000, help="measured runs per scenario and language")
    parser.add_argument("--warmup", type=int, default=1_000, help="warmup runs per scenario")
    args = parser.parse_args()
    if args.iterations <= 0 or args.warmup < 0:
        parser.error("iterations must be positive and warmup cannot be negative")

    go, allocations = go_results(args.iterations)
    python = run_json([sys.executable, str(ROOT / "scripts/agent-benchmark-python.py"), "--iterations", str(args.iterations), "--warmup", str(args.warmup)])
    typescript = run_json(["node", "--experimental-strip-types", str(ROOT / "scripts/agent-benchmark-typescript.mts"), "--iterations", str(args.iterations), "--warmup", str(args.warmup)])
    python_values = python["results_ns_per_op"]
    typescript_values = typescript["results_ns_per_op"]

    print(f"In-memory mock workloads; no model/network calls; {args.iterations:,} measured runs per scenario.")
    print(f"Runtimes: Go (current toolchain), {python['runtime']}, {typescript['runtime']}.")
    print()
    print("| Scenario | Go Engine (µs/op) | Python reference (µs/op) | TypeScript reference (µs/op) | Engine/Python | Engine/TS |")
    print("|---|---:|---:|---:|---:|---:|")
    for scenario, label in (("no_tools", "No tools"), ("parallel_tools", "Four parallel tools")):
        go_us = go[scenario] / 1000
        python_us = python_values[scenario] / 1000
        typescript_us = typescript_values[scenario] / 1000
        print(f"| {label} | {go_us:.3f} | {python_us:.3f} | {typescript_us:.3f} | {go[scenario] / python_values[scenario]:.2f}× | {go[scenario] / typescript_values[scenario]:.2f}× |")
    if allocations:
        print(f"\nGo allocations: {allocations}.")
    print("\nThe Python and TypeScript columns are minimal semantic references, not feature-for-feature ports of the Engine. They share the same deterministic mock responses and tool payloads, but exclude Engine validation, traces, checkpoints, and subprocess startup.")


if __name__ == "__main__":
    main()
