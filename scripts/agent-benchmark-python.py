#!/usr/bin/env python3
"""Pure Python deterministic baseline for the no-tools and parallel-tools runs."""

from __future__ import annotations

import argparse
import asyncio
import json
import platform
import time


def model_turn(messages: list[dict[str, str]], tools_enabled: bool = False) -> dict[str, object]:
    if any(message["role"] == "tool" for message in messages):
        return {"text": "ok"}
    if not tools_enabled:
        return {"text": "ok"}
    return {
        "tool_calls": [
            {"id": f"call-{index}", "name": "lookup", "arguments": json.dumps({"id": index})}
            for index in range(4)
        ]
    }


def run_no_tools() -> str:
    messages = [{"role": "user", "content": "hello"}]
    return str(model_turn(messages)["text"])


async def execute_tool(arguments: str) -> str:
    data = json.loads(arguments)
    return json.dumps({"id": data["id"], "status": "ok"}, separators=(",", ":"))


async def run_with_parallel_tools() -> str:
    messages = [{"role": "user", "content": "lookup four records"}]
    response = model_turn(messages, tools_enabled=True)
    calls = response["tool_calls"]
    results = await asyncio.gather(*(execute_tool(call["arguments"]) for call in calls))
    messages.extend({"role": "tool", "content": result} for result in results)
    return str(model_turn(messages)["text"])


async def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--iterations", type=int, required=True)
    parser.add_argument("--warmup", type=int, default=1000)
    args = parser.parse_args()
    if args.iterations <= 0 or args.warmup < 0:
        raise SystemExit("iterations must be positive and warmup cannot be negative")

    for _ in range(min(args.warmup, args.iterations)):
        run_no_tools()
        await run_with_parallel_tools()

    results: dict[str, float] = {}
    started = time.perf_counter_ns()
    for _ in range(args.iterations):
        run_no_tools()
    results["no_tools"] = (time.perf_counter_ns() - started) / args.iterations

    started = time.perf_counter_ns()
    for _ in range(args.iterations):
        await run_with_parallel_tools()
    results["parallel_tools"] = (time.perf_counter_ns() - started) / args.iterations

    print(json.dumps({"runtime": f"Python {platform.python_version()}", "results_ns_per_op": results}))


if __name__ == "__main__":
    asyncio.run(main())
