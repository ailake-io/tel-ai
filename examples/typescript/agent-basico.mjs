import { z } from 'zod';
import { Agent, Provider, tool } from '@tel-ai/sdk';

const baseURL = process.env.TEL_BASE_URL ?? 'http://localhost:11434/v1';
const model = process.env.TEL_MODEL ?? 'qwen2.5:3b';

const consultarClima = tool({
  name: 'consultar_clima',
  description: 'Retorna um registro meteorológico de demonstração.',
  input: z.object({ cidade: z.string() }),
  execute: async ({ cidade }) => ({ cidade, temperatura_c: 22, condicao: 'ensolarado' }),
});

const agent = new Agent({
  name: 'assistente-clima',
  model,
  instructions: 'Você deve chamar consultar_clima antes de responder. Não invente temperaturas; use a resposta da ferramenta.',
  tools: [consultarClima],
  requiredTools: ['consultar_clima'],
  provider: Provider.openAICompatible({
    baseURL,
    name: process.env.TEL_PROVIDER ?? 'ollama',
    apiKeyEnv: process.env.TEL_API_KEY_ENV,
  }),
  maxSteps: 4,
  maxOutputTokens: 256,
  timeout: Number(process.env.TEL_TIMEOUT_SECONDS ?? 45),
  stream: true,
  maxRetries: 2,
});

const result = await agent.run('Chame consultar_clima para São Paulo e apresente o resultado.', {
  onEvent: (event) => {
    if (event.type === 'text.delta') process.stdout.write(event.text ?? '');
  },
});
console.log('\n\nResposta:', result.output);
console.log(`Trace: ${result.traceId} (${result.steps} etapas)`);
