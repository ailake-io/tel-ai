from __future__ import annotations

import inspect
from dataclasses import dataclass, replace
from pathlib import Path
from typing import TYPE_CHECKING, Any, Callable, TypeVar, get_type_hints

from pydantic import BaseModel, ConfigDict, create_model

if TYPE_CHECKING:
    from ._agent import Agent


F = TypeVar("F", bound=Callable[..., Any])



@dataclass(frozen=True)
class Tool:
    name: str
    description: str
    input_schema: dict[str, Any]
    input_model: type[BaseModel]
    execute: Callable[..., Any]
    subagent: "Agent | None" = None
    sandbox_module: bytes | None = None
    sandbox_config: dict[str, int] | None = None
    requires_approval: bool = False



def tool(function: F) -> Tool:
    """Turn a typed Python function into a local agent tool."""
    hints = get_type_hints(function)
    fields: dict[str, tuple[Any, Any]] = {}
    for name, parameter in inspect.signature(function).parameters.items():
        if parameter.kind not in (inspect.Parameter.POSITIONAL_OR_KEYWORD, inspect.Parameter.KEYWORD_ONLY):
            raise TypeError("tools may only use named parameters")
        annotation = hints.get(name, str)
        default = parameter.default if parameter.default is not inspect.Parameter.empty else ...
        fields[name] = (annotation, default)
    input_model = create_model(
        f"{function.__name__.title().replace('_', '')}Input",
        __config__=ConfigDict(extra="forbid"),
        **fields,
    )
    return Tool(function.__name__, inspect.getdoc(function) or "", input_model.model_json_schema(), input_model, function)



def require_approval(selected: Tool) -> Tool:
    """Return a copy of a tool that must be approved before it executes."""
    return replace(selected, requires_approval=True)



def wasm_tool(
    name: str,
    description: str,
    input_schema: dict[str, Any],
    module_path: str | Path,
    *,
    timeout: float = 5,
    memory_pages: int = 64,
    max_input_bytes: int = 1 << 20,
    max_output_bytes: int = 1 << 20,
) -> Tool:
    """Load a capability-free WebAssembly tool for execution by the Go Engine."""
    if not name.strip() or not description.strip() or not isinstance(input_schema, dict):
        raise ValueError("WASM tools require name, description, and an object input schema")
    if not 0.001 <= timeout <= 60 or not 1 <= memory_pages <= 1024:
        raise ValueError("WASM timeout must be 1ms..60s and memory_pages 1..1024")
    if not 1 <= max_input_bytes <= 1 << 20 or not 1 <= max_output_bytes <= 1 << 20:
        raise ValueError("WASM input and output limits must be 1..1048576 bytes")
    module = Path(module_path).read_bytes()
    if not module or len(module) > 16 << 20:
        raise ValueError("WASM module must be between 1 byte and 16 MiB")
    input_model = create_model("SandboxedToolInput", __config__=ConfigDict(extra="allow"))

    def not_executed_in_sdk(**_: Any) -> None:
        raise RuntimeError("sandboxed tools must be executed by the tel Engine")

    return Tool(
        name, description, input_schema, input_model, not_executed_in_sdk,
        sandbox_module=module,
        sandbox_config={
            "timeout_millis": max(1, int(timeout * 1000)),
            "memory_pages": memory_pages,
            "max_input_bytes": max_input_bytes,
            "max_output_bytes": max_output_bytes,
        },
    )

