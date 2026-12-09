from __future__ import annotations

import asyncio
import inspect
import json
import threading
from dataclasses import dataclass
from typing import Any, Callable

from ._agent import Agent


@dataclass(frozen=True)
class WorkflowDefinition:
    """Versioned local handlers for a durable PostgreSQL workflow."""
    name: str
    version: str
    steps: list[Callable[..., Any]]
    approval_steps: tuple[int, ...] = ()



class WorkflowCancellation:
    """Cooperative cancellation token passed to workflow steps that accept it."""
    def __init__(self) -> None:
        self._event = threading.Event()

    @property
    def cancelled(self) -> bool:
        return self._event.is_set()

    def cancel(self) -> None:
        self._event.set()

    async def wait(self, timeout: float | None = None) -> bool:
        return await asyncio.to_thread(self._event.wait, timeout)



class WorkflowWorker:
    """Poll a shared tel-ai PostgreSQL queue and execute registered steps."""
    def __init__(self, definitions: list[WorkflowDefinition], *, lease_seconds: float = 30,
                 retry_delay_seconds: float = 1, max_attempts: int = 5) -> None:
        if lease_seconds <= 0 or retry_delay_seconds < 0 or max_attempts <= 0:
            raise ValueError("lease_seconds and max_attempts must be positive; retry delay cannot be negative")
        self.definitions = {(item.name, item.version): item for item in definitions}
        if len(self.definitions) != len(definitions):
            raise ValueError("workflow name/version pairs must be unique")
        for item in definitions:
            if any(type(step) is not int or step < 0 or step >= len(item.steps) for step in item.approval_steps):
                raise ValueError(f"approval_steps for {item.name}@{item.version} must reference valid zero-based step indexes")
        self.lease_seconds = lease_seconds
        self.retry_delay_seconds = retry_delay_seconds
        self.max_attempts = max_attempts

    async def enqueue(self, name: str, version: str, input: Any, *, idempotency_key: str | None = None) -> str:
        result = await self._command({"action": "enqueue", "name": name, "version": version, "input": input, "idempotency_key": idempotency_key})
        return result["id"]

    async def get(self, workflow_id: str) -> dict[str, Any]:
        return await self._command({"action": "get", "id": workflow_id})

    async def cancel(self, workflow_id: str, reason: str | None = None) -> None:
        await self._command({"action": "cancel", "id": workflow_id, "reason": reason})

    async def retry(self, workflow_id: str) -> None:
        await self._command({"action": "retry", "id": workflow_id})

    async def approve(self, workflow_id: str) -> None:
        await self._command({"action": "approve", "id": workflow_id})

    async def reject(self, workflow_id: str, reason: str | None = None) -> None:
        await self._command({"action": "reject", "id": workflow_id, "reason": reason})

    async def run_once(self) -> bool:
        claim = await self._command({"action": "claim", "lease_millis": int(self.lease_seconds * 1000)})
        if not claim.get("claimed"):
            return False
        run = claim["run"]
        definition = self.definitions.get((run["name"], run["version"]))
        if definition is None:
            await self._commit(run, failure=f"workflow definition {run['name']}@{run['version']} is unavailable", terminal=True)
            return True
        if run["step"] in definition.approval_steps and run.get("approved_step", -1) != run["step"]:
            await self._command({"action": "await_approval", "id": run["id"], "lease_token": run["lease_token"]})
            return True
        if run["step"] >= len(definition.steps):
            await self._commit(run, done=True)
            return True
        previous = run["outputs"][run["step"] - 1] if run["step"] > 0 else None
        heartbeat_stop = asyncio.Event()
        heartbeat_error: list[Exception] = []
        cancellation = WorkflowCancellation()
        async def heartbeat() -> None:
            interval = max(0.25, self.lease_seconds / 3)
            while not heartbeat_stop.is_set():
                try:
                    await asyncio.wait_for(heartbeat_stop.wait(), timeout=interval)
                    return
                except TimeoutError:
                    try:
                        await self._command({"action": "heartbeat", "id": run["id"], "lease_token": run["lease_token"], "lease_millis": int(self.lease_seconds * 1000)})
                    except Exception as error:
                        heartbeat_error.append(error)
                        cancellation.cancel()
                        return
        task = asyncio.create_task(heartbeat())
        failure = ""
        output: Any = None
        handler = definition.steps[run["step"]]
        accepts_cancel = _workflow_step_accepts_cancellation(handler)
        try:
            arguments = (run["input"], previous, cancellation) if accepts_cancel else (run["input"], previous)
            if inspect.iscoroutinefunction(handler):
                execution = asyncio.create_task(handler(*arguments))
            else:
                execution = asyncio.create_task(asyncio.to_thread(handler, *arguments))
            done, _ = await asyncio.wait({execution, task}, return_when=asyncio.FIRST_COMPLETED)
            if task in done and heartbeat_error:
                cancellation.cancel()
                execution.cancel()
                await asyncio.gather(execution, return_exceptions=True)
                raise RuntimeError("workflow lease heartbeat failed") from heartbeat_error[0]
            output = await execution
            json.dumps(output)
        except asyncio.CancelledError:
            cancellation.cancel()
            raise
        except Exception as error:
            failure = str(error) or type(error).__name__
        finally:
            heartbeat_stop.set()
            await task
        if heartbeat_error:
            raise RuntimeError("workflow lease heartbeat failed") from heartbeat_error[0]
        await self._commit(run, output=output, done=run["step"] + 1 >= len(definition.steps),
                           failure=failure, terminal=bool(failure and run["attempts"] >= self.max_attempts))
        return True

    async def run_forever(self, *, poll_interval: float = 1, stop: asyncio.Event | None = None,
                          on_error: Callable[[Exception], Any] | None = None) -> None:
        if poll_interval <= 0:
            raise ValueError("poll_interval must be positive")
        stop = stop or asyncio.Event()
        while not stop.is_set():
            try:
                worked = await self.run_once()
            except Exception as error:
                if on_error is None:
                    raise
                result = on_error(error)
                if inspect.isawaitable(result):
                    await result
                worked = False
            if not worked:
                try:
                    await asyncio.wait_for(stop.wait(), timeout=poll_interval)
                except TimeoutError:
                    pass

    async def _commit(self, run: dict[str, Any], *, output: Any = None, done: bool = False,
                      failure: str = "", terminal: bool = False) -> None:
        await self._command({"action": "commit", "id": run["id"], "lease_token": run["lease_token"],
                             "output": output, "done": done, "failure": failure, "terminal": terminal,
                             "retry_after_millis": int(self.retry_delay_seconds * 1000)})

    async def _command(self, command: dict[str, Any]) -> dict[str, Any]:
        executable = Agent._engine_path()
        if not executable:
            raise RuntimeError("tel engine not found; install the tel binary or set TEL_BIN")
        process = await asyncio.create_subprocess_exec(executable, "workflow", stdin=asyncio.subprocess.PIPE,
                                                       stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE)
        stdout, stderr = await process.communicate((json.dumps(command) + "\n").encode())
        if process.returncode != 0:
            raise RuntimeError(stderr.decode().strip() or "tel workflow command failed")
        return json.loads(stdout)



def _workflow_step_accepts_cancellation(handler: Callable[..., Any]) -> bool:
    try:
        parameters = inspect.signature(handler).parameters.values()
    except (TypeError, ValueError):
        return False
    positional = [p for p in parameters if p.kind in (p.POSITIONAL_ONLY, p.POSITIONAL_OR_KEYWORD)]
    return len(positional) >= 3 or any(p.kind == p.VAR_POSITIONAL for p in parameters)

