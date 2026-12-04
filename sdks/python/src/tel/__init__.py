"""Python SDK for the tel-ai agent runtime."""

from __future__ import annotations

import asyncio
import hashlib
import inspect
import json
import os
import platform
import shutil
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable, TypeVar, get_type_hints

from pydantic import BaseModel, ConfigDict, create_model

F = TypeVar("F", bound=Callable[..., Any])


@dataclass(frozen=True)
class Provider:
    protocol: str = "openai-compatible"
    name: str = "openai-compatible"
    base_url: str = "https://api.openai.com/v1"
    api_key_env: str | None = "OPENAI_API_KEY"
    streaming: bool = True
    tool_calling: bool = True
    structured_output: bool = True

    @classmethod
    def openai_compatible(
        cls,
        base_url: str,
        *,
        name: str = "openai-compatible",
        api_key_env: str | None = None,
        streaming: bool = True,
        tool_calling: bool = True,
        structured_output: bool = True,
    ) -> "Provider":
        return cls(
            protocol="openai-compatible", name=name, base_url=base_url, api_key_env=api_key_env,
            streaming=streaming, tool_calling=tool_calling, structured_output=structured_output,
        )

    @classmethod
    def openrouter(
        cls,
        *,
        api_key_env: str | None = "OPENROUTER_API_KEY",
        base_url: str = "https://openrouter.ai/api/v1",
        streaming: bool = True,
        tool_calling: bool = True,
        structured_output: bool = True,
    ) -> "Provider":
        """Configure OpenRouter's OpenAI-compatible Chat Completions API."""
        return cls.openai_compatible(
            base_url,
            name="openrouter",
            api_key_env=api_key_env,
            streaming=streaming,
            tool_calling=tool_calling,
            structured_output=structured_output,
        )

    @classmethod
    def anthropic(
        cls,
        *,
        base_url: str = "https://api.anthropic.com",
        api_key_env: str | None = "ANTHROPIC_API_KEY",
    ) -> "Provider":
        return cls(protocol="anthropic", name="anthropic", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def gemini(
        cls,
        *,
        base_url: str = "https://generativelanguage.googleapis.com/v1beta",
        api_key_env: str | None = "GEMINI_API_KEY",
    ) -> "Provider":
        return cls(protocol="gemini", name="gemini", base_url=base_url, api_key_env=api_key_env)


@dataclass(frozen=True)
class Tool:
    name: str
    description: str
    input_schema: dict[str, Any]
    input_model: type[BaseModel]
    execute: Callable[..., Any]
    subagent: "Agent | None" = None


def tool(function: F) -> Tool:
    """Turn a typed Python function into a local agent tool."""
    hints = get_type_hints(function)
    fields: dict[str, tuple[Any, Any]] = {}
    for name, parameter in inspect.signature(function).parameters.items():
        if parameter.kind not in (inspect.Parameter.POSITIONAL_OR_KEYWORD, inspect.Parameter.KEYWORD_ONLY):
            raise TypeError("tools may only use named parameters")
        annotation = hints.get(name, str)
        default = parameter.default if parameter.default is not inspect.Parameter.empty else ...
        fields[name] = (annotation, default)
    input_model = create_model(
        f"{function.__name__.title().replace('_', '')}Input",
        __config__=ConfigDict(extra="forbid"),
        **fields,
    )
    return Tool(function.__name__, inspect.getdoc(function) or "", input_model.model_json_schema(), input_model, function)


@dataclass
class RunResult:
    output: Any
    trace_id: str
    steps: int
    usage: dict[str, int]
    stop_reason: str | None = None


class AgentRunError(RuntimeError):
    """Run failure carrying a checkpoint ID that can be passed to resume()."""

    def __init__(self, message: str, run_id: str | None = None):
        super().__init__(message)
        self.run_id = run_id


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


@dataclass(frozen=True)
class Skill:
    name: str
    description: str
    path: Path

    def instructions(self, max_bytes: int = 256_000) -> str:
        content = self.path.read_bytes()
        if len(content) > max_bytes:
            raise ValueError(f"skill {self.name!r} exceeds the {max_bytes}-byte load limit")
        return content.decode("utf-8")

    def read_resource(self, relative_path: str, max_bytes: int = 256_000) -> str:
        root = self.path.parent.resolve()
        target = (root / relative_path).resolve()
        if not target.is_relative_to(root) or target == root:
            raise ValueError("skill resource must stay inside its skill directory")
        content = target.read_bytes()
        if len(content) > max_bytes:
            raise ValueError(f"skill resource exceeds the {max_bytes}-byte load limit")
        return content.decode("utf-8")


def load_skills(directory: str | os.PathLike[str]) -> list[Skill]:
    """Discover SKILL.md metadata; full instructions load only on activation."""
    root = Path(directory).resolve()
    if not root.is_dir():
        raise ValueError(f"skills directory does not exist: {root}")
    skills: list[Skill] = []
    names: set[str] = set()
    for path in sorted(root.glob("*/SKILL.md")):
        resolved_skill_path = path.resolve()
        if not resolved_skill_path.is_relative_to(path.parent.resolve()):
            raise ValueError(f"skill file escapes its directory: {path.parent.name!r}")
        with path.open("r", encoding="utf-8") as file:
            metadata = file.read(8192).split("---", 2)
        if len(metadata) < 3 or metadata[0].strip():
            raise ValueError(f"skill {path.parent.name!r} must start with YAML frontmatter")
        fields: dict[str, str] = {}
        for line in metadata[1].splitlines():
            key, separator, value = line.partition(":")
            if separator:
                fields[key.strip()] = value.strip().strip("\"'")
        name, description = fields.get("name", ""), fields.get("description", "")
        if not name or not description or name in names:
            raise ValueError(f"skill {path.parent.name!r} needs a unique name and description")
        names.add(name)
        skills.append(Skill(name, description, path.resolve()))
    return skills


class Agent:
    def __init__(
        self,
        *,
        name: str = "",
        model: str,
        instructions: str,
        tools: list[Tool] | None = None,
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
    ) -> None:
        if max_steps <= 0 or max_output_tokens <= 0 or max_parallel_tools <= 0 or timeout <= 0 or max_delegation_depth < 0 or not 0 <= max_retries <= 9 or retry_initial_backoff <= 0 or retry_max_backoff < retry_initial_backoff:
            raise ValueError("max_steps, max_output_tokens, max_parallel_tools, and timeout must be positive")
        self.name = name
        self.model = model
        self.skills = skills or []
        self.instructions = instructions
        self.tools = list(tools or [])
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
        self.output_schema = output_schema
        self.provider = provider or Provider()
        self.max_steps = max_steps
        self.max_output_tokens = max_output_tokens
        self.timeout = timeout
        self.max_parallel_tools = max_parallel_tools
        self.stream = stream
        self.max_delegation_depth = max_delegation_depth
        self.max_retries = max_retries
        self.retry_initial_backoff = retry_initial_backoff
        self.retry_max_backoff = retry_max_backoff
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
    ) -> RunResult:
        """Internal execution hook used by persistent Thread handles."""
        executable = self._engine_path()
        if not executable:
            raise RuntimeError("tel engine not found; install the tel binary or set TEL_BIN")
        schema = self.output_schema
        if isinstance(schema, type) and issubclass(schema, BaseModel):
            schema = schema.model_json_schema()
        wire_tools = [
            {"name": item.name, "description": item.description, "input_schema": item.input_schema, "delegates": item.subagent is not None}
            for item in self.tools
        ]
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
            },
            "tools": wire_tools,
        }
        if schema is not None:
            request["output_schema"] = schema
        if resume_run_id:
            request["resume_run_id"] = resume_run_id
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
        run_id: str | None = resume_run_id or None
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
        if isinstance(self.output_schema, type) and issubclass(self.output_schema, BaseModel):
            output = self.output_schema.model_validate_json(output)
        return RunResult(output, final["run_id"], final["steps"], final.get("usage", {}), final.get("stop_reason"))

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
        try:
            selected = tools[event["tool"]]
            raw_arguments = event.get("arguments") or {}
            if isinstance(raw_arguments, str):
                raw_arguments = json.loads(raw_arguments)
            arguments = selected.input_model.model_validate(raw_arguments)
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
                )
                child_output = child.output.model_dump() if isinstance(child.output, BaseModel) else child.output
                response = {
                    "type": "tool.result", "call_id": event["call_id"],
                    "output": {"output": child_output, "trace_id": child.trace_id},
                    "delegated": True, "steps": child.steps,
                    "usage": {"input_tokens": child.usage.get("input_tokens", 0), "output_tokens": child.usage.get("output_tokens", 0)},
                }
            elif inspect.iscoroutinefunction(selected.execute):
                value = await selected.execute(**arguments.model_dump())
                response = {"type": "tool.result", "call_id": event["call_id"], "output": value}
            else:
                value = await asyncio.to_thread(selected.execute, **arguments.model_dump())
                response = {"type": "tool.result", "call_id": event["call_id"], "output": value}
        except Exception as error:
            response = {"type": "tool.result", "call_id": event["call_id"], "error": str(error)}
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


