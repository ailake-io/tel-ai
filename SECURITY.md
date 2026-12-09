# Política de segurança

## Versões suportadas

O tel-ai está em desenvolvimento ativo (`0.x`). Correções de segurança são feitas apenas na versão mais recente publicada e em `main`.

## Como reportar uma vulnerabilidade

**Não abra uma issue pública.** Use o reporte privado do GitHub: aba **Security** do repositório → **Report a vulnerability**.

Inclua, se possível:

- componente afetado (Engine Go, SDK Python, SDK TypeScript, CLI `tel`, sandbox WASM, adapters PostgreSQL);
- versão ou commit;
- passos para reproduzir e impacto esperado.

Os mantenedores confirmam o recebimento e combinam com quem reportou o prazo de correção e de divulgação, conforme a gravidade.

## Escopo

São especialmente relevantes:

- escape do sandbox WebAssembly (acesso a host, filesystem, rede ou memória fora dos limites);
- `tel bundle verify` aceitando bundles adulterados, com arquivos fora do manifesto ou que falham a verificação SHA-256;
- vazamento de credenciais de providers em traces, checkpoints, logs ou eventos;
- injeção SQL nos adapters PostgreSQL/pgvector;
- execução de tools que exigem aprovação sem o callback de aprovação.

Fora do escopo: comportamento de modelos (prompt injection que leva o modelo a chamar tools que a aplicação expôs) e dados que a própria aplicação grava em traces locais. Veja a seção sobre retenção de traces no [README](README.md).
