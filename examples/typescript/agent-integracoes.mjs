import { Agent, Provider, loadSkills, retrieverTool, subagentTool } from '@tel-ai/sdk';

const documents = [
  { id: 'retencao', text: 'Os traces são gravados em .tel/runs e podem conter prompts e resultados de tools.' },
  { id: 'skills', text: 'Skills são diretórios com SKILL.md e podem incluir recursos de texto.' },
];

function searchDocuments(query, limit) {
  const words = query.toLowerCase().split(/\s+/);
  return [...documents]
    .sort((a, b) => words.filter((word) => b.text.toLowerCase().includes(word)).length -
      words.filter((word) => a.text.toLowerCase().includes(word)).length)
    .slice(0, limit);
}

const provider = Provider.openAICompatible({
  baseURL: process.env.TEL_BASE_URL ?? 'http://localhost:11434/v1',
  name: process.env.TEL_PROVIDER ?? 'ollama',
  apiKeyEnv: process.env.TEL_API_KEY_ENV,
});
const model = process.env.TEL_MODEL ?? 'qwen2.5:3b';
const timeout = Number(process.env.TEL_TIMEOUT_SECONDS ?? 180);
const maxSteps = Number(process.env.TEL_MAX_STEPS ?? 10);
const maxOutputTokens = Number(process.env.TEL_MAX_OUTPUT_TOKENS ?? 1024);
const researcher = new Agent({
  model,
  instructions: 'Resuma somente os fatos que receber na pergunta, sem acrescentar conhecimento externo.',
  provider,
  maxSteps,
  maxOutputTokens: 256,
  timeout,
});
const skills = loadSkills('examples/skills');
const searchTool = retrieverTool(searchDocuments, { topK: 2 });
console.log('Skills descobertas:', skills.map((skill) => skill.name));
console.log('Resultado direto da busca:', await searchTool.execute({ query: 'skills resumo' }));

const agent = new Agent({
  model,
  instructions: 'A skill, a busca e a verificação já foram executadas antes desta geração. Responda diretamente à pergunta usando as evidências no contexto. Se elas responderem à pergunta, não solicite outro documento nem repita as tools.',
  provider,
  tools: [
    searchTool,
    subagentTool('verificar_fato', 'Delegue uma verificação curta.', researcher),
  ],
  skills: loadSkills('examples/skills'),
  toolSequence: [
    { tool: 'activate_skill', arguments: { skill: 'resumo' } },
    { tool: 'search_knowledge', arguments: { query: { $ref: 'input' } } },
    { tool: 'verificar_fato', arguments: { input: { $ref: 'steps.1.output_text' } } },
  ],
  maxDelegationDepth: 1,
  maxSteps,
  maxOutputTokens,
  timeout,
});

const thread = agent.thread('demo-documentacao');
const onEvent = (event) => {
  if (event.type === 'tool.call') console.log('Tool chamada pelo modelo:', event.tool);
};
const first = await thread.run(
  'Resuma em até três frases as informações encontradas sobre a skill resumo.',
  { onEvent },
);
const second = await thread.run(
  'Qual é o caminho dos traces mencionado nos documentos? Responda diretamente com o caminho.',
  { onEvent },
);
console.log('Primeira resposta:', first.output);
console.log('Segunda resposta:', second.output);
console.log('Etapas compartilhadas — primeira resposta:', first.steps);
console.log('Etapas compartilhadas — segunda resposta:', second.steps);
console.log('Os dois turnos foram gravados em .tel/memory.');