async def tools_from_mcp(client: Any) -> list[Tool]:
    """Discover MCP tools from an initialized Python MCP client/session."""
    listing = await client.list_tools()
    definitions = listing.get("tools", []) if isinstance(listing, dict) else getattr(listing, "tools", [])
    tools: list[Tool] = []
    names: set[str] = set()
    for definition in definitions:
        get = definition.get if isinstance(definition, dict) else lambda key, default=None: getattr(definition, key, default)
        name = get("name", "")
        description = get("description", "") or ""
        schema = get("inputSchema", get("input_schema", {"type": "object", "properties": {}}))
        if not name or name in names:
            raise ValueError(f"MCP tool name is missing or duplicated: {name!r}")
        if not isinstance(schema, dict) or schema.get("type", "object") != "object":
            raise ValueError(f"MCP tool {name!r} must have an object input schema")
        names.add(name)
        properties = schema.get("properties", {})
        required = set(schema.get("required", []))
        fields: dict[str, tuple[Any, Any]] = {}
        for field_name, field_schema in properties.items():
            annotation = _mcp_python_type(field_schema)
            default = ...
            if field_name not in required:
                annotation = annotation | None
                default = None
            fields[field_name] = (annotation, default)
        model = create_model(f"MCP_{name.title().replace('_', '')}Input", __config__=ConfigDict(extra="forbid"), **fields)

        async def execute(_tool_name=name, **arguments):
            response = await client.call_tool(_tool_name, arguments)
            return _mcp_result(response)

        tools.append(Tool(name, description, schema, model, execute))
    return tools


