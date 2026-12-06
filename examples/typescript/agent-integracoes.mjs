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
const researcher = new Agent({
  model,
  instructions: 'Resuma somente os fatos que receber na pergunta, sem acrescentar conhecimento externo.',
  provider,
  maxSteps: 3,
  maxOutputTokens: 256,
  timeout: 45,
});
const skills = loadSkills('examples/skills');
const searchTool = retrieverTool(searchDocuments, { topK: 2 });
console.log('Skills descobertas:', skills.map((skill) => skill.name));
console.log('Resultado direto da busca:', await searchTool.execute({ query: 'skills resumo' }));

const agent = new Agent({
  model,
  instructions: 'Em cada resposta, chame search_knowledge primeiro e passe o resultado para verificar_fato. Quando o pedido for sobre resumo, também ative a skill resumo e siga suas instruções. Não responda sem consultar os documentos.',
  provider,
  tools: [
    searchTool,
    subagentTool('verificar_fato', 'Delegue uma verificação curta.', researcher),
  ],
  skills: loadSkills('examples/skills'),
  maxDelegationDepth: 1,
  maxSteps: 6,
  maxOutputTokens: 400,
  timeout: 60,
});

const thread = agent.thread('demo-documentacao');
const onEvent = (event) => {
  if (event.type === 'tool.call') console.log('Tool chamada pelo modelo:', event.tool);
};
console.log('Primeira resposta:', (await thread.run(
  'Busque as instruções de resumo nos documentos, delegue a verificação do resultado e responda usando a skill resumo.',
  { onEvent },
)).output);
console.log('Segunda resposta:', (await thread.run(
  'Busque nos documentos onde o runtime guarda os traces, delegue a verificação e informe o local.',
  { onEvent },
)).output);
console.log('Os dois turnos foram gravados em .tel/memory.');
