"""Exemplo mínimo: agente Python, ferramenta local e saída estruturada."""

from __future__ import annotations

import asyncio
import os
from tel import Agent, Provider, tool


@tool
def consultar_clima(cidade: str) -> dict[str, object]:
    """Retorna um registro meteorológico de demonstração."""
    return {"cidade": cidade, "temperatura_c": 22, "condicao": "ensolarado"}


async def main() -> None:
    base_url = os.getenv("TEL_BASE_URL", "http://localhost:11434/v1")
    model = os.getenv("TEL_MODEL", "qwen2.5:3b")
    agent = Agent(
        name="assistente-clima",
        model=model,
        instructions="Você deve chamar consultar_clima antes de responder. Não invente temperaturas; use a resposta da ferramenta.",
        tools=[consultar_clima],
        required_tools=["consultar_clima"],
        provider=Provider.openai_compatible(
            base_url,
            name=os.getenv("TEL_PROVIDER", "ollama"),
            api_key_env=os.getenv("TEL_API_KEY_ENV") or None,
        ),
        max_steps=4,
        max_output_tokens=256,
        timeout=float(os.getenv("TEL_TIMEOUT_SECONDS", "45")),
        stream=True,
        max_retries=2,
    )

    result = await agent.run(
        "Chame consultar_clima para São Paulo e apresente o resultado.",
        on_event=lambda event: print(event.get("text", ""), end="", flush=True)
        if event.get("type") == "text.delta"
        else None,
    )
    print(f"\n\nResposta: {result.output}")
    print(f"Trace: {result.trace_id} ({result.steps} etapas)")


if __name__ == "__main__":
    asyncio.run(main())
