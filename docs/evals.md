# Avaliações locais

`tel eval <dataset.json>` executa casos sem ferramentas locais e compara a resposta com um valor esperado. Cada caso grava o trace normal em `.tel/runs` e recebe um `run_id` no relatório JSON.

```json
{
  "model": "gemini-3.8-flash",
  "instructions": "Responda com uma palavra.",
  "provider": {
    "type": "gemini",
    "api_key_env": "GEMINI_API_KEY"
  },
  "max_steps": 2,
  "max_output_tokens": 64,
  "cases": [
    { "id": "capital", "input": "Capital da França?", "expected": "Paris", "match": "contains" },
    { "id": "structured", "input": "Responda o número 2 em JSON.", "expected": "{\"answer\":2}", "match": "json" }
  ]
}
```

`match` aceita `exact` (padrão), `contains` ou `json` (igualdade estrutural, sem depender da ordem das chaves). O comando escreve um relatório com total, aprovações e falhas em stdout e retorna código diferente de zero se algum caso falhar. Credenciais são lidas da variável indicada em `api_key_env`. A versão inicial não executa ferramentas dentro do runner de evals.
