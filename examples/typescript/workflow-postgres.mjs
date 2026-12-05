import { WorkflowWorker } from '@tel-ai/sdk';

const validarPedido = (input) => ({ pedido_id: input.pedido_id, validado: true });
const prepararEnvio = (input, previous) => ({
  pedido_id: input.pedido_id,
  status: 'preparado',
  validacao: previous,
});

const worker = new WorkflowWorker([{
  name: 'pedido_demo',
  version: 'v1',
  steps: [validarPedido, prepararEnvio],
}], { leaseSeconds: 30, maxAttempts: 3 });

const workflowId = await worker.enqueue('pedido_demo', 'v1', { pedido_id: 'PED-123' });
while (await worker.runOnce()) { /* processa até a fila ficar vazia */ }
console.log(JSON.stringify(await worker.get(workflowId), null, 2));
