from __future__ import annotations

import re
from typing import Any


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

