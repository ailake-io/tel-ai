# Avaliações locais

`tel eval <dataset.json>` executa casos com ferramentas fixture determinísticas e compara a resposta com um valor esperado. Cada caso grava o trace normal em `.tel/runs` e recebe um `run_id` no relatório JSON.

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

`match` aceita `exact` (padrão), `contains`, `json` (igualdade estrutural, sem depender da ordem das chaves) ou `judge`. O comando escreve um relatório com total, aprovações e falhas em stdout e retorna código diferente de zero se algum caso falhar. Credenciais são lidas da variável indicada em `api_key_env`.

Ferramentas de eval recebem uma saída JSON fixa por chamada. O runner passa nome, descrição e schema ao modelo, executa a chamada com o `mock_output` e envia esse resultado ao próximo turno. Isso permite medir seleção de ferramentas e uso do resultado sem executar ações externas. O teste end-to-end roda no job Go do CI contra um servidor HTTP OpenAI-compatible local.

```json
{
  "tools": [{
    "name": "lookup_order",
    "description": "Look up a fixture order by ID.",
    "input_schema": {"type": "object", "properties": {"order_id": {"type": "string"}}, "required": ["order_id"]},
    "mock_output": {"status": "shipped", "tracking": "FIXTURE-123"}
  }]
}
```

O modo `judge` chama um segundo modelo, usando a saída esperada como referência e uma rubrica opcional. A decisão e a justificativa aparecem em `judge_reason` no relatório:

```json
{
  "model": "openai/gpt-4o-mini",
  "provider": {"type":"openrouter", "api_key_env":"OPENROUTER_API_KEY"},
  "judge": {
    "model": "openai/gpt-4o-mini",
    "provider": {"type":"openrouter", "api_key_env":"OPENROUTER_API_KEY"}
  },
  "cases": [{
    "id":"resposta-correta",
    "input":"Quanto é 2 + 2?",
    "expected":"A resposta deve ser 4.",
    "rubric":"Aceite equivalentes como 'quatro'.",
    "match":"judge"
  }]
}
```

O judge é uma segunda chamada de modelo e pode variar entre execuções; prefira critérios determinísticos quando precisar de resultados reproduzíveis. Cada caso pode escolher seu modo independentemente.
