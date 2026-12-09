"""End-to-end durable approval against a real Engine binary (set TEL_BIN)."""

import asyncio
import json
import os
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import patch

from tel import Agent, Provider, require_approval, subagent_tool, tool

# model -> scripted replies; a reply is a tool call (name, args) or final text.
SCRIPTS: dict[str, list] = {}


class FakeChat(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        reply = SCRIPTS[body["model"]].pop(0)
        if isinstance(reply, tuple):
            message = {"role": "assistant", "content": "", "tool_calls": [
                {"id": f"call-{reply[0]}", "type": "function", "function": {"name": reply[0], "arguments": json.dumps(reply[1])}},
            ]}
        else:
            message = {"role": "assistant", "content": reply}
        payload = json.dumps({"choices": [{"message": message, "finish_reason": "stop"}], "usage": {"prompt_tokens": 1, "completion_tokens": 1}}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


@unittest.skipUnless(os.environ.get("TEL_BIN"), "TEL_BIN is required for Engine end-to-end tests")
class DurableApprovalEndToEnd(unittest.TestCase):
    def setUp(self):
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), FakeChat)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.provider = Provider.openai_compatible(f"http://127.0.0.1:{self.server.server_port}/v1", streaming=False)
        self.traces = tempfile.TemporaryDirectory()
        self.env = patch.dict(os.environ, {"TEL_TRACE_DIR": self.traces.name})
        self.env.start()
        self.paid: list[int] = []

    def tearDown(self):
        self.env.stop()
        self.server.shutdown()
        self.traces.cleanup()

    def pay_tool(self):
        def pay(amount: int) -> dict:
            self.paid.append(amount)
            return {"ok": True}
        return require_approval(tool(pay))

    def test_pending_approve_resume(self):
        SCRIPTS["leaf"] = [("pay", {"amount": 5}), "paid"]
        agent = Agent(model="leaf", instructions="Pay.", provider=self.provider, tools=[self.pay_tool()], approve_tool=lambda _r: "pending")

        async def exercise():
            paused = await agent.run("pay 5")
            self.assertEqual(paused.stop_reason, "awaiting_approval")
            self.assertTrue(paused.partial)
            [pending] = paused.pending_approvals
            self.assertEqual((pending["run_id"], pending["tool"]), (paused.trace_id, "pay"))
            again = await agent.resume(paused.trace_id)
            self.assertEqual(again.stop_reason, "awaiting_approval")
            await agent.approve(pending["run_id"], pending["call_id"])
            with self.assertRaises(RuntimeError):
                await agent.approve(pending["run_id"], pending["call_id"])
            return await agent.resume(paused.trace_id)

        final = asyncio.run(exercise())
        self.assertEqual(final.output, "paid")
        self.assertEqual(self.paid, [5])

    def test_pending_in_subagent_pauses_parent(self):
        SCRIPTS["leaf"] = [("pay", {"amount": 7}), "paid"]
        SCRIPTS["parent"] = [("child", {"input": "pay 7"}), "all done"]
        child = Agent(model="leaf", instructions="Pay.", provider=self.provider, tools=[self.pay_tool()], approve_tool=lambda _r: "pending")
        parent = Agent(model="parent", instructions="Delegate.", provider=self.provider, max_delegation_depth=1,
                       tools=[subagent_tool("child", "Pays.", child)])

        async def exercise():
            paused = await parent.run("go")
            self.assertEqual(paused.stop_reason, "awaiting_approval")
            [pending] = paused.pending_approvals
            self.assertNotEqual(pending["run_id"], paused.trace_id)
            await child.deny(pending["run_id"], pending["call_id"], "over budget")
            return await parent.resume(paused.trace_id)

        final = asyncio.run(exercise())
        self.assertEqual(final.output, "all done")
        self.assertEqual(self.paid, [])


if __name__ == "__main__":
    unittest.main()
