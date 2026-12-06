"""Executa um workflow versionado na fila PostgreSQL compartilhada."""

from __future__ import annotations

import asyncio
import json
from tel import WorkflowDefinition, WorkflowWorker


def validar_pedido(input: dict[str, object], _previous: object) -> dict[str, object]:
    pedido_id = str(input["pedido_id"])
    return {"pedido_id": pedido_id, "validado": True}


def preparar_envio(input: dict[str, object], previous: object) -> dict[str, object]:
    return {"pedido_id": input["pedido_id"], "status": "preparado", "validacao": previous}


async def main() -> None:
    worker = WorkflowWorker(
        [WorkflowDefinition("pedido_demo", "v1", [validar_pedido, preparar_envio])],
        lease_seconds=30,
        max_attempts=3,
    )
    workflow_id = await worker.enqueue("pedido_demo", "v1", {"pedido_id": "PED-123"})
    while await worker.run_once():
        pass
    print(json.dumps(await worker.get(workflow_id), indent=2, ensure_ascii=False))


if __name__ == "__main__":
    asyncio.run(main())
