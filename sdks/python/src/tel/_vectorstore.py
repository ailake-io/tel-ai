from __future__ import annotations

import asyncio
import hashlib
import inspect
import json
import math
import os
import tempfile
import threading
from pathlib import Path
from typing import Any, Callable

from pydantic import ConfigDict, create_model

from ._postgres import _PsycopgPostgresAdapter
from ._tools import Tool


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

