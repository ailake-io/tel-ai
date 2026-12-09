from __future__ import annotations

import asyncio
import hashlib
import json
import os
import tempfile
from pathlib import Path
from typing import TYPE_CHECKING, Any, Callable

from pydantic import BaseModel

if TYPE_CHECKING:
    from ._agent import Agent, RunResult


class FileMemoryStore:
    """Small private JSON memory store for local conversation threads."""

    def __init__(self, directory: str | os.PathLike[str] = ".tel/memory") -> None:
        self.directory = Path(directory)

    def load(self, thread_id: str) -> list[dict[str, str]]:
        path = self._path(thread_id)
        try:
            return json.loads(path.read_text(encoding="utf-8"))
        except FileNotFoundError:
            return []

    def save(self, thread_id: str, history: list[dict[str, str]]) -> None:
        self.directory.mkdir(parents=True, exist_ok=True, mode=0o700)
        if hasattr(os, "chmod"):
            os.chmod(self.directory, 0o700)
        descriptor, temporary = tempfile.mkstemp(prefix=".thread-", suffix=".tmp", dir=self.directory)
        try:
            if hasattr(os, "fchmod"):
                os.fchmod(descriptor, 0o600)
            with os.fdopen(descriptor, "w", encoding="utf-8") as file:
                json.dump(history, file, ensure_ascii=False, separators=(",", ":"))
                file.flush()
                os.fsync(file.fileno())
            os.replace(temporary, self._path(thread_id))
        finally:
            if os.path.exists(temporary):
                os.unlink(temporary)

    def _path(self, thread_id: str) -> Path:
        if not thread_id.strip():
            raise ValueError("thread_id is required")
        digest = hashlib.sha256(thread_id.encode()).hexdigest()
        return self.directory / f"{digest}.json"



class Thread:
    """A persistent conversation handle. Create one with ``agent.thread(id)``."""

    def __init__(self, agent: "Agent", thread_id: str, memory: FileMemoryStore, max_messages: int = 20) -> None:
        if not thread_id.strip() or max_messages < 2:
            raise ValueError("thread_id is required and max_messages must be at least 2")
        self.agent = agent
        self.thread_id = thread_id
        self.memory = memory
        self.max_messages = max_messages
        self._lock = asyncio.Lock()

    async def run(self, input: str, *, on_event: Callable[[dict[str, Any]], Any] | None = None) -> RunResult:
        async with self._lock:
            history = self.memory.load(self.thread_id)
            history = self._trim(history)
            result = await self.agent._run(input, on_event=on_event, history=history, thread_id=self.thread_id)
            output = result.output
            if isinstance(output, BaseModel):
                output = output.model_dump_json()
            elif not isinstance(output, str):
                output = json.dumps(output, ensure_ascii=False, separators=(",", ":"))
            history.extend(({"role": "user", "content": input}, {"role": "assistant", "content": output}))
            self.memory.save(self.thread_id, self._trim(history))
            return result

    async def resume(self, run_id: str, input: str, *, on_event: Callable[[dict[str, Any]], Any] | None = None) -> RunResult:
        """Resume a saved turn and commit its answer to this conversation."""
        async with self._lock:
            history = self._trim(self.memory.load(self.thread_id))
            result = await self.agent._run(
                input, on_event=on_event, history=history, thread_id=self.thread_id,
                resume_run_id=run_id,
            )
            output = result.output
            if isinstance(output, BaseModel):
                output = output.model_dump_json()
            elif not isinstance(output, str):
                output = json.dumps(output, ensure_ascii=False, separators=(",", ":"))
            history.extend(({"role": "user", "content": input}, {"role": "assistant", "content": output}))
            self.memory.save(self.thread_id, self._trim(history))
            return result

    def _trim(self, history: list[dict[str, str]]) -> list[dict[str, str]]:
        history = history[-self.max_messages :]
        if history and history[0]["role"] == "assistant":
            history = history[1:]
        return history

