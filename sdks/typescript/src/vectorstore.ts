import { closeSync, existsSync, fsyncSync, mkdirSync, openSync, readFileSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { createHash, randomUUID } from 'node:crypto';
import { dirname, join, resolve } from 'node:path';
import { z } from 'zod';
import { quotePostgresIdentifier, type PostgresQueryClient } from './conversation.js';
import type { ToolDefinition } from './tools.js';

export function retrieverTool(
  search: (query: string, limit: number) => unknown | Promise<unknown>,
  options: { name?: string; description?: string; topK?: number } = {},
): ToolDefinition<z.ZodObject> {
  const topK = options.topK ?? 5;
  if (!Number.isInteger(topK) || topK <= 0) throw new Error('topK must be a positive integer');
  return {
    name: options.name ?? 'search_knowledge',
    description: options.description ?? 'Search the connected knowledge base.',
    input: z.object({ query: z.string() }),
    execute: ({ query }: { query: string }) => search(query, topK),
  };
}

export interface VectorRecord {
  id: string;
  text: string;
  vector: number[];
  metadata?: Record<string, unknown>;
}

export interface VectorMatch extends Omit<VectorRecord, 'vector'> {
  score: number;
}

export interface VectorSearchStore {
  upsert(records: VectorRecord[]): void | Promise<void>;
  delete(ids: string[]): void | Promise<void>;
  search(vector: number[], topK?: number, metadataFilter?: Record<string, string | number | boolean | null>): VectorMatch[] | Promise<VectorMatch[]>;
}

interface VectorIndexFile {
  version: 1;
  dimension: number;
  records: VectorRecord[];
}

/** Local single-process vector index with exact cosine search. */
export class FileVectorStore {
  private records = new Map<string, VectorRecord>();
  private dimension = 0;

  constructor(readonly path: string) {
    if (!existsSync(path)) return;
    let index: VectorIndexFile;
    try { index = JSON.parse(readFileSync(path, 'utf8')) as VectorIndexFile; }
    catch (error) { throw new Error(`could not read vector index: ${String(error)}`); }
    if (index.version !== 1 || !Array.isArray(index.records) || !Number.isInteger(index.dimension) ||
        index.dimension < 0 || (index.dimension === 0 && index.records.length > 0)) {
      throw new Error('unsupported or invalid vector index');
    }
    this.dimension = index.dimension;
    for (const record of index.records) {
      this.validateRecord(record, this.dimension);
      if (this.records.has(record.id)) throw new Error(`duplicate vector record id ${record.id}`);
      this.records.set(record.id, this.cloneRecord(record));
    }
  }

  upsert(records: VectorRecord[]): void {
    if (!records.length) return;
    const dimension = this.dimension || records[0].vector.length;
    const seen = new Set<string>();
    for (const record of records) {
      this.validateRecord(record, dimension);
      if (seen.has(record.id)) throw new Error(`duplicate vector record id ${record.id} in upsert`);
      seen.add(record.id);
    }
    const updated = new Map(this.records);
    for (const record of records) updated.set(record.id, this.cloneRecord(record));
    this.writeIndex(dimension, updated);
    this.records = updated;
    this.dimension = dimension;
  }

  delete(ids: string[]): void {
    if (!this.dimension && !this.records.size) return;
    const updated = new Map(this.records);
    for (const id of ids) updated.delete(id);
    this.writeIndex(this.dimension, updated);
    this.records = updated;
  }

  search(
    vector: number[], topK = 5,
    metadataFilter?: Record<string, string | number | boolean | null>,
  ): VectorMatch[] {
    if (!Number.isInteger(topK) || topK < 1 || topK > 100) throw new Error('topK must be between 1 and 100');
    const queryNorm = this.norm(vector);
    if (!this.dimension || vector.length !== this.dimension) {
      throw new Error(`query vector dimension ${vector.length} does not match index dimension ${this.dimension}`);
    }
    return [...this.records.values()].filter((record) => !metadataFilter ||
      Object.entries(metadataFilter).every(([key, expected]) => record.metadata?.[key] === expected)).map((record) => {
      const score = record.vector.reduce((sum, value, index) => sum + vector[index] * value, 0) /
        (queryNorm * this.norm(record.vector));
      return {
        id: record.id, text: record.text,
        ...(record.metadata ? { metadata: record.metadata } : {}),
        score,
      };
    }).sort((left, right) => right.score - left.score || left.id.localeCompare(right.id)).slice(0, topK);
  }

  private validateRecord(record: VectorRecord, dimension: number): void {
    if (!record || typeof record.id !== 'string' || !record.id.trim() || typeof record.text !== 'string' || !record.text.trim()) {
      throw new Error('vector record requires a non-empty id and text');
    }
    if (!Array.isArray(record.vector) || !dimension || record.vector.length !== dimension) {
      throw new Error(`vector dimension must be ${dimension}`);
    }
    this.norm(record.vector);
  }

  private norm(vector: number[]): number {
    if (!vector.length || vector.some((value) => !Number.isFinite(value))) throw new Error('vector values must be finite numbers');
    const norm = Math.hypot(...vector);
    if (!Number.isFinite(norm) || !norm) throw new Error('vector norm must be finite and greater than zero');
    return norm;
  }

  private cloneRecord(record: VectorRecord): VectorRecord {
    return JSON.parse(JSON.stringify(record)) as VectorRecord;
  }

  private writeIndex(dimension: number, records: Map<string, VectorRecord>): void {
    const directory = dirname(resolve(this.path));
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    const index: VectorIndexFile = {
      version: 1,
      dimension,
      records: [...records.keys()].sort().map((id) => records.get(id)!),
    };
    const temporary = join(directory, `.tel-vectors-${randomUUID()}.tmp`);
    const fd = openSync(temporary, 'wx', 0o600);
    try {
      writeFileSync(fd, JSON.stringify(index));
      fsyncSync(fd);
    } finally {
      closeSync(fd);
    }
    try { renameSync(temporary, resolve(this.path)); }
    finally { try { unlinkSync(temporary); } catch { /* rename consumed the temporary path */ } }
  }
}

/** pgvector-backed vector store compatible with node-postgres Pool and Client. */
export class PostgresVectorStore implements VectorSearchStore {
  private readonly table: string;
  constructor(private readonly db: PostgresQueryClient, readonly dimension: number, table = 'tel_vectors') {
    this.table = quotePostgresIdentifier(table);
    if (!Number.isInteger(dimension) || dimension < 1 || dimension > 16000) throw new Error('vector dimension must be between 1 and 16000');
  }

  async ensureSchema(): Promise<void> {
    await this.db.query('CREATE EXTENSION IF NOT EXISTS vector');
    await this.db.query(`CREATE TABLE IF NOT EXISTS ${this.table} (
      id text PRIMARY KEY, text_content text NOT NULL, embedding vector(${this.dimension}) NOT NULL,
      metadata jsonb NOT NULL DEFAULT '{}'::jsonb)`);
    const index = `tel_hnsw_${createHash('sha256').update(`${this.table.slice(1, -1)}:${this.dimension}`).digest('hex').slice(0, 16)}`;
    if (this.dimension <= 2000) {
      await this.db.query(`CREATE INDEX IF NOT EXISTS "${index}" ON ${this.table} USING hnsw (embedding vector_cosine_ops)`);
    } else if (this.dimension <= 4000) {
      await this.db.query(`CREATE INDEX IF NOT EXISTS "${index}" ON ${this.table} USING hnsw ((embedding::halfvec(${this.dimension})) halfvec_cosine_ops)`);
    } else {
      await this.db.query(`CREATE INDEX IF NOT EXISTS "${index}" ON ${this.table} USING hnsw ((binary_quantize(embedding)::bit(${this.dimension})) bit_hamming_ops)`);
    }
  }

  async upsert(records: VectorRecord[]): Promise<void> {
    const seen = new Set<string>();
    for (const record of records) {
      this.validateRecord(record);
      if (seen.has(record.id)) throw new Error(`duplicate vector record id ${record.id} in upsert`);
      seen.add(record.id);
    }
    for (const record of records) await this.db.query(
      `INSERT INTO ${this.table}(id, text_content, embedding, metadata) VALUES ($1, $2, $3::vector, $4::jsonb) ON CONFLICT(id) DO UPDATE SET text_content=EXCLUDED.text_content, embedding=EXCLUDED.embedding, metadata=EXCLUDED.metadata`,
      [record.id, record.text, this.vectorLiteral(record.vector), JSON.stringify(record.metadata ?? {})],
    );
  }

  async delete(ids: string[]): Promise<void> {
    if (!ids.length) return;
    await this.db.query(`DELETE FROM ${this.table} WHERE id = ANY($1::text[])`, [ids]);
  }

  async search(vector: number[], topK = 5, metadataFilter?: Record<string, string | number | boolean | null>): Promise<VectorMatch[]> {
    this.validateVector(vector);
    if (!Number.isInteger(topK) || topK < 1 || topK > 100) throw new Error('topK must be between 1 and 100');
    const literal = this.vectorLiteral(vector);
    let query: string;
    let values: unknown[];
    if (this.dimension <= 2000) {
      query = `SELECT id, text_content AS text, metadata, 1 - (embedding <=> $1::vector) AS score FROM ${this.table} WHERE metadata @> $2::jsonb ORDER BY embedding <=> $1::vector LIMIT $3`;
      values = [literal, JSON.stringify(metadataFilter ?? {}), topK];
    } else if (this.dimension <= 4000) {
      query = `SELECT id, text_content AS text, metadata, 1 - (embedding <=> $1::vector) AS score FROM ${this.table} WHERE metadata @> $2::jsonb ORDER BY embedding::halfvec(${this.dimension}) <=> $1::halfvec(${this.dimension}) LIMIT $3`;
      values = [literal, JSON.stringify(metadataFilter ?? {}), topK];
    } else {
      const candidateLimit = Math.min(topK * 10, 1000);
      query = `SELECT id, text_content AS text, metadata, 1 - (embedding <=> $1::vector) AS score FROM (
        SELECT id, text_content, metadata, embedding FROM ${this.table} WHERE metadata @> $2::jsonb
        ORDER BY binary_quantize(embedding)::bit(${this.dimension}) <~> binary_quantize($1::vector)::bit(${this.dimension}) LIMIT $3
      ) AS candidates ORDER BY embedding <=> $1::vector LIMIT $4`;
      values = [literal, JSON.stringify(metadataFilter ?? {}), candidateLimit, topK];
    }
    const result = await this.db.query<VectorMatch>(query, values);
    return result.rows.map((row) => ({ ...row, ...(row.metadata && typeof row.metadata === 'string' ? { metadata: JSON.parse(row.metadata) as VectorRecord['metadata'] } : {}) }));
  }

  private validateRecord(record: VectorRecord): void {
    if (!record.id.trim() || !record.text.trim()) throw new Error('vector record requires a non-empty id and text');
    if (record.metadata !== undefined && (!record.metadata || typeof record.metadata !== 'object' || Array.isArray(record.metadata))) {
      throw new Error('vector record metadata must be an object');
    }
    this.validateVector(record.vector);
  }

  private validateVector(vector: number[]): void {
    if (!Array.isArray(vector) || vector.length !== this.dimension || vector.some((value) => !Number.isFinite(value))) {
      throw new Error(`vector dimension must be ${this.dimension} and values must be finite`);
    }
    if (Math.hypot(...vector) === 0) throw new Error('vector norm must be greater than zero');
  }

  private vectorLiteral(vector: number[]): string { return `[${vector.join(',')}]`; }
}

export function vectorRetrieverTool(
  store: VectorSearchStore,
  embed: (query: string) => number[] | Promise<number[]>,
  options: {
    name?: string; description?: string; topK?: number;
    metadataFilter?: Record<string, string | number | boolean | null>;
  } = {},
): ToolDefinition<z.ZodObject> {
  const topK = options.topK ?? 5;
  return retrieverTool(async (query) => await store.search(await embed(query), topK, options.metadataFilter), { ...options, topK });
}
