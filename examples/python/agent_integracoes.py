"""Demonstra thread/memória, subagente, RAG por função e Agent Skills."""

from __future__ import annotations

import asyncio
import os
from tel import Agent, Provider, load_skills, retriever_tool, subagent_tool


DOCUMENTOS = [
    {"id": "retencao", "text": "Os traces são gravados em .tel/runs e podem conter prompts e resultados de tools."},
    {"id": "skills", "text": "Skills são diretórios com SKILL.md e podem incluir recursos de texto."},
]


def buscar_documentos(query: str, limit: int) -> list[dict[str, str]]:
    """Substitua esta busca em memória pelo SDK do seu índice ou vector store."""
    words = set(query.lower().split())
    scored = sorted(
        DOCUMENTOS,
        key=lambda document: sum(word in document["text"].lower() for word in words),
        reverse=True,
    )
    return scored[:limit]


async def main() -> None:
    provider = Provider.openai_compatible(
        os.getenv("TEL_BASE_URL", "http://localhost:11434/v1"),
        name=os.getenv("TEL_PROVIDER", "ollama"),
        api_key_env=os.getenv("TEL_API_KEY_ENV") or None,
    )
    researcher = Agent(
        model=os.getenv("TEL_MODEL", "qwen2.5:3b"),
        instructions="Resuma somente os fatos que receber na pergunta, sem acrescentar conhecimento externo.",
        provider=provider,
        max_steps=3,
        max_output_tokens=256,
        timeout=45,
    )
    skills = load_skills("examples/skills")
    search_tool = retriever_tool(buscar_documentos, top_k=2)
    print("Skills descobertas:", [skill.name for skill in skills])
    print("Resultado direto da busca:", search_tool.execute(query="skills resumo"))

    agent = Agent(
        model=os.getenv("TEL_MODEL", "qwen2.5:3b"),
        instructions="Em cada resposta, chame search_knowledge primeiro e passe o resultado para verificar_fato. Quando o pedido for sobre resumo, também ative a skill resumo e siga suas instruções. Não responda sem consultar os documentos.",
        provider=provider,
        tools=[
            search_tool,
            subagent_tool("verificar_fato", "Delegue uma verificação curta.", researcher),
        ],
        skills=load_skills("examples/skills"),
        max_delegation_depth=1,
        max_steps=6,
        max_output_tokens=400,
        timeout=60,
    )
    thread = agent.thread("demo-documentacao")
    def show_tool_call(event: dict[str, object]) -> None:
        if event.get("type") == "tool.call":
            print("Tool chamada pelo modelo:", event.get("tool"))

    first = await thread.run(
        "Busque as instruções de resumo nos documentos, delegue a verificação do resultado e responda usando a skill resumo.",
        on_event=show_tool_call,
    )
    second = await thread.run(
        "Busque nos documentos onde o runtime guarda os traces, delegue a verificação e informe o local.",
        on_event=show_tool_call,
    )
    print("Primeira resposta:", first.output)
    print("Segunda resposta:", second.output)
    print("Os dois turnos foram gravados em .tel/memory.")


if __name__ == "__main__":
    asyncio.run(main())
