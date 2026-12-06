# Vector store local

O tel-ai inclui um vector store embutido nos SDKs Python, TypeScript e Go. O índice é um arquivo JSON local, carregado em memória, com busca exata por similaridade de cosseno. Os três SDKs leem e escrevem o mesmo formato versionado, permitindo compartilhar o índice entre linguagens quando apenas um processo o modifica por vez.

O projeto armazena embeddings, mas não inclui um modelo para gerá-los. A aplicação fornece uma função de embedding para os documentos e para a consulta; os vetores precisam ter a mesma dimensão. O exemplo abaixo usa vetores fixos apenas para demonstrar a API.

## Python

```python
from tel import FileVectorStore, vector_retriever_tool

store = FileVectorStore(".tel/vectors/knowledge.json")
store.upsert([
    {"id": "shipping", "text": "Orders ship in two business days.",
     "vector": [0.9, 0.1], "metadata": {"source": "policy"}},
    {"id": "billing", "text": "Invoices are sent by email.",
     "vector": [0.1, 0.9], "metadata": {"source": "policy"}},
])

def embed(text: str) -> list[float]:
    return [0.9, 0.1] if "shipping" in text.lower() else [0.1, 0.9]

search = vector_retriever_tool(store, embed, top_k=3)
```

`search` pode ser passado à lista `tools` de um `Agent`. `embed` também pode ser `async`.

Para limitar a busca por metadata, passe `metadata_filter={"source": "policy"}` a `store.search(...)` ou use `metadata_filter` ao criar `vector_retriever_tool`.

## TypeScript

```typescript
import { FileVectorStore, vectorRetrieverTool } from '@tel-ai/sdk';

const store = new FileVectorStore('.tel/vectors/knowledge.json');
store.upsert([
  { id: 'shipping', text: 'Orders ship in two business days.', vector: [0.9, 0.1], metadata: { source: 'policy' } },
  { id: 'billing', text: 'Invoices are sent by email.', vector: [0.1, 0.9], metadata: { source: 'policy' } },
]);

const embed = (text: string) => text.toLowerCase().includes('shipping') ? [0.9, 0.1] : [0.1, 0.9];
const search = vectorRetrieverTool(store, embed, { topK: 3 });
const policySearch = vectorRetrieverTool(store, embed, { topK: 3, metadataFilter: { source: 'policy' } });
```

## Go

```go
store, err := tel.NewFileVectorStore(".tel/vectors/knowledge.json")
if err != nil { return err }
err = store.Upsert(ctx, []tel.VectorRecord{
    {ID: "shipping", Text: "Orders ship in two business days.", Vector: []float64{0.9, 0.1}},
    {ID: "billing", Text: "Invoices are sent by email.", Vector: []float64{0.1, 0.9}},
})
if err != nil { return err }
matches, err := store.SearchVector(ctx, []float64{0.9, 0.1}, 3)
filtered, err := store.SearchVectorFiltered(ctx, []float64{0.9, 0.1}, 3, tel.VectorMetadataFilter{"source": "policy"})
```

Para usá-lo como tool RAG, implemente `tel.Embedder` e passe `tel.VectorStoreRetriever{Store: store, Embedder: embedder}` a `tel.RetrieverTool`.

## Limites do índice local

Cada índice aceita vetores de uma dimensão fixa. O armazenamento é local, single-process e regrava o arquivo inteiro ao inserir ou remover registros; a busca percorre todos os vetores. Use uma instância escritora por arquivo. `top_k` fica entre 1 e 100. Filtros são igualdade exata nos campos de metadata e usam AND. Use um serviço externo quando precisar de escrita concorrente, shard, filtros complexos ou índices grandes.

Em sistemas POSIX, arquivos novos usam permissão `0600` e diretórios novos usam `0700`; no Windows, as permissões seguem as ACLs do diretório. O arquivo contém texto, metadata e vetores e deve ser tratado como dado da aplicação.