def _mcp_python_type(schema: dict[str, Any]) -> Any:
    kind = schema.get("type")
    return {
        "string": str,
        "integer": int,
        "number": float,
        "boolean": bool,
        "array": list[Any],
        "object": dict[str, Any],
    }.get(kind, Any)


def _mcp_result(response: Any) -> Any:
    get = response.get if isinstance(response, dict) else lambda key, default=None: getattr(response, key, default)
    if get("isError", get("is_error", False)):
        raise RuntimeError("MCP server returned an error")
    structured = get("structuredContent", get("structured_content"))
    if structured is not None:
        return structured
    messages = get("messages")
    if messages is not None:
        return [message.model_dump() if hasattr(message, "model_dump") else message for message in messages]
    contents = get("content", get("contents", [])) or []
    blocks = []
    for block in contents:
        block_get = block.get if isinstance(block, dict) else lambda key, default=None: getattr(block, key, default)
        text = block_get("text")
        if text is None:
            nested_content = block_get("content")
            nested_get = nested_content.get if isinstance(nested_content, dict) else lambda key, default=None: getattr(nested_content, key, default)
            text = nested_get("text") if nested_content is not None else None
        if text is not None:
            try:
                blocks.append(json.loads(text))
            except (TypeError, json.JSONDecodeError):
                blocks.append(text)
    return blocks[0] if len(blocks) == 1 else blocks


async def read_mcp_resource(client: Any, uri: str) -> Any:
    """Read one resource from an initialized MCP client/session."""
    return _mcp_result(await client.read_resource(uri))


async def get_mcp_prompt(client: Any, name: str, arguments: dict[str, Any] | None = None) -> Any:
    """Fetch one prompt template from an initialized MCP client/session."""
    return _mcp_result(await client.get_prompt(name, arguments or {}))


def retriever_tool(
    search: Callable[[str, int], Any],
    *,
    name: str = "search_knowledge",
    description: str = "Search the connected knowledge base.",
    top_k: int = 5,
) -> Tool:
    """Adapt any vector store/search SDK as a bounded retrieval tool."""
    if top_k <= 0:
        raise ValueError("top_k must be positive")
    model = create_model("RetrieverInput", query=(str, ...), __config__=ConfigDict(extra="forbid"))

    if inspect.iscoroutinefunction(search):
        async def execute(query: str) -> Any:
            return await search(query, top_k)
    else:
        def execute(query: str) -> Any:
            return search(query, top_k)

    schema = {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"], "additionalProperties": False}
    return Tool(name, description, schema, model, execute)


__all__ = [
    "Agent", "AgentRunError", "FileMemoryStore", "Provider", "RunResult", "Skill", "Thread", "Tool",
    "get_mcp_prompt", "load_skills", "read_mcp_resource", "retriever_tool", "subagent_tool", "tool", "tools_from_mcp",
]
