import { createHash } from 'node:crypto';
import { z } from 'zod';
import type { ToolDefinition } from './tools.js';

export interface ProjectMessage {
  id: number;
  sender: string;
  recipient?: string;
  content: string;
  created_at: string;
}

/** Thread-safe project room for agents hosted by the same Node.js process. */
export interface ProjectConversationStore {
  send(sender: string, content: string, recipient?: string): ProjectMessage | Promise<ProjectMessage>;
  read(reader: string, afterId?: number, limit?: number): ProjectMessage[] | Promise<ProjectMessage[]>;
}

export interface PostgresQueryResult<Row = Record<string, unknown>> { rows: Row[]; rowCount?: number | null; }

/** Minimal interface implemented by node-postgres Pool and Client. */
export interface PostgresQueryClient {
  query<Row = Record<string, unknown>>(text: string, values?: unknown[]): Promise<PostgresQueryResult<Row>>;
}

export function quotePostgresIdentifier(value: string): string {
  if (!/^[A-Za-z_][A-Za-z0-9_]{0,62}$/.test(value)) throw new Error('table must be a simple SQL identifier of at most 63 characters');
  return `"${value}"`;
}

export class InMemoryProjectConversation implements ProjectConversationStore {
  private nextId = 0;
  private messages: ProjectMessage[] = [];

  constructor(private readonly maxMessages = 10000) {
    if (!Number.isInteger(maxMessages) || maxMessages < 1) throw new Error('maxMessages must be a positive integer');
  }

  send(sender: string, content: string, recipient?: string): ProjectMessage {
    if (!sender.trim() || !content.trim() || Buffer.byteLength(content, 'utf8') > 64 * 1024) {
      throw new Error('project message requires a sender and content up to 64 KiB');
    }
    const message: ProjectMessage = {
      id: ++this.nextId, sender, content, created_at: new Date().toISOString(),
      ...(recipient ? { recipient } : {}),
    };
    this.messages.push(message);
    this.messages = this.messages.slice(-this.maxMessages);
    return { ...message };
  }

  read(reader: string, afterId = 0, limit = 50): ProjectMessage[] {
    if (!reader.trim()) throw new Error('reader agent ID is required');
    if (!Number.isInteger(afterId) || afterId < 0 || !Number.isInteger(limit) || limit < 1 || limit > 100) {
      throw new Error('afterId must be non-negative and limit must be between 1 and 100');
    }
    return this.messages.filter((message) => message.id > afterId &&
      (!message.recipient || message.recipient === reader || message.sender === reader))
      .slice(0, limit).map((message) => ({ ...message }));
  }
}

/** PostgreSQL-backed room; pass a node-postgres Pool or Client. */
export class PostgresProjectConversationStore implements ProjectConversationStore {
  private readonly table: string;
  constructor(private readonly db: PostgresQueryClient, table = 'tel_project_messages', readonly roomId = 'default') {
    this.table = quotePostgresIdentifier(table);
    if (!roomId.trim()) throw new Error('project room ID is required');
  }

  async ensureSchema(): Promise<void> {
    await this.db.query(`CREATE TABLE IF NOT EXISTS ${this.table} (
      id bigserial PRIMARY KEY, room_id text NOT NULL DEFAULT 'default', sender text NOT NULL, recipient text,
      content text NOT NULL CHECK (octet_length(content) <= 65536), created_at timestamptz NOT NULL DEFAULT now())`);
    await this.db.query(`ALTER TABLE ${this.table} ADD COLUMN IF NOT EXISTS room_id text NOT NULL DEFAULT 'default'`);
    const digest = createHash('sha256').update(this.table).digest('hex').slice(0, 10);
    const index = `tel_msg_${digest}_room_recipient_idx`;
    await this.db.query(`CREATE INDEX IF NOT EXISTS ${quotePostgresIdentifier(index)} ON ${this.table}(room_id, recipient, id)`);
  }

  async send(sender: string, content: string, recipient?: string): Promise<ProjectMessage> {
    if (!sender.trim() || !content.trim() || Buffer.byteLength(content, 'utf8') > 64 * 1024) {
      throw new Error('project message requires a sender and content up to 64 KiB');
    }
    const result = await this.db.query<ProjectMessage>(
      `WITH room_lock AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended($1, 0))) INSERT INTO ${this.table}(room_id, sender, recipient, content) SELECT $1, $2, $3, $4 FROM room_lock RETURNING id, sender, recipient, content, created_at`,
      [this.roomId, sender, recipient?.trim() ? recipient : null, content],
    );
    const row = result.rows[0];
    if (!row) throw new Error('PostgreSQL did not return the inserted project message');
    return { ...row, id: Number(row.id), created_at: new Date(row.created_at).toISOString() };
  }

  async read(reader: string, afterId = 0, limit = 50): Promise<ProjectMessage[]> {
    if (!reader.trim()) throw new Error('reader agent ID is required');
    if (!Number.isInteger(afterId) || afterId < 0 || !Number.isInteger(limit) || limit < 1 || limit > 100) {
      throw new Error('afterId must be non-negative and limit must be between 1 and 100');
    }
    const result = await this.db.query<ProjectMessage>(
      `SELECT id, sender, recipient, content, created_at FROM ${this.table} WHERE room_id = $1 AND id > $2 AND (recipient IS NULL OR recipient = $3 OR sender = $3) ORDER BY id LIMIT $4`,
      [this.roomId, afterId, reader, limit],
    );
    return result.rows.map((row) => ({ ...row, id: Number(row.id), created_at: new Date(row.created_at).toISOString() }));
  }
}

export function projectConversationTools(room: ProjectConversationStore, agentId: string): ToolDefinition[] {
  if (!agentId.trim()) throw new Error('agentId is required');
  return [
    {
      name: 'send_project_message',
      description: 'Send a message to one agent or broadcast to the project room.',
      input: z.object({ recipient: z.string().optional(), content: z.string().min(1) }),
      execute: async ({ recipient, content }: { recipient?: string; content: string }) => room.send(agentId, content, recipient),
    },
    {
      name: 'read_project_conversation',
      description: 'Read project-room messages visible to this agent.',
      input: z.object({ after_id: z.number().int().nonnegative().optional(), limit: z.number().int().min(1).max(100).optional() }),
      execute: async ({ after_id, limit }: { after_id?: number; limit?: number }) => room.read(agentId, after_id ?? 0, limit ?? 50),
    },
  ];
}
