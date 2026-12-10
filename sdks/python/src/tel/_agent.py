from __future__ import annotations

import asyncio
import base64
import inspect
import json
import os
import platform
import shutil
import sys
from dataclasses import dataclass, field
from datetime import timedelta
from typing import Any, Callable

from pydantic import BaseModel, ConfigDict, create_model

from ._memory import FileMemoryStore, Thread
from ._providers import Provider
from ._skills import Skill
from ._tools import Tool


@dataclass
class RunResult:
    output: Any
    trace_id: str
    steps: int
    usage: dict[str, int]
    stop_reason: str | None = None
    partial: bool = False
    pending_approvals: list[dict[str, Any]] = field(default_factory=list)
    """Tool calls waiting for a human decision when stop_reason is "awaiting_approval"."""



class AgentRunError(RuntimeError):
    """Run failure carrying a checkpoint ID that can be passed to resume()."""

    def __init__(self, message: str, run_id: str | None = None):
        super().__init__(message)
        self.run_id = run_id



class Agent:
    def __init__(
        self,
        *,
        name: str = "",
        model: str,
        instructions: str,
        tools: list[Tool] | None = None,
        required_tools: list[str] | None = None,
        tool_sequence: list[dict[str, Any]] | None = None,
        output_schema: type[BaseModel] | dict[str, Any] | None = None,
        provider: Provider | None = None,
        max_steps: int = 5,
        max_output_tokens: int = 1024,
        timeout: float = 60,
        max_parallel_tools: int = 8,
        stream: bool = False,
        max_delegation_depth: int = 0,
        skills: list[Skill] | None = None,
        max_retries: int = 0,
        retry_initial_backoff: float = 0.1,
        retry_max_backoff: float = 2.0,
        approve_tool: Callable[[dict[str, Any]], Any] | None = None,
        approval_timeout: float | timedelta | None = None,
        max_tool_result_bytes: int | None = None,
        max_context_tokens: int | None = None,
    ) -> None:
        if max_steps <= 0 or max_output_tokens <= 0 or max_parallel_tools <= 0 or timeout <= 0 or max_delegation_depth < 0 or not 0 <= max_retries <= 9 or retry_initial_backoff <= 0 or retry_max_backoff < retry_initial_backoff:
            raise ValueError("max_steps, max_output_tokens, max_parallel_tools, and timeout must be positive")
        self.name = name
        self.model = model
        self.skills = skills or []
        self.instructions = instructions
        self.tools = list(tools or [])
        self.required_tools = list(required_tools or [])
        if any(not isinstance(step, dict) for step in (tool_sequence or [])):
            raise ValueError("tool_sequence must be a list of tool/arguments objects")
        self.tool_sequence = [dict(step) for step in (tool_sequence or [])]
        if any(not isinstance(name, str) or not name.strip() for name in self.required_tools) or len(set(self.required_tools)) != len(self.required_tools):
            raise ValueError("required_tools must contain unique, non-empty tool names")
        if self.skills:
            skill_map = {skill.name: skill for skill in self.skills}
            skill_input = create_model(
                "ActivateSkillInput", skill=(str, ...), resource=(str | None, None),
                __config__=ConfigDict(extra="forbid"),
            )
            def activate_skill(skill: str, resource: str | None = None) -> str:
                try:
                    selected = skill_map[skill]
                    return selected.read_resource(resource) if resource else selected.instructions()
                except KeyError as error:
                    raise ValueError(f"unknown skill {skill!r}") from error
            self.tools.append(Tool(
                "activate_skill", "Load the full instructions for a relevant skill.",
                {"type": "object", "properties": {"skill": {"type": "string", "enum": sorted(skill_map)}, "resource": {"type": "string"}}, "required": ["skill"], "additionalProperties": False},
                skill_input, activate_skill,
            ))
            catalog = "\n".join(f"- {skill.name}: {skill.description}" for skill in self.skills)
            self.instructions += f"\n\nAvailable skills (activate only when relevant using activate_skill):\n{catalog}"
        available_tools = {item.name for item in self.tools}
        missing_required = set(self.required_tools) - available_tools
        if missing_required:
            raise ValueError(f"required_tools are not configured: {', '.join(sorted(missing_required))}")
        if len(self.tool_sequence) >= max_steps:
            raise ValueError("tool_sequence must leave at least one model step")
        for index, step in enumerate(self.tool_sequence):
            if not isinstance(step.get("tool"), str) or step["tool"] not in available_tools:
                raise ValueError(f"tool_sequence step {index} references an unconfigured tool")
            if not isinstance(step.get("arguments"), dict):
                raise ValueError(f"tool_sequence step {index} arguments must be an object")
        self.output_schema = output_schema
        self.provider = provider or Provider()
        self.max_steps = max_steps
        self.max_output_tokens = max_output_tokens
        self.timeout = timeout
        self.max_parallel_tools = max_parallel_tools
        if max_tool_result_bytes is not None and max_tool_result_bytes <= 0:
            raise ValueError("max_tool_result_bytes must be positive")
        self.max_tool_result_bytes = max_tool_result_bytes
        if max_context_tokens is not None and max_context_tokens <= 0:
            raise ValueError("max_context_tokens must be positive")
        self.max_context_tokens = max_context_tokens
        self.stream = stream
        self.max_delegation_depth = max_delegation_depth
        self.max_retries = max_retries
        self.retry_initial_backoff = retry_initial_backoff
        self.retry_max_backoff = retry_max_backoff
        self.approve_tool = approve_tool
        if isinstance(approval_timeout, timedelta):
            approval_timeout = approval_timeout.total_seconds()
        if approval_timeout is not None and approval_timeout <= 0:
            raise ValueError("approval_timeout must be positive")
        self.approval_timeout = approval_timeout
        if any(item.subagent is not None for item in self.tools) and max_delegation_depth == 0:
            raise ValueError("subagent tools require max_delegation_depth > 0")

    def thread(
        self,
        thread_id: str,
        *,
        memory: FileMemoryStore | None = None,
        max_messages: int = 20,
    ) -> Thread:
        return Thread(self, thread_id, memory or FileMemoryStore(os.environ.get("TEL_MEMORY_DIR", ".tel/memory")), max_messages)

    async def run(
        self,
        input: str,
        *,
        on_event: Callable[[dict[str, Any]], Any] | None = None,
    ) -> RunResult:
        """Run the agent, executing requested tools in this Python process."""
        return await self._run(input, on_event=on_event)

    async def resume(
        self,
        run_id: str,
        *,
        on_event: Callable[[dict[str, Any]], Any] | None = None,
    ) -> RunResult:
        """Resume a checkpoint with the same tools, model, and instructions."""
        return await self._run("", on_event=on_event, resume_run_id=run_id)

    async def approve(self, run_id: str, call_id: str) -> None:
        """Approve a tool call paused with "pending"; call resume() afterwards."""
        await self._decide("approve", run_id, call_id)

    async def deny(self, run_id: str, call_id: str, reason: str = "") -> None:
        """Deny a tool call paused with "pending"; the model sees the reason on resume()."""
        await self._decide("deny", run_id, call_id, *([reason] if reason else []))

    async def _decide(self, action: str, run_id: str, call_id: str, *extra: str) -> None:
        executable = self._engine_path()
        if not executable:
            raise RuntimeError("tel engine not found; install the tel binary or set TEL_BIN")
        process = await asyncio.create_subprocess_exec(
            executable, "approval", action, run_id, call_id, *extra,
            stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE,
        )
        _, stderr = await process.communicate()
        if process.returncode != 0:
            raise RuntimeError(stderr.decode().strip() or f"tel approval {action} failed")

    async def _run(
        self,
        input: str,
        *,
        on_event: Callable[[dict[str, Any]], Any] | None = None,
        history: list[dict[str, str]] | None = None,
        delegation_depth: int = 0,
        max_delegation_depth: int | None = None,
        max_steps: int | None = None,
        max_output_tokens: int | None = None,
        thread_id: str = "",
        resume_run_id: str = "",
        run_id: str = "",
    ) -> RunResult:
        """Internal execution hook used by persistent Thread handles."""
        executable = self._engine_path()
        if not executable:
            raise RuntimeError("tel engine not found; install the tel binary or set TEL_BIN")
        schema = self.output_schema
        if isinstance(schema, type) and issubclass(schema, BaseModel):
            schema = schema.model_json_schema()
        wire_tools = []
        for item in self.tools:
            wire_tool = {
                "name": item.name,
                "description": item.description,
                "input_schema": item.input_schema,
                "delegates": item.subagent is not None,
                "requires_approval": item.requires_approval,
            }
            if item.sandbox_module is not None:
                wire_tool["sandbox_module"] = base64.b64encode(item.sandbox_module).decode("ascii")
                wire_tool["sandbox"] = item.sandbox_config or {}
            wire_tools.append(wire_tool)
        run_max_steps = min(self.max_steps, max_steps) if max_steps is not None else self.max_steps
        run_max_output_tokens = min(self.max_output_tokens, max_output_tokens) if max_output_tokens is not None else self.max_output_tokens
        if run_max_steps <= 0 or run_max_output_tokens <= 0:
            raise RuntimeError("parent agent has no remaining budget for a subagent")
        request = {
            "name": self.name,
            "model": self.model,
            "instructions": self.instructions,
            "input": input,
            "thread_id": thread_id,
            "max_steps": run_max_steps,
            "max_output_tokens": run_max_output_tokens,
            "timeout_millis": max(1, int(self.timeout * 1000)),
            "max_parallel_tools": self.max_parallel_tools,
            **({"max_tool_result_bytes": self.max_tool_result_bytes} if self.max_tool_result_bytes else {}),
            **({"max_context_tokens": self.max_context_tokens} if self.max_context_tokens else {}),
            "stream": self.stream,
            "history": history or [],
            "max_delegation_depth": max_delegation_depth if max_delegation_depth is not None else self.max_delegation_depth,
            "delegation_depth": delegation_depth,
            "max_retries": self.max_retries,
            "retry_initial_millis": max(1, int(self.retry_initial_backoff * 1000)),
            "retry_max_millis": max(1, int(self.retry_max_backoff * 1000)),
            "provider": {
                "type": self.provider.protocol,
                "name": self.provider.name,
                "base_url": self.provider.base_url,
                "api_key_env": self.provider.api_key_env,
                "capabilities": {
                    "streaming": self.provider.streaming,
                    "tool_calling": self.provider.tool_calling,
                    "structured_output": self.provider.structured_output,
                },
                "region": self.provider.region,
                "project": self.provider.project,
                "location": self.provider.location,
                "api_version": self.provider.api_version,
                "fallbacks": [
                    {
                        "type": fallback.provider.protocol, "name": fallback.provider.name,
                        "base_url": fallback.provider.base_url, "api_key_env": fallback.provider.api_key_env,
                        "capabilities": {
                            "streaming": fallback.provider.streaming,
                            "tool_calling": fallback.provider.tool_calling,
                            "structured_output": fallback.provider.structured_output,
                        },
                        "region": fallback.provider.region, "project": fallback.provider.project,
                        "location": fallback.provider.location, "api_version": fallback.provider.api_version,
                        "model": fallback.model,
                    }
                    for fallback in self.provider.fallbacks
                ],
            },
            "tools": wire_tools,
            "required_tools": self.required_tools,
            "tool_sequence": self.tool_sequence,
        }
        if schema is not None:
            request["output_schema"] = schema
        if resume_run_id:
            request["resume_run_id"] = resume_run_id
        if run_id:
            request["run_id"] = run_id
        if self.approval_timeout is not None:
            request["approval_timeout_millis"] = max(1, int(self.approval_timeout * 1000))
        process = await asyncio.create_subprocess_exec(
            executable,
            "run",
            "--stdio",
            stdin=asyncio.subprocess.PIPE,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.PIPE,
        )
        assert process.stdin and process.stdout
        process.stdin.write((json.dumps(request) + "\n").encode())
        await process.stdin.drain()
        tool_map = {item.name: item for item in self.tools}
        final: dict[str, Any] | None = None
        tool_tasks: set[asyncio.Task[None]] = set()
        run_id = resume_run_id or run_id or None
        try:
            async with asyncio.timeout(self.timeout + 1):
                async for line in process.stdout:
                    event = json.loads(line)
                    run_id = event.get("run_id", run_id)
                    if event.get("type") == "tool.call":
                        await self._emit(on_event, event)
                        task = asyncio.create_task(self._answer_tool(process, event, tool_map))
                        tool_tasks.add(task)
                        task.add_done_callback(tool_tasks.discard)
                    elif event.get("type") == "result":
                        final = event
                        break
                    else:
                        await self._emit(on_event, event)
                if tool_tasks:
                    await asyncio.gather(*tool_tasks)
        except BaseException as error:
            process.kill()
            for task in tool_tasks:
                task.cancel()
            if tool_tasks:
                await asyncio.gather(*tool_tasks, return_exceptions=True)
            await process.wait()
            if run_id and isinstance(error, TimeoutError):
                raise AgentRunError(f"agent run {run_id} timed out and can be resumed", run_id) from error
            raise
        if process.stdin:
            process.stdin.close()
        stderr = await process.stderr.read() if process.stderr else b""
        await process.wait()
        if process.returncode != 0 or final is None:
            raise AgentRunError(stderr.decode().strip() or "tel engine exited before returning a result", run_id)
        output: Any = final["output"]
        if isinstance(self.output_schema, type) and issubclass(self.output_schema, BaseModel) and final.get("stop_reason") != "awaiting_approval":
            output = self.output_schema.model_validate_json(output)
        pending = final.get("pending_approvals") or []
        return RunResult(output, final["run_id"], final["steps"], final.get("usage", {}), final.get("stop_reason"), bool(final.get("partial")), pending)

    @staticmethod
    def _engine_path() -> str | None:
        configured = os.environ.get("TEL_BIN")
        if configured:
            return configured
        machine = platform.machine().lower()
        arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine, machine)
        system = {"win32": "windows", "darwin": "darwin", "linux": "linux"}.get(sys.platform, sys.platform)
        suffix = ".exe" if system == "windows" else ""
        bundled = os.path.join(os.path.dirname(__file__), "bin", f"tel-{system}-{arch}{suffix}")
        if os.path.isfile(bundled):
            return bundled
        return shutil.which("tel")

    async def _emit(self, callback: Callable[[dict[str, Any]], Any] | None, event: dict[str, Any]) -> None:
        if callback is None:
            return
        value = callback(event)
        if inspect.isawaitable(value):
            await value

    async def _answer_tool(self, process: asyncio.subprocess.Process, event: dict[str, Any], tools: dict[str, Tool]) -> None:
        assert process.stdin
        approved = False
        try:
            selected = tools[event["tool"]]
            raw_arguments = event.get("arguments") or {}
            if isinstance(raw_arguments, str):
                raw_arguments = json.loads(raw_arguments)
            arguments = selected.input_model.model_validate(raw_arguments)
            # The Engine sends requires_approval=false for calls already approved durably.
            if event.get("requires_approval", selected.requires_approval):
                if self.approve_tool is None:
                    raise PermissionError(f"tool {selected.name!r} requires approval but no approve_tool callback is configured")
                decision = self.approve_tool({"tool": selected.name, "arguments": arguments.model_dump(), "call_id": event.get("call_id")})
                if inspect.isawaitable(decision):
                    decision = await decision
                if decision == "pending":
                    response = {"type": "tool.result", "call_id": event["call_id"], "pending": True}
                    process.stdin.write((json.dumps(response) + "\n").encode())
                    await process.stdin.drain()
                    return
                if decision is not True:
                    raise PermissionError(f"tool {selected.name!r} was denied")
                approved = True
            if selected.subagent is not None:
                depth = int(event.get("delegation_depth", 0))
                maximum = int(event.get("max_delegation_depth", self.max_delegation_depth))
                if depth > maximum:
                    raise RuntimeError(f"maximum agent delegation depth {maximum} reached")
                child = await selected.subagent._run(
                    arguments.input,
                    delegation_depth=depth,
                    max_delegation_depth=maximum,
                    max_steps=int(event.get("remaining_steps", 0)),
                    max_output_tokens=int(event.get("remaining_output_tokens", 0)),
                    run_id=event.get("child_run_id") or "",
                )
                usage = {"input_tokens": child.usage.get("input_tokens", 0), "output_tokens": child.usage.get("output_tokens", 0)}
                if child.stop_reason == "awaiting_approval":
                    response = {
                        "type": "tool.result", "call_id": event["call_id"], "pending": True,
                        "pending_approvals": child.pending_approvals, "delegated": True,
                        "steps": child.steps, "usage": usage,
                    }
                    process.stdin.write((json.dumps(response) + "\n").encode())
                    await process.stdin.drain()
                    return
                child_output = child.output.model_dump() if isinstance(child.output, BaseModel) else child.output
                response = {
                    "type": "tool.result", "call_id": event["call_id"],
                    "output": {"output": child_output, "trace_id": child.trace_id},
                    "delegated": True, "steps": child.steps,
                    "usage": {"input_tokens": child.usage.get("input_tokens", 0), "output_tokens": child.usage.get("output_tokens", 0)},
                    **({"approved": True} if approved else {}),
                }
            elif inspect.iscoroutinefunction(selected.execute):
                value = await selected.execute(**arguments.model_dump())
                response = {"type": "tool.result", "call_id": event["call_id"], "output": value, **({"approved": True} if approved else {})}
            else:
                value = await asyncio.to_thread(selected.execute, **arguments.model_dump())
                response = {"type": "tool.result", "call_id": event["call_id"], "output": value, **({"approved": True} if approved else {})}
        except Exception as error:
            response = {"type": "tool.result", "call_id": event["call_id"], "error": str(error), **({"approved": True} if approved else {})}
            if "selected" in locals() and selected.subagent is not None:
                response.update({
                    "delegated": True,
                    "steps": int(event.get("remaining_steps", 0)),
                    "usage": {"output_tokens": int(event.get("remaining_output_tokens", 0))},
                })
        process.stdin.write((json.dumps(response) + "\n").encode())
        await process.stdin.drain()



def subagent_tool(name: str, description: str, agent: Agent) -> Tool:
    """Wrap an Agent as a bounded, typed delegation tool."""
    model = create_model(f"{name.title().replace('_', '')}Input", input=(str, ...), __config__=ConfigDict(extra="forbid"))
    async def execute(input: str) -> dict[str, str]:
        return {"input": input}
    return Tool(name, description, model.model_json_schema(), model, execute, agent)

