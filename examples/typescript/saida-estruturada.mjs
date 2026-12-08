import { z } from 'zod';
import { Agent, Provider } from '@tel-ai/sdk';

const agent = new Agent({
  model: process.env.TEL_MODEL ?? 'qwen2.5:3b',
  instructions: 'Resuma o texto em português. Retorne título curto e três pontos.',
  outputSchema: z.object({ titulo: z.string(), pontos: z.array(z.string()) }),
  provider: Provider.openAICompatible({
    baseURL: process.env.TEL_BASE_URL ?? 'http://localhost:11434/v1',
    name: process.env.TEL_PROVIDER ?? 'ollama',
    apiKeyEnv: process.env.TEL_API_KEY_ENV,
  }),
  maxOutputTokens: 256,
  timeout: Number(process.env.TEL_TIMEOUT_SECONDS ?? 45),
});

const result = await agent.run('O tel-ai usa um Engine Go, SDKs para Python e TypeScript, tools locais e traces.');
console.log(JSON.stringify(result.output, null, 2));
