from __future__ import annotations

import json
import os
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class Skill:
    name: str
    description: str
    path: Path

    def instructions(self, max_bytes: int = 256_000) -> str:
        content = self.path.read_bytes()
        if len(content) > max_bytes:
            raise ValueError(f"skill {self.name!r} exceeds the {max_bytes}-byte load limit")
        return content.decode("utf-8")

    def read_resource(self, relative_path: str, max_bytes: int = 256_000) -> str:
        root = self.path.parent.resolve()
        target = (root / relative_path).resolve()
        if not target.is_relative_to(root) or target == root:
            raise ValueError("skill resource must stay inside its skill directory")
        content = target.read_bytes()
        if len(content) > max_bytes:
            raise ValueError(f"skill resource exceeds the {max_bytes}-byte load limit")
        return content.decode("utf-8")



def load_skills(directory: str | os.PathLike[str]) -> list[Skill]:
    """Discover SKILL.md metadata; full instructions load only on activation."""
    root = Path(directory).resolve()
    if not root.is_dir():
        raise ValueError(f"skills directory does not exist: {root}")
    skills: list[Skill] = []
    names: set[str] = set()
    for path in sorted(root.glob("*/SKILL.md")):
        resolved_skill_path = path.resolve()
        if not resolved_skill_path.is_relative_to(path.parent.resolve()):
            raise ValueError(f"skill file escapes its directory: {path.parent.name!r}")
        with path.open("r", encoding="utf-8") as file:
            header = file.read(65536)
        name, description = _parse_skill_metadata(header, path.parent.name)
        if name in names:
            raise ValueError(f"skill {path.parent.name!r} has a duplicate name")
        names.add(name)
        skills.append(Skill(name, description, path.resolve()))
    return skills



def _parse_skill_metadata(content: str, directory_name: str) -> tuple[str, str]:
    lines = content.replace("\r\n", "\n").splitlines()
    if len(lines) < 3 or lines[0].strip() != "---":
        raise ValueError(f"skill {directory_name!r} must start with YAML frontmatter")
    try:
        end = next(index for index, line in enumerate(lines[1:], 1) if line.strip() == "---")
    except StopIteration as error:
        raise ValueError(f"skill {directory_name!r} has unterminated YAML frontmatter") from error
    fields: dict[str, str] = {}
    description_lines: list[str] = []
    description_style = ""
    collecting = False
    for line in lines[1:end]:
        if collecting:
            if not line or line.startswith((" ", "\t")):
                description_lines.append(line.strip())
                continue
            fields["description"] = _finish_yaml_block(description_lines, description_style)
            collecting = False
        stripped = line.strip()
        if not stripped or stripped.startswith("#") or ":" not in line:
            continue
        key, value = line.split(":", 1)
        key, value = key.strip(), value.strip()
        if key == "description" and value in (">", ">-", ">+", "|", "|-", "|+"):
            collecting = True
            description_style = value[0]
            description_lines = []
        elif key in ("name", "description"):
            fields[key] = _parse_yaml_string(value)
    if collecting:
        fields["description"] = _finish_yaml_block(description_lines, description_style)
    name, description = fields.get("name", ""), fields.get("description", "")
    name_chars = list(name)
    valid_name = bool(name_chars) and len(name_chars) <= 64 and name == directory_name and not name.startswith("-") and not name.endswith("-")
    previous_hyphen = False
    for char in name_chars:
        if char == "-":
            if previous_hyphen:
                valid_name = False
            previous_hyphen = True
        else:
            if not (char.islower() or char.isdecimal()):
                valid_name = False
            previous_hyphen = False
    if not valid_name:
        raise ValueError(f"skill name {name!r} must match directory {directory_name!r} and use lowercase letters, numbers, and single hyphens")
    if not description.strip() or len(description) > 1024:
        raise ValueError(f"skill {name!r} requires a description of 1 to 1024 characters")
    return name, description



def _parse_yaml_string(value: str) -> str:
    value = _strip_yaml_comment(value)
    if len(value) >= 2 and value[0] == value[-1] == '"':
        try:
            decoded = json.loads(value)
            if isinstance(decoded, str):
                return decoded
        except json.JSONDecodeError:
            pass
    if len(value) >= 2 and value[0] == value[-1] == "'":
        return value[1:-1].replace("''", "'")
    return value.strip()



def _strip_yaml_comment(value: str) -> str:
    quote = ""
    escaped = False
    index = 0
    while index < len(value):
        char = value[index]
        if quote == '"':
            if escaped:
                escaped = False
            elif char == "\\":
                escaped = True
            elif char == '"':
                quote = ""
        elif quote == "'":
            if char == "'":
                if index + 1 < len(value) and value[index + 1] == "'":
                    index += 1
                else:
                    quote = ""
        elif char in ('"', "'"):
            quote = char
        elif char == "#" and index > 0 and value[index - 1] in (" ", "\t"):
            return value[:index].rstrip()
        index += 1
    return value.strip()



def _finish_yaml_block(lines: list[str], style: str) -> str:
    if style == "|":
        return "\n".join(lines).strip()
    paragraphs: list[str] = []
    words: list[str] = []
    for line in lines:
        if not line:
            if words:
                paragraphs.append(" ".join(words))
                words = []
        else:
            words.append(line)
    if words:
        paragraphs.append(" ".join(words))
    return "\n\n".join(paragraphs)

