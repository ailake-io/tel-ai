#!/usr/bin/env python3
"""Install the native wheel for this runner and execute its bundled Engine."""

from __future__ import annotations

import os
import platform
import subprocess
import sys
import tempfile
from pathlib import Path


VERIFY_INSTALLED_WHEEL = r'''
import asyncio
import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from tel import Agent, Provider


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        if self.path != "/v1/chat/completions":
            self.send_error(404)
            return
        length = int(self.headers.get("Content-Length", "0"))
        request = json.loads(self.rfile.read(length))
        if request.get("model") != "packaged-wheel-smoke":
            self.send_error(400, "unexpected model")
            return
        payload = json.dumps({
            "choices": [{"message": {"role": "assistant", "content": "wheel-engine-ok"}, "finish_reason": "stop"}],
            "usage": {"prompt_tokens": 2, "completion_tokens": 3},
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, *_args):
        pass


server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
thread = threading.Thread(target=server.serve_forever, daemon=True)
thread.start()
try:
    agent = Agent(
        model="packaged-wheel-smoke",
        instructions="Return a short answer.",
        provider=Provider.openai_compatible(f"http://127.0.0.1:{server.server_port}/v1", api_key_env=None),
        max_steps=1,
        max_output_tokens=16,
    )
    result = asyncio.run(agent.run("smoke"))
    if result.output != "wheel-engine-ok":
        raise SystemExit(f"unexpected packaged Engine output: {result.output!r}")
    print(f"wheel SDK and bundled Engine passed ({result.output})")
finally:
    server.shutdown()
    server.server_close()
'''


def wheel_platform() -> str:
    machine = platform.machine().lower()
    if sys.platform == "win32":
        return "win_arm64" if machine in {"arm64", "aarch64"} else "win_amd64"
    if sys.platform == "darwin":
        return "macosx_11_0_arm64" if machine in {"arm64", "aarch64"} else "macosx_10_9_x86_64"
    if sys.platform.startswith("linux"):
        return "manylinux_2_17_aarch64" if machine in {"arm64", "aarch64"} else "manylinux_2_17_x86_64"
    raise SystemExit(f"unsupported wheel smoke platform: {sys.platform}/{machine}")


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit("usage: smoke-installed-python-wheel.py <wheel-directory>")
    wheel_dir = Path(sys.argv[1])
    tag = wheel_platform()
    wheels = sorted(wheel_dir.glob(f"tel_ai-*-py3-none-{tag}.whl"))
    if len(wheels) != 1:
        raise SystemExit(f"expected one tel-ai wheel for {tag}, found {[p.name for p in wheels]}")

    with tempfile.TemporaryDirectory(prefix="tel-python-wheel-smoke-") as temp:
        root = Path(temp)
        venv = root / ".venv"
        subprocess.run([sys.executable, "-m", "venv", str(venv)], check=True)
        python = venv / ("Scripts/python.exe" if sys.platform == "win32" else "bin/python")
        subprocess.run([str(python), "-m", "pip", "install", "--disable-pip-version-check", str(wheels[0])], check=True)
        env = os.environ.copy()
        env.pop("TEL_BIN", None)
        subprocess.run([str(python), "-c", VERIFY_INSTALLED_WHEEL], cwd=root, env=env, check=True)


if __name__ == "__main__":
    main()
