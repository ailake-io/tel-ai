# Vector store local

O tel-ai inclui um vector store embutido nos SDKs Python, TypeScript e Go. O índice é um arquivo JSON local, carregado em memória, com busca exata por similaridade de cosseno. Os três SDKs leem e escrevem o mesmo formato versionado, permitindo compartilhar o índice entre linguagens quando apenas um processo o modifica por vez.

O projeto armazena embeddings, mas não inclui um modelo para gerá-los. A aplicação fornece uma função de embedding para os documentos e para a consulta; os vetores precisam ter a mesma dimensão. O exemplo abaixo usa vetores fixos apenas para demonstrar a API.

Para armazenamento compartilhado e persistente, os SDKs também incluem adapters PostgreSQL com pgvector. Informe a dimensão do embedding ao criar o store e chame `ensure_schema`/`EnsureSchema` uma vez durante a implantação. O adapter habilita a extensão `vector`, cria a tabela e escolhe uma estratégia de índice HNSW compatível com a dimensão. A conta precisa ter permissão para criar a extensão e o índice; em bancos gerenciados, habilite `vector` pelo painel do provedor antes. A criação do índice pode levar tempo e consumir memória em tabelas existentes grandes; execute `ensure_schema` durante a implantação, não no caminho de cada requisição.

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

## PostgreSQL com pgvector

Go aceita um `*sql.DB` já configurado (o projeto inclui `pgx`):

```go
store, err := tel.NewPostgresVectorStore(db, "knowledge_vectors", 1536)
if err != nil { return err }
if err := store.EnsureSchema(ctx); err != nil { return err }
matches, err := store.SearchVectorFiltered(ctx, queryEmbedding, 5, tel.VectorMetadataFilter{"source": "policy"})
```

Python usa psycopg 3, instalado com o extra opcional `pip install 'tel-ai[postgres]'`:

```python
import os
from tel import PostgresVectorStore

store = PostgresVectorStore(os.environ["DATABASE_URL"], dimension=1536)
store.ensure_schema()
store.upsert([{"id": "policy-1", "text": "...", "vector": embedding, "metadata": {"source": "policy"}}])
matches = store.search(query_embedding, top_k=5, metadata_filter={"source": "policy"})
```

TypeScript aceita um `Pool` ou `Client` compatível com `node-postgres`:

```typescript
import { Pool } from 'pg';
import { PostgresVectorStore } from '@tel-ai/sdk';

const pool = new Pool({ connectionString: process.env.DATABASE_URL });
const store = new PostgresVectorStore(pool, 1536, 'knowledge_vectors');
await store.ensureSchema();
await store.upsert([{ id: 'policy-1', text: '...', vector: embedding, metadata: { source: 'policy' } }]);
const matches = await store.search(queryEmbedding, 5, { source: 'policy' });
```

Os adapters armazenam vetores `vector` de dimensão fixa, usam distância cosseno (`<=>`) e containment JSONB para filtros de metadata. `ensure_schema` cria automaticamente um índice HNSW adequado à dimensão:

| Dimensão | Índice e busca |
|---|---|
| Até 2.000 | HNSW cosine diretamente sobre `vector`. |
| 2.001–4.000 | HNSW sobre a expressão `embedding::halfvec(d)` e ordenação em meia precisão. O score retornado continua calculado com o vetor original. |
| 4.001–16.000 | HNSW sobre `binary_quantize(embedding)` com distância de Hamming; o adapter recupera até `min(top_k × 10, 1.000)` candidatos e os reordena pela distância cosseno original. |

Todas as rotas HNSW são busca aproximada e podem trocar algum recall por latência. `halfvec` e quantização binária precisam de pgvector 0.7.0 ou posterior. Entre 2.001 e 4.000 dimensões, a meia precisão pode mudar ligeiramente a ordem dos vizinhos. Acima de 4.000, a quantização binária pode reduzir mais o recall; o reranking melhora a ordem dos candidatos, mas não recupera documentos que não entraram no conjunto inicial. Filtros de metadata também são aplicados durante a busca e podem resultar em menos de `top_k` resultados em coleções grandes ou filtros muito seletivos. HNSW usa mais memória e tem custo de criação e atualização; avalie memória, latência e recall com os embeddings e filtros reais da aplicação. A dimensão deve ser igual à produzida pelo modelo de embedding.
