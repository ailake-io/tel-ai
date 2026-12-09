import { fromJSONSchema } from 'zod';
import type { ToolDefinition } from './tools.js';

export interface MCPClientLike {
  listTools(): Promise<{ tools: Array<{ name: string; description?: string; inputSchema?: Record<string, unknown> }> }>;
  callTool(request: { name: string; arguments: Record<string, unknown> }): Promise<unknown>;
  readResource?(request: { uri: string }): Promise<unknown>;
  getPrompt?(request: { name: string; arguments?: Record<string, unknown> }): Promise<unknown>;
}

export async function toolsFromMCP(client: MCPClientLike): Promise<ToolDefinition[]> {
  const listing = await client.listTools();
  const names = new Set<string>();
  return listing.tools.map((definition) => {
    if (!definition.name || names.has(definition.name)) throw new Error(`MCP tool name is missing or duplicated: ${definition.name}`);
    names.add(definition.name);
    const input = fromJSONSchema((definition.inputSchema ?? { type: 'object', properties: {} }) as never);
    return {
      name: definition.name,
      description: definition.description ?? '',
      input,
      execute: async (arguments_: Record<string, unknown>) => mcpResult(
        await client.callTool({ name: definition.name, arguments: arguments_ }),
      ),
    };
  });
}

export async function readMCPResource(client: MCPClientLike, uri: string): Promise<unknown> {
  if (!client.readResource) throw new Error('MCP client does not support resources');
  return mcpResult(await client.readResource({ uri }));
}

export async function getMCPprompt(
  client: MCPClientLike,
  name: string,
  arguments_: Record<string, unknown> = {},
): Promise<unknown> {
  if (!client.getPrompt) throw new Error('MCP client does not support prompts');
  return mcpResult(await client.getPrompt({ name, arguments: arguments_ }));
}

function mcpResult(value: unknown): unknown {
  if (value && typeof value === 'object') {
    const result = value as Record<string, unknown>;
    if (result.isError === true) throw new Error('MCP server returned an error');
    if (result.structuredContent !== undefined) return result.structuredContent;
    if (Array.isArray(result.messages)) return result.messages;
    const items = (result.content ?? result.contents ?? result.messages) as unknown[] | undefined;
    if (items) {
      const values = items.map((item) => {
        if (!item || typeof item !== 'object') return item;
        const block = item as Record<string, unknown>;
        if (typeof block.text !== 'string') return item;
        try { return JSON.parse(block.text); } catch { return block.text; }
      });
      return values.length === 1 ? values[0] : values;
    }
  }
  return value;
}
