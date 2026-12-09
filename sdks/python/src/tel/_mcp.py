from __future__ import annotations

import json
from typing import Any

from pydantic import ConfigDict, create_model

from ._tools import Tool


async def tools_from_mcp(client: Any) -> list[Tool]:
    """Discover MCP tools from an initialized Python MCP client/session."""
    listing = await client.list_tools()
    definitions = listing.get("tools", []) if isinstance(listing, dict) else getattr(listing, "tools", [])
    tools: list[Tool] = []
    names: set[str] = set()
    for definition in definitions:
        get = definition.get if isinstance(definition, dict) else lambda key, default=None: getattr(definition, key, default)
        name = get("name", "")
        description = get("description", "") or ""
        schema = get("inputSchema", get("input_schema", {"type": "object", "properties": {}}))
        if not name or name in names:
            raise ValueError(f"MCP tool name is missing or duplicated: {name!r}")
        if not isinstance(schema, dict) or schema.get("type", "object") != "object":
            raise ValueError(f"MCP tool {name!r} must have an object input schema")
        names.add(name)
        properties = schema.get("properties", {})
        required = set(schema.get("required", []))
        fields: dict[str, tuple[Any, Any]] = {}
        for field_name, field_schema in properties.items():
            annotation = _mcp_python_type(field_schema)
            default = ...
            if field_name not in required:
                annotation = annotation | None
                default = None
            fields[field_name] = (annotation, default)
        model = create_model(f"MCP_{name.title().replace('_', '')}Input", __config__=ConfigDict(extra="forbid"), **fields)

        async def execute(_tool_name=name, **arguments):
            response = await client.call_tool(_tool_name, arguments)
            return _mcp_result(response)

        tools.append(Tool(name, description, schema, model, execute))
    return tools



def _mcp_python_type(schema: dict[str, Any]) -> Any:
    kind = schema.get("type")
    return {
        "string": str,
        "integer": int,
        "number": float,
        "boolean": bool,
        "array": list[Any],
        "object": dict[str, Any],
    }.get(kind, Any)



def _mcp_result(response: Any) -> Any:
    get = response.get if isinstance(response, dict) else lambda key, default=None: getattr(response, key, default)
    if get("isError", get("is_error", False)):
        raise RuntimeError("MCP server returned an error")
    structured = get("structuredContent", get("structured_content"))
    if structured is not None:
        return structured
    messages = get("messages")
    if messages is not None:
        return [message.model_dump() if hasattr(message, "model_dump") else message for message in messages]
    contents = get("content", get("contents", [])) or []
    blocks = []
    for block in contents:
        block_get = block.get if isinstance(block, dict) else lambda key, default=None: getattr(block, key, default)
        text = block_get("text")
        if text is None:
            nested_content = block_get("content")
            nested_get = nested_content.get if isinstance(nested_content, dict) else lambda key, default=None: getattr(nested_content, key, default)
            text = nested_get("text") if nested_content is not None else None
        if text is not None:
            try:
                blocks.append(json.loads(text))
            except (TypeError, json.JSONDecodeError):
                blocks.append(text)
    return blocks[0] if len(blocks) == 1 else blocks



async def read_mcp_resource(client: Any, uri: str) -> Any:
    """Read one resource from an initialized MCP client/session."""
    return _mcp_result(await client.read_resource(uri))



async def get_mcp_prompt(client: Any, name: str, arguments: dict[str, Any] | None = None) -> Any:
    """Fetch one prompt template from an initialized MCP client/session."""
    return _mcp_result(await client.get_prompt(name, arguments or {}))

