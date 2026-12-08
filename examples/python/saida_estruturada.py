"""Pede ao modelo uma resposta validada por um schema Pydantic."""

from __future__ import annotations

import asyncio
import os
from pydantic import BaseModel
from tel import Agent, Provider


class Resumo(BaseModel):
    titulo: str
    pontos: list[str]


async def main() -> None:
    agent = Agent(
        model=os.getenv("TEL_MODEL", "qwen2.5:3b"),
        instructions="Resuma o texto em português. Retorne título curto e três pontos.",
        output_schema=Resumo,
        provider=Provider.openai_compatible(
            os.getenv("TEL_BASE_URL", "http://localhost:11434/v1"),
            name=os.getenv("TEL_PROVIDER", "ollama"),
            api_key_env=os.getenv("TEL_API_KEY_ENV") or None,
        ),
        max_output_tokens=256,
        timeout=float(os.getenv("TEL_TIMEOUT_SECONDS", "45")),
    )
    result = await agent.run("O tel-ai usa um Engine Go, SDKs para Python e TypeScript, tools locais e traces.")
    print(result.output.model_dump_json(indent=2))


if __name__ == "__main__":
    asyncio.run(main())
