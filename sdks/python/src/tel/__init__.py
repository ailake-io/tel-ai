"""Python SDK for the tel-ai agent runtime."""

from __future__ import annotations

import asyncio
import base64
import hashlib
import inspect
import json
import math
import os
import platform
import re
import shutil
import threading
import sys
import tempfile
from datetime import datetime, timezone
from dataclasses import dataclass, replace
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
    region: str | None = None
    project: str | None = None
    location: str | None = None
    api_version: str | None = None
    fallbacks: tuple["ProviderFallback", ...] = ()

    @classmethod
    def with_fallbacks(cls, primary: "Provider", *fallbacks: "Provider | ProviderFallback") -> "Provider":
        """Try providers in order; ProviderFallback can map a provider model ID."""
        normalized = tuple(item if isinstance(item, ProviderFallback) else ProviderFallback(item) for item in fallbacks)
        if any(fallback.provider.fallbacks for fallback in normalized):
            raise ValueError("nested provider fallbacks are not supported")
        return replace(primary, fallbacks=(*primary.fallbacks, *normalized))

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
    def cohere(cls, *, base_url: str = "https://api.cohere.com",
               api_key_env: str | None = "COHERE_API_KEY") -> "Provider":
        return cls(protocol="cohere", name="cohere", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def mistral(cls, *, base_url: str = "https://api.mistral.ai/v1",
                api_key_env: str | None = "MISTRAL_API_KEY") -> "Provider":
        return cls(protocol="mistral", name="mistral", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def xai(cls, *, base_url: str = "https://api.x.ai/v1",
            api_key_env: str | None = "XAI_API_KEY") -> "Provider":
        return cls(protocol="xai", name="xai", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def deepseek(cls, *, base_url: str = "https://api.deepseek.com",
                 api_key_env: str | None = "DEEPSEEK_API_KEY") -> "Provider":
        return cls(protocol="deepseek", name="deepseek", base_url=base_url, api_key_env=api_key_env,
                   streaming=True, tool_calling=True, structured_output=False)

    @classmethod
    def gemini(
        cls,
        *,
        base_url: str = "https://generativelanguage.googleapis.com/v1beta",
        api_key_env: str | None = "GEMINI_API_KEY",
    ) -> "Provider":
        return cls(protocol="gemini", name="gemini", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def bedrock(cls, *, region: str | None = None) -> "Provider":
        """Configure Amazon Bedrock Converse using the AWS credential chain."""
        return cls(protocol="bedrock", name="bedrock", api_key_env=None, streaming=True,
                   region=region, tool_calling=True, structured_output=True)

    @classmethod
    def vertex(cls, *, project: str, location: str = "us-central1",
               base_url: str | None = None) -> "Provider":
        """Configure Vertex AI using Google Application Default Credentials."""
        return cls(protocol="vertex", name="vertex", base_url=base_url or "",
                   api_key_env=None, streaming=True, project=project, location=location,
                   tool_calling=True, structured_output=True)

    @classmethod
    def azure_openai(cls, base_url: str, *, api_key_env: str | None = "AZURE_OPENAI_API_KEY",
                     api_version: str | None = None) -> "Provider":
        """Configure Azure OpenAI v1 Chat Completions with api-key auth."""
        return cls(protocol="azure-openai", name="azure-openai", base_url=base_url,
                   api_key_env=api_key_env, api_version=api_version)


@dataclass(frozen=True)
class ProviderFallback:
    provider: Provider
    model: str | None = None


@dataclass(frozen=True)
class Tool:
    name: str
    description: str
    input_schema: dict[str, Any]
    input_model: type[BaseModel]
    execute: Callable[..., Any]
    subagent: "Agent | None" = None
    sandbox_module: bytes | None = None
    sandbox_config: dict[str, int] | None = None
    requires_approval: bool = False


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


def require_approval(selected: Tool) -> Tool:
    """Return a copy of a tool that must be approved before it executes."""
    return replace(selected, requires_approval=True)


class InMemoryProjectConversation:
    """Thread-safe project room shared by agents in one application process."""

    def __init__(self, max_messages: int = 10000) -> None:
        if max_messages <= 0:
            raise ValueError("max_messages must be positive")
        self._lock = threading.RLock()
        self._next_id = 0
        self._max_messages = max_messages
        self._messages: list[dict[str, Any]] = []

    def send(self, sender: str, content: str, recipient: str | None = None) -> dict[str, Any]:
        if not sender.strip() or not content.strip() or len(content.encode("utf-8")) > 64 * 1024:
            raise ValueError("project message requires a sender and content up to 64 KiB")
        with self._lock:
            self._next_id += 1
            message = {
                "id": self._next_id, "sender": sender, "content": content,
                "created_at": datetime.now(timezone.utc).isoformat(),
            }
            if recipient:
                message["recipient"] = recipient
            self._messages.append(message)
            self._messages = self._messages[-self._max_messages:]
            return dict(message)

    def read(self, reader: str, after_id: int = 0, limit: int = 50) -> list[dict[str, Any]]:
        if not reader:
            raise ValueError("reader agent ID is required")
        if not 1 <= limit <= 100:
            raise ValueError("message limit must be between 1 and 100")
        with self._lock:
            return [dict(message) for message in self._messages
                    if message["id"] > after_id and (message.get("recipient") in (None, reader) or message["sender"] == reader)][:limit]


class _PsycopgPostgresAdapter:
    def __init__(self, dsn: str, table: str, connection_factory: Any | None = None) -> None:
        if not dsn.strip():
            raise ValueError("PostgreSQL DSN is required")
        if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,62}", table):
            raise ValueError("table must be a simple SQL identifier of at most 63 characters")
        if connection_factory is None:
            try:
                import psycopg
            except ImportError as exc:
                raise RuntimeError("Install tel-ai[postgres] to use PostgreSQL adapters") from exc
            connection_factory = psycopg.connect
        self._dsn = dsn
        self._connect = connection_factory
        self._table = f'"{table}"'

    def _connection(self) -> Any:
        return self._connect(self._dsn)


class PostgresProjectConversationStore(_PsycopgPostgresAdapter):
    """Persist project-room messages using psycopg 3 and PostgreSQL."""

    def __init__(self, dsn: str, table: str = "tel_project_messages", connection_factory: Any | None = None, room_id: str = "default") -> None:
        super().__init__(dsn, table, connection_factory)
        if not room_id.strip():
            raise ValueError("project room ID is required")
        self.room_id = room_id

    def ensure_schema(self) -> None:
        with self._connection() as connection:
            connection.execute(f"""CREATE TABLE IF NOT EXISTS {self._table} (
                id bigserial PRIMARY KEY, room_id text NOT NULL DEFAULT 'default', sender text NOT NULL, recipient text,
                content text NOT NULL CHECK (octet_length(content) <= 65536),
                created_at timestamptz NOT NULL DEFAULT now())""")
            connection.execute(f"ALTER TABLE {self._table} ADD COLUMN IF NOT EXISTS room_id text NOT NULL DEFAULT 'default'")
            table_name = self._table.strip('"')
            index_name = "tel_msg_" + hashlib.sha256(table_name.encode()).hexdigest()[:10] + "_room_recipient_idx"
            connection.execute(f'CREATE INDEX IF NOT EXISTS "{index_name}" ON {self._table}(room_id, recipient, id)')

    def send(self, sender: str, content: str, recipient: str | None = None) -> dict[str, Any]:
        if not sender or not content or len(content.encode("utf-8")) > 64 * 1024:
            raise ValueError("project message requires a sender and content up to 64 KiB")
        with self._connection() as connection:
            row = connection.execute(
                f"WITH room_lock AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended(%s, 0))) "
                f"INSERT INTO {self._table}(room_id, sender, recipient, content) "
                "SELECT %s, %s, %s, %s FROM room_lock RETURNING id, sender, recipient, content, created_at",
                (self.room_id, self.room_id, sender, recipient or None, content),
            ).fetchone()
        return {"id": row[0], "sender": row[1], "recipient": row[2], "content": row[3], "created_at": row[4].isoformat()}

    def read(self, reader: str, after_id: int = 0, limit: int = 50) -> list[dict[str, Any]]:
        if not reader:
            raise ValueError("reader agent ID is required")
        if after_id < 0 or not 1 <= limit <= 100:
            raise ValueError("after_id must be non-negative and limit must be between 1 and 100")
        with self._connection() as connection:
            rows = connection.execute(
                f"SELECT id, sender, recipient, content, created_at FROM {self._table} "
                "WHERE room_id = %s AND id > %s AND (recipient IS NULL OR recipient = %s OR sender = %s) "
                "ORDER BY id LIMIT %s", (self.room_id, after_id, reader, reader, limit),
            ).fetchall()
        return [{"id": row[0], "sender": row[1], "recipient": row[2], "content": row[3], "created_at": row[4].isoformat()} for row in rows]


class PostgresVectorStore(_PsycopgPostgresAdapter):
    """Store fixed-dimension embeddings in pgvector using psycopg 3."""

    def __init__(self, dsn: str, dimension: int, table: str = "tel_vectors", connection_factory: Any | None = None) -> None:
        super().__init__(dsn, table, connection_factory)
        if not isinstance(dimension, int) or not 1 <= dimension <= 16000:
            raise ValueError("vector dimension must be between 1 and 16000")
        self.dimension = dimension

    def ensure_schema(self) -> None:
        with self._connection() as connection:
            connection.execute("CREATE EXTENSION IF NOT EXISTS vector")
            connection.execute(f"""CREATE TABLE IF NOT EXISTS {self._table} (
                id text PRIMARY KEY, text_content text NOT NULL,
                embedding vector({self.dimension}) NOT NULL,
                metadata jsonb NOT NULL DEFAULT '{{}}'::jsonb)""")
            index_hash = hashlib.sha256(f"{self._table[1:-1]}:{self.dimension}".encode()).hexdigest()[:16]
            index = f'tel_hnsw_{index_hash}'
            if self.dimension <= 2000:
                index_sql = f'CREATE INDEX IF NOT EXISTS "{index}" ON {self._table} USING hnsw (embedding vector_cosine_ops)'
            elif self.dimension <= 4000:
                index_sql = f'CREATE INDEX IF NOT EXISTS "{index}" ON {self._table} USING hnsw ((embedding::halfvec({self.dimension})) halfvec_cosine_ops)'
            else:
                index_sql = f'CREATE INDEX IF NOT EXISTS "{index}" ON {self._table} USING hnsw ((binary_quantize(embedding)::bit({self.dimension})) bit_hamming_ops)'
            connection.execute(index_sql)

    def upsert(self, records: list[dict[str, Any]]) -> None:
        seen: set[str] = set()
        for record in records:
            self._validate_record(record)
            if record["id"] in seen:
                raise ValueError(f"duplicate vector record id {record['id']!r} in upsert")
            seen.add(record["id"])
        with self._connection() as connection:
            for record in records:
                connection.execute(
                    f"INSERT INTO {self._table}(id, text_content, embedding, metadata) VALUES (%s, %s, %s::vector, %s::jsonb) "
                    "ON CONFLICT(id) DO UPDATE SET text_content=EXCLUDED.text_content, embedding=EXCLUDED.embedding, metadata=EXCLUDED.metadata",
                    (record["id"], record["text"], self._vector_literal(record["vector"]), json.dumps(record.get("metadata", {}))),
                )

    def delete(self, ids: list[str]) -> None:
        if not ids:
            return
        with self._connection() as connection:
            connection.execute(f"DELETE FROM {self._table} WHERE id = ANY(%s)", (ids,))

    def search(self, vector: list[float], top_k: int = 5, metadata_filter: dict[str, Any] | None = None) -> list[dict[str, Any]]:
        self._validate_vector(vector)
        if not 1 <= top_k <= 100:
            raise ValueError("top_k must be between 1 and 100")
        literal = self._vector_literal(vector)
        if self.dimension <= 2000:
            query = (f"SELECT id, text_content, metadata, 1 - (embedding <=> %s::vector) AS score FROM {self._table} "
                     "WHERE metadata @> %s::jsonb ORDER BY embedding <=> %s::vector LIMIT %s")
            params = (literal, json.dumps(metadata_filter or {}), literal, top_k)
        elif self.dimension <= 4000:
            query = (f"SELECT id, text_content, metadata, 1 - (embedding <=> %s::vector) AS score FROM {self._table} "
                     f"WHERE metadata @> %s::jsonb ORDER BY embedding::halfvec({self.dimension}) <=> %s::halfvec({self.dimension}) LIMIT %s")
            params = (literal, json.dumps(metadata_filter or {}), literal, top_k)
        else:
            candidate_limit = min(top_k * 10, 1000)
            query = (f"SELECT id, text_content, metadata, 1 - (embedding <=> %s::vector) AS score FROM ("
                     f"SELECT id, text_content, metadata, embedding FROM {self._table} WHERE metadata @> %s::jsonb "
                     f"ORDER BY binary_quantize(embedding)::bit({self.dimension}) <~> binary_quantize(%s::vector)::bit({self.dimension}) LIMIT %s"
                     f") AS candidates ORDER BY embedding <=> %s::vector LIMIT %s")
            params = (literal, json.dumps(metadata_filter or {}), literal, candidate_limit, literal, top_k)
        with self._connection() as connection:
            rows = connection.execute(query, params).fetchall()
        results = []
        for row in rows:
            metadata = row[2]
            if isinstance(metadata, str):
                metadata = json.loads(metadata)
            results.append({"document": {"id": row[0], "text": row[1], "metadata": metadata}, "score": float(row[3])})
        return results

    def _validate_record(self, record: dict[str, Any]) -> None:
        if not isinstance(record.get("id"), str) or not record["id"].strip() or not isinstance(record.get("text"), str) or not record["text"].strip():
            raise ValueError("vector record requires a non-empty id and text")
        self._validate_vector(record.get("vector"))
        if not isinstance(record.get("metadata", {}), dict):
            raise ValueError("vector record metadata must be an object")

    def _validate_vector(self, vector: Any) -> None:
        if not isinstance(vector, (list, tuple)) or len(vector) != self.dimension:
            raise ValueError(f"vector dimension must be {self.dimension}")
        if any(not isinstance(value, (int, float)) or not math.isfinite(value) for value in vector):
            raise ValueError("vector values must be finite numbers")
        if not any(value != 0 for value in vector):
            raise ValueError("vector cannot be zero")

    @staticmethod
    def _vector_literal(vector: list[float]) -> str:
        return "[" + ",".join(repr(float(value)) for value in vector) + "]"


def project_conversation_tools(room: Any, agent_id: str) -> list[Tool]:
    """Create send/read tools for an agent that shares the supplied project room."""
    if not agent_id.strip():
        raise ValueError("agent_id is required")
    send_input = create_model(
        "SendProjectMessageInput", recipient=(str | None, None), content=(str, ...),
        __config__=ConfigDict(extra="forbid"),
    )
    read_input = create_model(
        "ReadProjectConversationInput", after_id=(int, 0), limit=(int, 50),
        __config__=ConfigDict(extra="forbid"),
    )
    async def send_message(recipient: str | None = None, content: str = "") -> dict[str, Any]:
        if isinstance(room, PostgresProjectConversationStore):
            return await asyncio.to_thread(room.send, agent_id, content, recipient)
        result = room.send(agent_id, content, recipient)
        return await result if inspect.isawaitable(result) else result
    async def read_messages(after_id: int = 0, limit: int = 50) -> list[dict[str, Any]]:
        if isinstance(room, PostgresProjectConversationStore):
            return await asyncio.to_thread(room.read, agent_id, after_id, limit)
        result = room.read(agent_id, after_id, limit)
        return await result if inspect.isawaitable(result) else result
    return [
        Tool("send_project_message", "Send a message to one agent or broadcast to the project room.",
             send_input.model_json_schema(), send_input, send_message),
        Tool("read_project_conversation", "Read project-room messages visible to this agent.",
             read_input.model_json_schema(), read_input, read_messages),
    ]


def wasm_tool(
    name: str,
    description: str,
    input_schema: dict[str, Any],
    module_path: str | Path,
    *,
    timeout: float = 5,
    memory_pages: int = 64,
    max_input_bytes: int = 1 << 20,
    max_output_bytes: int = 1 << 20,
) -> Tool:
    """Load a capability-free WebAssembly tool for execution by the Go Engine."""
    if not name.strip() or not description.strip() or not isinstance(input_schema, dict):
        raise ValueError("WASM tools require name, description, and an object input schema")
    if not 0.001 <= timeout <= 60 or not 1 <= memory_pages <= 1024:
        raise ValueError("WASM timeout must be 1ms..60s and memory_pages 1..1024")
    if not 1 <= max_input_bytes <= 1 << 20 or not 1 <= max_output_bytes <= 1 << 20:
        raise ValueError("WASM input and output limits must be 1..1048576 bytes")
    module = Path(module_path).read_bytes()
    if not module or len(module) > 16 << 20:
        raise ValueError("WASM module must be between 1 byte and 16 MiB")
    input_model = create_model("SandboxedToolInput", __config__=ConfigDict(extra="allow"))

    def not_executed_in_sdk(**_: Any) -> None:
        raise RuntimeError("sandboxed tools must be executed by the tel Engine")

    return Tool(
        name, description, input_schema, input_model, not_executed_in_sdk,
        sandbox_module=module,
        sandbox_config={
            "timeout_millis": max(1, int(timeout * 1000)),
            "memory_pages": memory_pages,
            "max_input_bytes": max_input_bytes,
            "max_output_bytes": max_output_bytes,
        },
    )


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
            header = file.read(65536)
        name, description = _parse_skill_metadata(header, path.parent.name)
        if name in names:
            raise ValueError(f"skill {path.parent.name!r} has a duplicate name")
        names.add(name)
        skills.append(Skill(name, description, path.resolve()))
    return skills


def _parse_skill_metadata(content: str, directory_name: str) -> tuple[str, str]:
    lines = content.replace("\r\n", "\n").splitlines()
    if len(lines) < 3 or lines[0].strip() != "---":
        raise ValueError(f"skill {directory_name!r} must start with YAML frontmatter")
    try:
        end = next(index for index, line in enumerate(lines[1:], 1) if line.strip() == "---")
    except StopIteration as error:
        raise ValueError(f"skill {directory_name!r} has unterminated YAML frontmatter") from error
    fields: dict[str, str] = {}
    description_lines: list[str] = []
    description_style = ""
    collecting = False
    for line in lines[1:end]:
        if collecting:
            if not line or line.startswith((" ", "\t")):
                description_lines.append(line.strip())
                continue
            fields["description"] = _finish_yaml_block(description_lines, description_style)
            collecting = False
        stripped = line.strip()
        if not stripped or stripped.startswith("#") or ":" not in line:
            continue
        key, value = line.split(":", 1)
        key, value = key.strip(), value.strip()
        if key == "description" and value in (">", ">-", ">+", "|", "|-", "|+"):
            collecting = True
            description_style = value[0]
            description_lines = []
        elif key in ("name", "description"):
            fields[key] = _parse_yaml_string(value)
    if collecting:
        fields["description"] = _finish_yaml_block(description_lines, description_style)
    name, description = fields.get("name", ""), fields.get("description", "")
    name_chars = list(name)
    valid_name = bool(name_chars) and len(name_chars) <= 64 and name == directory_name and not name.startswith("-") and not name.endswith("-")
    previous_hyphen = False
    for char in name_chars:
        if char == "-":
            if previous_hyphen:
                valid_name = False
            previous_hyphen = True
        else:
            if not (char.islower() or char.isdecimal()):
                valid_name = False
            previous_hyphen = False
    if not valid_name:
        raise ValueError(f"skill name {name!r} must match directory {directory_name!r} and use lowercase letters, numbers, and single hyphens")
    if not description.strip() or len(description) > 1024:
        raise ValueError(f"skill {name!r} requires a description of 1 to 1024 characters")
    return name, description


def _parse_yaml_string(value: str) -> str:
    value = _strip_yaml_comment(value)
    if len(value) >= 2 and value[0] == value[-1] == '"':
        try:
            decoded = json.loads(value)
            if isinstance(decoded, str):
                return decoded
        except json.JSONDecodeError:
            pass
    if len(value) >= 2 and value[0] == value[-1] == "'":
        return value[1:-1].replace("''", "'")
    return value.strip()


def _strip_yaml_comment(value: str) -> str:
    quote = ""
    escaped = False
    index = 0
    while index < len(value):
        char = value[index]
        if quote == '"':
            if escaped:
                escaped = False
            elif char == "\\":
                escaped = True
            elif char == '"':
                quote = ""
        elif quote == "'":
            if char == "'":
                if index + 1 < len(value) and value[index + 1] == "'":
                    index += 1
                else:
                    quote = ""
        elif char in ('"', "'"):
            quote = char
        elif char == "#" and index > 0 and value[index - 1] in (" ", "\t"):
            return value[:index].rstrip()
        index += 1
    return value.strip()


def _finish_yaml_block(lines: list[str], style: str) -> str:
    if style == "|":
        return "\n".join(lines).strip()
    paragraphs: list[str] = []
    words: list[str] = []
    for line in lines:
        if not line:
            if words:
                paragraphs.append(" ".join(words))
                words = []
        else:
            words.append(line)
    if words:
        paragraphs.append(" ".join(words))
    return "\n\n".join(paragraphs)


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
        self.stream = stream
        self.max_delegation_depth = max_delegation_depth
        self.max_retries = max_retries
        self.retry_initial_backoff = retry_initial_backoff
        self.retry_max_backoff = retry_max_backoff
        self.approve_tool = approve_tool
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
        approved = False
        try:
            selected = tools[event["tool"]]
            raw_arguments = event.get("arguments") or {}
            if isinstance(raw_arguments, str):
                raw_arguments = json.loads(raw_arguments)
            arguments = selected.input_model.model_validate(raw_arguments)
            if selected.requires_approval or event.get("requires_approval", False):
                if self.approve_tool is None:
                    raise PermissionError(f"tool {selected.name!r} requires approval but no approve_tool callback is configured")
                decision = self.approve_tool({"tool": selected.name, "arguments": arguments.model_dump(), "call_id": event.get("call_id")})
                if inspect.isawaitable(decision):
                    decision = await decision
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
                )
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


class FileVectorStore:
    """Single-process local vector index using exact cosine similarity."""

    def __init__(self, path: str | Path) -> None:
        self.path = Path(path)
        self._lock = threading.RLock()
        self._records: dict[str, dict[str, Any]] = {}
        self._dimension = 0
        if self.path.exists():
            try:
                index = json.loads(self.path.read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as error:
                raise ValueError(f"could not read vector index: {error}") from error
            if index.get("version") != 1 or not isinstance(index.get("records"), list):
                raise ValueError("unsupported or invalid vector index")
            self._dimension = index.get("dimension", 0)
            if not isinstance(self._dimension, int) or self._dimension < 0 or (self._dimension == 0 and index["records"]):
                raise ValueError("vector index has an invalid dimension")
            for record in index["records"]:
                self._validate_record(record, self._dimension)
                if record["id"] in self._records:
                    raise ValueError(f"duplicate vector record id {record['id']!r}")
                self._records[record["id"]] = record

    def upsert(self, records: list[dict[str, Any]]) -> None:
        if not records:
            return
        with self._lock:
            dimension = self._dimension or len(records[0].get("vector", []))
            seen: set[str] = set()
            for record in records:
                self._validate_record(record, dimension)
                if record["id"] in seen:
                    raise ValueError(f"duplicate vector record id {record['id']!r} in upsert")
                seen.add(record["id"])
            updated = {key: self._clone_record(value) for key, value in self._records.items()}
            updated.update({record["id"]: self._clone_record(record) for record in records})
            self._write_index(dimension, updated)
            self._records, self._dimension = updated, dimension

    def delete(self, ids: list[str]) -> None:
        with self._lock:
            if not self._dimension and not self._records:
                return
            deleted = set(ids)
            updated = {key: value for key, value in self._records.items() if key not in deleted}
            self._write_index(self._dimension, updated)
            self._records = updated

    def search(self, vector: list[float], top_k: int = 5,
               metadata_filter: dict[str, str | int | float | bool | None] | None = None) -> list[dict[str, Any]]:
        if not 1 <= top_k <= 100:
            raise ValueError("top_k must be between 1 and 100")
        query_norm = self._norm(vector)
        with self._lock:
            if not self._dimension or len(vector) != self._dimension:
                raise ValueError(f"query vector dimension {len(vector)} does not match index dimension {self._dimension}")
            matches = []
            for record in self._records.values():
                metadata = record.get("metadata") or {}
                if metadata_filter and any(metadata.get(key, object()) != value for key, value in metadata_filter.items()):
                    continue
                candidate = record["vector"]
                score = sum(float(a) * float(b) for a, b in zip(vector, candidate)) / (query_norm * self._norm(candidate))
                matches.append({
                    "id": record["id"], "text": record["text"],
                    **({"metadata": record["metadata"]} if record.get("metadata") is not None else {}),
                    "score": score,
                })
            matches.sort(key=lambda item: (-item["score"], item["id"]))
            return matches[:top_k]

    @classmethod
    def _validate_record(cls, record: Any, dimension: int) -> None:
        if not isinstance(record, dict) or not isinstance(record.get("id"), str) or not record["id"].strip():
            raise ValueError("vector record requires a non-empty string id")
        if not isinstance(record.get("text"), str) or not record["text"].strip():
            raise ValueError("vector record requires non-empty text")
        vector = record.get("vector")
        if not isinstance(vector, list) or len(vector) != dimension or dimension <= 0:
            raise ValueError(f"vector dimension must be {dimension}")
        cls._norm(vector)

    @staticmethod
    def _norm(vector: list[float]) -> float:
        if not vector or any(not isinstance(value, (int, float)) or not math.isfinite(value) for value in vector):
            raise ValueError("vector values must be finite numbers")
        norm = math.hypot(*(float(value) for value in vector))
        if not math.isfinite(norm) or norm == 0:
            raise ValueError("vector norm must be greater than zero")
        return norm

    @staticmethod
    def _clone_record(record: dict[str, Any]) -> dict[str, Any]:
        return json.loads(json.dumps(record, ensure_ascii=False, allow_nan=False))

    def _write_index(self, dimension: int, records: dict[str, dict[str, Any]]) -> None:
        self.path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        index = {"version": 1, "dimension": dimension, "records": [records[key] for key in sorted(records)]}
        encoded = json.dumps(index, ensure_ascii=False, allow_nan=False, separators=(",", ":"))
        descriptor, temporary_name = tempfile.mkstemp(prefix=".tel-vectors-", suffix=".tmp", dir=self.path.parent)
        temporary = Path(temporary_name)
        try:
            with os.fdopen(descriptor, "w", encoding="utf-8") as output:
                output.write(encoded)
                output.flush()
                os.fsync(output.fileno())
            if os.name != "nt":
                os.chmod(temporary, 0o600)
            os.replace(temporary, self.path)
        finally:
            temporary.unlink(missing_ok=True)


def vector_retriever_tool(
    store: Any,
    embed: Callable[[str], Any],
    *,
    name: str = "search_knowledge",
    description: str = "Search the connected vector store.",
    top_k: int = 5,
    metadata_filter: dict[str, str | int | float | bool | None] | None = None,
) -> Tool:
    """Connect a caller-provided embedding function to a vector store."""
    async def search(query: str, limit: int) -> list[dict[str, Any]]:
        vector = embed(query)
        if inspect.isawaitable(vector):
            vector = await vector
        if isinstance(store, PostgresVectorStore):
            return await asyncio.to_thread(store.search, vector, limit, metadata_filter)
        return store.search(vector, limit, metadata_filter)

    return retriever_tool(search, name=name, description=description, top_k=top_k)


__all__ = [
    "Agent", "AgentRunError", "FileMemoryStore", "FileVectorStore", "InMemoryProjectConversation", "PostgresProjectConversationStore", "PostgresVectorStore", "Provider", "ProviderFallback", "RunResult", "Skill", "Thread", "Tool",
    "WorkflowDefinition", "WorkflowWorker", "WorkflowCancellation",
    "get_mcp_prompt", "load_skills", "project_conversation_tools", "read_mcp_resource", "require_approval", "retriever_tool", "subagent_tool", "tool", "tools_from_mcp", "vector_retriever_tool", "wasm_tool",
]
