# Contribuindo

## Branches

- `main` contém a versão estável e recebe mudanças somente por pull request.
- `develop` é a branch de integração e deve receber todo o desenvolvimento.
- Crie branches de trabalho a partir de `develop` e abra pull requests para `develop`.
- Quando uma entrega estiver concluída e validada, abra um pull request de `develop` para `main`.

## Validação local

Antes de abrir um pull request, rode as mesmas verificações do CI:

```sh
go test -race ./...
go vet ./...
go mod tidy -diff
go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./...
python -m venv .venv
. .venv/bin/activate
python -m pip install -e ./sdks/python
python -m unittest discover -s sdks/python/tests -v
pip install ruff==0.15.1 && ruff check --config sdks/python/pyproject.toml sdks/python scripts
cd sdks/typescript && npm ci && npx tsc --noEmit -p . && npm test
```

O CI executa testes em Go, Python e TypeScript e valida o empacotamento dos SDKs. Falhas precisam ser resolvidas antes de promover `develop` para `main`.

## Releases

Depois que a mudança estiver em `main`, publique uma tag semântica no formato `vMAJOR.MINOR.PATCH`. A GitHub Action compila os binários do Engine para Linux, macOS e Windows em amd64/arm64, gera as wheels Python e o pacote npm, calcula checksums e anexa os artefatos a um GitHub Release.

Depois do GitHub Release, os jobs `publish-pypi` e `publish-npm` publicam `tel-ai` no PyPI e `@tel-ai/sdk` no npm por Trusted Publishing (OIDC), sem tokens no repositório. Tags com sufixo de pré-release (`v0.2.0-rc.1`) publicam no npm com a dist-tag `next`.

Configuração única, antes do primeiro release:

1. No GitHub, crie os environments `pypi` e `npm` (Settings → Environments). Adicione revisores obrigatórios se quiser aprovar cada publicação manualmente.
2. No PyPI, registre um trusted publisher para o projeto `tel-ai`: owner `ailake-io`, repositório `tel-ai`, workflow `ci.yml`, environment `pypi`.
3. No npm, crie o escopo `@tel-ai` e configure um trusted publisher para `@tel-ai/sdk` com o mesmo repositório, workflow `ci.yml` e environment `npm`.

Atualize o [`CHANGELOG.md`](CHANGELOG.md) antes de criar a tag.
