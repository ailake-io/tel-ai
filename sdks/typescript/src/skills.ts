import { closeSync, existsSync, openSync, readFileSync, readSync, readdirSync, realpathSync } from 'node:fs';
import { dirname, isAbsolute, join, relative, resolve } from 'node:path';

export class Skill {
  constructor(readonly name: string, readonly description: string, readonly path: string) {}

  instructions(maxBytes = 256_000): string {
    const content = readFileSync(this.path);
    if (content.byteLength > maxBytes) throw new Error(`skill ${this.name} exceeds the ${maxBytes}-byte load limit`);
    return content.toString('utf8');
  }

  readResource(relativePath: string, maxBytes = 256_000): string {
    if (isAbsolute(relativePath)) throw new Error('skill resource path must be relative');
    const root = realpathSync(dirname(this.path));
    const candidate = resolve(root, relativePath);
    const lexical = relative(root, candidate);
    if (lexical === '' || lexical === '..' || lexical.startsWith(`..${process.platform === 'win32' ? '\\' : '/'}`) || isAbsolute(lexical)) {
      throw new Error('skill resource must stay inside its skill directory');
    }
    const target = realpathSync(candidate);
    const escaped = relative(root, target);
    if (escaped === '' || escaped === '..' || escaped.startsWith(`..${process.platform === 'win32' ? '\\' : '/'}`) || isAbsolute(escaped)) {
      throw new Error('skill resource must stay inside its skill directory');
    }
    const content = readFileSync(target);
    if (content.byteLength > maxBytes) throw new Error(`skill resource exceeds the ${maxBytes}-byte load limit`);
    return content.toString('utf8');
  }
}

export function loadSkills(directory: string): Skill[] {
  const root = realpathSync(directory);
  const names = new Set<string>();
  const skills: Skill[] = [];
  for (const entry of readdirSync(root, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const candidate = join(root, entry.name, 'SKILL.md');
    if (!existsSync(candidate)) continue;
    const skillPath = realpathSync(candidate);
    const skillRelative = relative(root, skillPath);
    if (!skillRelative || skillRelative === '..' || skillRelative.startsWith(`..${process.platform === 'win32' ? '\\' : '/'}`) || isAbsolute(skillRelative)) {
      throw new Error(`skill path escapes the skills directory: ${entry.name}`);
    }
    const descriptor = openSync(skillPath, 'r');
    let header: string;
    try {
    const buffer = Buffer.alloc(65536);
      const count = readSync(descriptor, buffer, 0, buffer.length, 0);
      header = buffer.subarray(0, count).toString('utf8');
    } finally {
      closeSync(descriptor);
    }
    const [name, description] = parseSkillMetadata(header, entry.name);
    if (names.has(name)) throw new Error(`skill ${entry.name} has a duplicate name: ${name}`);
    names.add(name);
    skills.push(new Skill(name, description, skillPath));
  }
  return skills;
}

function parseSkillMetadata(content: string, directoryName: string): [string, string] {
  const lines = content.replace(/\r\n/g, '\n').split('\n');
  if (lines.length < 3 || lines[0].trim() !== '---') throw new Error(`skill ${directoryName} must start with YAML frontmatter`);
  const end = lines.findIndex((line, index) => index > 0 && line.trim() === '---');
  if (end < 0) throw new Error(`skill ${directoryName} has unterminated YAML frontmatter`);
  const fields = new Map<string, string>();
  let descriptionLines: string[] = [];
  let descriptionStyle = '';
  let collecting = false;
  for (const line of lines.slice(1, end)) {
    if (collecting) {
      if (!line || /^[ \t]/.test(line)) { descriptionLines.push(line.trim()); continue; }
      fields.set('description', finishYAMLBlock(descriptionLines, descriptionStyle));
      collecting = false;
    }
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    const colon = line.indexOf(':');
    if (colon < 0) continue;
    const key = line.slice(0, colon).trim();
    const value = line.slice(colon + 1).trim();
    if (key === 'description' && ['>', '>-', '>+', '|', '|-', '|+'].includes(value)) {
      collecting = true;
      descriptionStyle = value[0];
      descriptionLines = [];
    } else if (key === 'name' || key === 'description') fields.set(key, parseYAMLString(value));
  }
  if (collecting) fields.set('description', finishYAMLBlock(descriptionLines, descriptionStyle));
  const name = fields.get('name') ?? '';
  const description = fields.get('description') ?? '';
  const nameLength = [...name].length;
  if (nameLength < 1 || nameLength > 64 || !/^[\p{Ll}\p{N}]+(?:-[\p{Ll}\p{N}]+)*$/u.test(name) || name !== directoryName) {
    throw new Error(`skill name ${JSON.stringify(name)} must match directory ${JSON.stringify(directoryName)} and use lowercase letters, numbers, and single hyphens`);
  }
  if (!description.trim() || [...description].length > 1024) throw new Error(`skill ${name} requires a description of 1 to 1024 characters`);
  return [name, description];
}

function parseYAMLString(value: string): string {
  value = stripYAMLComment(value);
  if (value.length >= 2 && value.startsWith('"') && value.endsWith('"')) {
    try { const decoded: unknown = JSON.parse(value); if (typeof decoded === 'string') return decoded; } catch { /* keep scalar text */ }
  }
  if (value.length >= 2 && value.startsWith("'") && value.endsWith("'")) return value.slice(1, -1).replace(/''/g, "'");
  return value.trim();
}

function stripYAMLComment(value: string): string {
  let quote = '';
  let escaped = false;
  for (let index = 0; index < value.length; index++) {
    const char = value[index];
    if (quote === '"') {
      if (escaped) escaped = false;
      else if (char === '\\') escaped = true;
      else if (char === '"') quote = '';
    } else if (quote === "'") {
      if (char === "'") {
        if (value[index + 1] === "'") index++;
        else quote = '';
      }
    } else if (char === '"' || char === "'") quote = char;
    else if (char === '#' && index > 0 && /[ \t]/.test(value[index - 1])) return value.slice(0, index).trim();
  }
  return value.trim();
}

function finishYAMLBlock(lines: string[], style: string): string {
  if (style === '|') return lines.join('\n').trim();
  const paragraphs: string[] = [];
  let words: string[] = [];
  const flush = () => { if (words.length) { paragraphs.push(words.join(' ')); words = []; } };
  for (const line of lines) { if (!line) flush(); else words.push(line); }
  flush();
  return paragraphs.join('\n\n');
}
