# Decisão 0001: compatibilidade de providers

**Estado:** aceita
**Data:** 2026-12-03

## Contexto

O `tel-ai` precisa permitir que o mesmo agente use APIs hospedadas ou modelos servidos localmente, mantendo uma API de SDK curta e um caminho crítico eficiente. Os protocolos e recursos variam entre provedores; um único formato comum não deve esconder essas diferenças nem fingir suporte a recursos indisponíveis.

## Decisão

1. O Engine terá um contrato pequeno e independente de provider para geração, eventos de streaming, ferramentas, uso e erros.
2. Haverá adaptadores nativos para provedores com API própria. Anthropic Messages, Google Gemini Interactions, AWS Bedrock Converse e Vertex AI GenerateContent têm adaptadores iniciais no Engine. Azure OpenAI v1 também recebe adapter para autenticação `api-key`.
3. Haverá um adaptador OpenAI-compatible configurável por endereço base e credenciais. Isso cobre gateways e servidores locais que implementem esse protocolo.
4. Cada provider declarará capacidades. O Engine validará a solicitação antes da rede e produzirá erro explícito quando o endpoint não suportar uma capacidade pedida.
5. Campos específicos podem passar por opções tipadas/extensões do adaptador, sem contaminar a API comum do SDK.
6. Os SDKs terão um provider OpenAI-compatible simples como padrão e configuração explícita de endpoint/capacidades para endpoints locais ou gateways. Credenciais serão lidas de configuração segura/ambiente, nunca gravadas no agente ou nos traces.

## Escopo de compatibilidade

O escopo inclui APIs próprias de OpenAI, Anthropic, Gemini, Vertex AI, Azure OpenAI, Bedrock, Cohere, Mistral, xAI e DeepSeek; gateways OpenAI-compatible como OpenRouter, Groq, Together AI, Fireworks AI e Cerebras; e servidores compatíveis como Ollama, vLLM, llama.cpp e SGLang. A existência de um adapter OpenAI-compatible não equivale a um teste dedicado para cada gateway.

Compatibilidade OpenAI não significa paridade total: tool calling, streaming, JSON schema, visão e limites variam por endpoint e modelo. O Engine anuncia capacidades por adapter e rejeita recursos que o adapter não declara; capacidades ainda precisam ser verificadas para cada combinação de modelo e endpoint.

## Consequências

- O caso comum usa o mesmo SDK ao trocar de modelo ou provider.
- Endpoints OpenAI-compatible locais podem ser adicionados sem criar uma integração proprietária para cada servidor.
- Providers com contratos próprios terão algum código de adaptação e manutenção, em troca de compatibilidade de recursos mais fiel.
- Adaptadores podem ser compilados no Engine sem carregar dependências de todos os SDKs de terceiros, mantendo inicialização e memória enxutas.

## Estado atual

Os adapters nativos atuais incluem OpenAI Chat Completions, Anthropic Messages, Gemini Interactions, Bedrock Converse/ConverseStream, Vertex GenerateContent/streamGenerateContent, Azure OpenAI v1 Chat Completions, Cohere Chat v2, Mistral, xAI e DeepSeek. OpenRouter usa OpenAI-compatible. Testes locais validam os formatos de protocolo com respostas fixture; credenciais hospedadas e diferenças de modelo/região ainda requerem validação real. Consulte [integrações](../integrations.md) para configuração e limitações documentadas.

Novos adapters devem ser priorizados por diferença real de protocolo ou autenticação, com teste fixture e capacidades anunciadas. Gateways que implementam OpenAI-compatible não precisam de um adapter próprio até exigirem comportamento específico.

## Referências de protocolo local

- [Ollama: OpenAI compatibility](https://docs.ollama.com/api/openai-compatibility)
- [vLLM: OpenAI-compatible server](https://docs.vllm.ai/en/stable/serving/openai_compatible_server/)
- [llama.cpp: HTTP server](https://github.com/ggml-org/llama.cpp/blob/master/tools/server/README.md)
- [SGLang: OpenAI-compatible APIs](https://docs.sglang.ai/basic_usage/openai_api.html)
