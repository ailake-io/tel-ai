from __future__ import annotations

import asyncio
import hashlib
import inspect
import threading
from datetime import datetime, timezone
from typing import Any

from pydantic import ConfigDict, create_model

from ._postgres import _PsycopgPostgresAdapter
from ._tools import Tool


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

