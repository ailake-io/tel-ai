import asyncio
import json
import os
import tempfile
import unittest
import uuid
from datetime import datetime, timezone
from unittest.mock import patch
from pathlib import Path

from tel import Agent, AgentRunError, FileMemoryStore, FileVectorStore, InMemoryProjectConversation, PostgresProjectConversationStore, PostgresVectorStore, Provider, ProviderFallback, RunResult, WorkflowDefinition, WorkflowWorker, get_mcp_prompt, load_skills, project_conversation_tools, read_mcp_resource, require_approval, retriever_tool, subagent_tool, tool, tools_from_mcp, vector_retriever_tool, wasm_tool


class SDKTests(unittest.TestCase):
    def test_agent_validates_required_tools(self):
        with self.assertRaisesRegex(ValueError, "not configured"):
            Agent(model="local", instructions="Use it.", required_tools=["missing"])
        @tool
        def lookup() -> dict[str, bool]:
            """Look up a fixture."""
            return {"ok": True}
        with self.assertRaisesRegex(ValueError, "unique"):
            Agent(model="local", instructions="Use it.", tools=[lookup], required_tools=["lookup", "lookup"])
        agent = Agent(model="local", instructions="Use it.", tools=[lookup], required_tools=["lookup"])
        self.assertEqual(agent.required_tools, ["lookup"])

    def test_agent_validates_deterministic_tool_sequence(self):
        @tool
        def lookup(query: str) -> dict[str, str]:
            """Look up a fixture."""
            return {"query": query}
        with self.assertRaisesRegex(ValueError, "unconfigured"):
            Agent(model="local", instructions="Use it.", tool_sequence=[{"tool": "missing", "arguments": {}}])
        with self.assertRaisesRegex(ValueError, "leave at least one"):
            Agent(model="local", instructions="Use it.", tools=[lookup], max_steps=1, tool_sequence=[{"tool": "lookup", "arguments": {}}])
        agent = Agent(model="local", instructions="Use it.", tools=[lookup], tool_sequence=[{"tool": "lookup", "arguments": {"query": {"$ref": "input"}}}])
        self.assertEqual(agent.tool_sequence[0]["tool"], "lookup")

    def test_postgres_adapters_use_injected_psycopg_connection_factory(self):
        class Connection:
            statements = []
            last_query = ""
            def __enter__(self):
                return self
            def __exit__(self, *_):
                return False
            def execute(self, query, params=None):
                self.statements.append((query, params))
                Connection.last_query = query
                class Cursor:
                    def fetchone(self):
                        return (1, "planner", "reviewer", "review this", datetime.now(timezone.utc))
                    def fetchall(self):
                        if "FROM \"tel_project_messages\"" in Connection.last_query:
                            return [(1, "planner", "reviewer", "review this", datetime.now(timezone.utc))]
                        return [("doc", "text", {"kind": "note"}, 0.99)]
                return Cursor()

        def factory(_dsn):
            return Connection()

        room = PostgresProjectConversationStore("postgres://test", connection_factory=factory)
        room.ensure_schema()
        self.assertEqual(room.send("planner", "review this", "reviewer")["id"], 1)
        self.assertEqual(room.read("reviewer")[0]["content"], "review this")

        vectors = PostgresVectorStore("postgres://test", 2, connection_factory=factory)
        vectors.ensure_schema()
        vectors.upsert([{"id": "doc", "text": "text", "vector": [1, 0], "metadata": {"kind": "note"}}])
        result = vectors.search([1, 0], metadata_filter={"kind": "note"})
        self.assertEqual(result[0]["document"]["id"], "doc")
        self.assertTrue(any("CREATE EXTENSION IF NOT EXISTS vector" in query for query, _ in Connection.statements))
        self.assertTrue(any("<=>" in query and "@>" in query for query, _ in Connection.statements))
        self.assertTrue(any("USING hnsw (embedding vector_cosine_ops)" in query for query, _ in Connection.statements))
        half = PostgresVectorStore("postgres://test", 2001, connection_factory=factory)
        half.ensure_schema()
        half.search([1.0] + [0.0] * 2000)
        self.assertTrue(any("embedding::halfvec(2001)" in query for query, _ in Connection.statements))
        binary = PostgresVectorStore("postgres://test", 4001, connection_factory=factory)
        binary.ensure_schema()
        binary.search([1.0] + [0.0] * 4000)
        self.assertTrue(any("binary_quantize(embedding)::bit(4001)" in query for query, _ in Connection.statements))
        self.assertTrue(any("binary_quantize(%s::vector)::bit(4001)" in query for query, _ in Connection.statements))

    @unittest.skipUnless(os.environ.get("TEL_TEST_DATABASE_URL"), "TEL_TEST_DATABASE_URL is not set")
    def test_postgres_adapters_against_pgvector_database(self):
        import psycopg
        dsn = os.environ["TEL_TEST_DATABASE_URL"]
        suffix = uuid.uuid4().hex[:12]
        message_table = f"py_messages_{suffix}"
        vector_table = f"py_vectors_{suffix}"
        half_table = f"py_half_{suffix}"
        binary_table = f"py_binary_{suffix}"
        room = PostgresProjectConversationStore(dsn, message_table)
        store = PostgresVectorStore(dsn, 2, vector_table)
        try:
            room.ensure_schema()
            room.send("planner", "review", "reviewer")
            room.send("planner", "broadcast")
            self.assertEqual([item["content"] for item in room.read("reviewer")], ["review", "broadcast"])
            self.assertEqual([item["content"] for item in room.read("other")], ["broadcast"])
            separate_room = PostgresProjectConversationStore(dsn, message_table, room_id="another-project")
            self.assertEqual(separate_room.read("reviewer"), [])

            store.ensure_schema()
            store.upsert([
                {"id": "policy", "text": "policy", "vector": [1, 0], "metadata": {"kind": "policy"}},
                {"id": "note", "text": "note", "vector": [0, 1], "metadata": {"kind": "note"}},
                {"id": "generic", "text": "generic", "vector": [0.8, 0.2]},
            ])
            hits = store.search([1, 0], metadata_filter={"kind": "policy"})
            self.assertEqual([hit["document"]["id"] for hit in hits], ["policy"])
            store.delete(["policy"])
            self.assertEqual([hit["document"]["id"] for hit in store.search([1, 0])], ["generic", "note"])
            for dimension, table in ((2001, half_table), (4001, binary_table)):
                high_dimension = PostgresVectorStore(dsn, dimension, table)
                high_dimension.ensure_schema()
                closest = [1.0] + [0.0] * (dimension - 1)
                other = [0.0, 1.0] + [0.0] * (dimension - 2)
                high_dimension.upsert([
                    {"id": "closest", "text": "closest", "vector": closest},
                    {"id": "other", "text": "other", "vector": other},
                ])
                self.assertEqual(high_dimension.search(closest, 1)[0]["document"]["id"], "closest")
        finally:
            with psycopg.connect(dsn) as connection:
                connection.execute(f'DROP TABLE IF EXISTS "{message_table}"')
                connection.execute(f'DROP TABLE IF EXISTS "{vector_table}"')
                connection.execute(f'DROP TABLE IF EXISTS "{half_table}"')
                connection.execute(f'DROP TABLE IF EXISTS "{binary_table}"')

    def test_tool_decorator_builds_strict_pydantic_schema(self):
        @tool
        def lookup(user_id: int, include_history: bool = False):
            """Look up a user."""
            return {"id": user_id, "history": include_history}

        self.assertEqual(lookup.name, "lookup")
        self.assertEqual(lookup.description, "Look up a user.")
        self.assertEqual(lookup.input_model.model_validate({"user_id": 7}).user_id, 7)
        with self.assertRaises(Exception):
            lookup.input_model.model_validate({"user_id": 7, "extra": True})

    def test_sdk_answers_engine_tool_call_with_json_arguments(self):
        @tool
        async def multiply(value: int):
            return {"value": value * 7}

        class FakeStdin:
            def __init__(self):
                self.lines = []

            def write(self, data):
                self.lines.append(data)

            async def drain(self):
                return None

        class FakeProcess:
            def __init__(self):
                self.stdin = FakeStdin()

        process = FakeProcess()
        agent = Agent(model="local-model", instructions="Use tools.")
        asyncio.run(agent._answer_tool(
            process,
            {"type": "tool.call", "call_id": "c1", "tool": "multiply", "arguments": {"value": 6}},
            {"multiply": multiply},
        ))
        reply = json.loads(process.stdin.lines[0])
        self.assertEqual(reply, {"type": "tool.result", "call_id": "c1", "output": {"value": 42}})

    def test_tel_bin_overrides_engine_discovery(self):
        with patch.dict(os.environ, {"TEL_BIN": "/custom/tel"}):
            self.assertEqual(Agent._engine_path(), "/custom/tel")

    def test_provider_capabilities_can_match_local_endpoint(self):
        provider = Provider.openai_compatible(
            "http://localhost:11434/v1", streaming=False, structured_output=False
        )
        self.assertFalse(provider.streaming)
        self.assertTrue(provider.tool_calling)
        self.assertFalse(provider.structured_output)

    def test_native_provider_helpers_set_protocol_and_environment(self):
        anthropic = Provider.anthropic()
        gemini = Provider.gemini()
        self.assertEqual((anthropic.protocol, anthropic.api_key_env), ("anthropic", "ANTHROPIC_API_KEY"))
        self.assertEqual((gemini.protocol, gemini.api_key_env), ("gemini", "GEMINI_API_KEY"))

    def test_azure_bedrock_vertex_helpers(self):
        azure = Provider.azure_openai("https://resource.openai.azure.com/openai/v1")
        self.assertEqual((azure.protocol, azure.api_key_env), ("azure-openai", "AZURE_OPENAI_API_KEY"))
        self.assertTrue(Provider.bedrock().streaming)
        self.assertTrue(Provider.vertex(project="project").streaming)
        self.assertEqual(Provider.cohere().api_key_env, "COHERE_API_KEY")
        self.assertEqual(Provider.mistral().api_key_env, "MISTRAL_API_KEY")
        self.assertEqual(Provider.xai().base_url, "https://api.x.ai/v1")
        self.assertEqual(Provider.deepseek().api_key_env, "DEEPSEEK_API_KEY")
        self.assertFalse(Provider.deepseek().structured_output)

    def test_durable_workflow_worker_runs_versioned_steps(self):
        class FakeWorker(WorkflowWorker):
            def __init__(self):
                super().__init__([WorkflowDefinition("invoice", "v1", [lambda value, previous: {"amount": value["amount"]}, lambda value, previous: {"total": previous["amount"] + 2}])])
                self.claims = [
                    {"claimed": True, "run": {"id": "r1", "name": "invoice", "version": "v1", "step": 0, "attempts": 1, "input": {"amount": 5}, "outputs": [], "lease_token": "l1"}},
                    {"claimed": True, "run": {"id": "r1", "name": "invoice", "version": "v1", "step": 1, "attempts": 1, "input": {"amount": 5}, "outputs": [{"amount": 5}], "lease_token": "l2"}},
                ]
                self.commits = []

            async def _command(self, command):
                if command["action"] == "claim":
                    return self.claims.pop(0)
                if command["action"] == "commit":
                    self.commits.append(command)
                    return {"ok": True}
                raise AssertionError(command)

        async def exercise():
            worker = FakeWorker()
            self.assertTrue(await worker.run_once())
            self.assertTrue(await worker.run_once())
            return worker

        worker = asyncio.run(exercise())
        self.assertEqual(worker.commits[0]["output"], {"amount": 5})
        self.assertFalse(worker.commits[0]["done"])
        self.assertEqual(worker.commits[1]["output"], {"total": 7})
        self.assertTrue(worker.commits[1]["done"])

    def test_workflow_worker_exposes_cancel_and_retry(self):
        async def exercise():
            worker = WorkflowWorker([])
            actions = []
            async def command(payload):
                actions.append(payload)
                return {"ok": True}
            worker._command = command
            await worker.cancel("run-1", "stop")
            await worker.retry("run-2")
            return actions
        actions = asyncio.run(exercise())
        self.assertEqual(actions, [
            {"action": "cancel", "id": "run-1", "reason": "stop"},
            {"action": "retry", "id": "run-2"},
        ])

    def test_workflow_approval_gate_pauses_before_protected_step(self):
        called = []
        async def step(_input, _previous):
            called.append(True)
            return {"charged": True}
        async def exercise():
            worker = WorkflowWorker([WorkflowDefinition("invoice", "v1", [step], approval_steps=(0,))])
            actions = []
            async def command(payload):
                actions.append(payload)
                if payload["action"] == "claim":
                    return {"claimed": True, "run": {"id": "r1", "name": "invoice", "version": "v1", "step": 0, "attempts": 1, "approved_step": -1, "input": {}, "outputs": [], "lease_token": "l1"}}
                return {"ok": True}
            worker._command = command
            result = await worker.run_once()
            return result, actions
        result, actions = asyncio.run(exercise())
        self.assertTrue(result)
        self.assertEqual(called, [])
        self.assertEqual(actions[1]["action"], "await_approval")

    def test_workflow_enqueue_follows_shared_idempotency_contract_vector(self):
        from pathlib import Path
        vector_path = Path(__file__).resolve().parents[3] / "testdata/contracts/workflow_enqueue.json"
        vector = json.loads(vector_path.read_text())
        async def exercise():
            worker = WorkflowWorker([])
            actions = []
            async def command(payload):
                actions.append(payload)
                return {"id": "run-1"}
            worker._command = command
            result = await worker.enqueue(vector["name"], vector["version"], vector["input"], idempotency_key=vector["idempotency_key"])
            return result, actions
        result, actions = asyncio.run(exercise())
        self.assertEqual(result, "run-1")
        self.assertEqual(actions, [vector])

    def test_workflow_lease_loss_signals_a_cooperative_python_step(self):
        observed = []
        async def step(_input, _previous, cancellation):
            observed.append(cancellation)
            await cancellation.wait()
            return {"cancelled": True}

        class FakeWorker(WorkflowWorker):
            async def _command(self, command):
                if command["action"] == "claim":
                    return {"claimed": True, "run": {"id": "r1", "name": "wait", "version": "v1", "step": 0, "attempts": 1, "input": None, "outputs": [], "lease_token": "l1"}}
                if command["action"] == "heartbeat":
                    raise RuntimeError("workflow lease lost")
                raise AssertionError(command)

        async def exercise():
            worker = FakeWorker([WorkflowDefinition("wait", "v1", [step])], lease_seconds=0.3)
            with self.assertRaisesRegex(RuntimeError, "workflow lease heartbeat failed"):
                await worker.run_once()

        asyncio.run(exercise())
        self.assertTrue(observed[0].cancelled)

    def test_openrouter_helper_sets_compatible_endpoint_and_key(self):
        provider = Provider.openrouter()
        self.assertEqual(provider.protocol, "openai-compatible")
        self.assertEqual(provider.name, "openrouter")
        self.assertEqual(provider.base_url, "https://openrouter.ai/api/v1")
        self.assertEqual(provider.api_key_env, "OPENROUTER_API_KEY")

    def test_thread_persists_bounded_history(self):
        async def exercise(directory):
            agent = Agent(model="local", instructions="Remember context.")
            seen = []

            async def fake_run(input, *, on_event=None, history=None, thread_id=""):
                seen.append((input, list(history or [])))
                return RunResult(f"answer:{input}", f"trace-{len(seen)}", 1, {})

            agent._run = fake_run
            thread = agent.thread("customer-1", memory=FileMemoryStore(directory), max_messages=4)
            await thread.run("first")
            await thread.run("second")
            return seen, FileMemoryStore(directory).load("customer-1")

        with tempfile.TemporaryDirectory() as directory:
            seen, saved = asyncio.run(exercise(directory))
        self.assertEqual(seen[1][1], [
            {"role": "user", "content": "first"},
            {"role": "assistant", "content": "answer:first"},
        ])
        self.assertEqual(len(saved), 4)

    def test_thread_resume_commits_answer_and_forwards_checkpoint_id(self):
        async def exercise(directory):
            agent = Agent(model="local", instructions="Continue safely.")
            seen = []

            async def fake_run(input, **kwargs):
                seen.append((input, kwargs))
                return RunResult("resumed answer", "run-123", 3, {})

            agent._run = fake_run
            thread = agent.thread("customer-resume", memory=FileMemoryStore(directory))
            result = await thread.resume("run-123", "original question")
            return result, seen, FileMemoryStore(directory).load("customer-resume")

        with tempfile.TemporaryDirectory() as directory:
            result, seen, history = asyncio.run(exercise(directory))
        self.assertEqual(result.trace_id, "run-123")
        self.assertEqual(seen[0][1]["resume_run_id"], "run-123")
        self.assertEqual(seen[0][1]["thread_id"], "customer-resume")
        self.assertEqual(history, [
            {"role": "user", "content": "original question"},
            {"role": "assistant", "content": "resumed answer"},
        ])

    def test_agent_resume_sends_resume_run_id_to_engine(self):
        async def exercise():
            captured = {}

            class FakeStdin:
                def write(self, data):
                    captured["request"] = json.loads(data)
                async def drain(self):
                    return None
                def close(self):
                    return None

            class FakeStderr:
                async def read(self):
                    return b""

            class FakeProcess:
                def __init__(self):
                    self.stdin = FakeStdin()
                    self.stderr = FakeStderr()
                    self.stdout = asyncio.StreamReader()
                    self.stdout.feed_data(b'{"type":"run.resumed","run_id":"run-456"}\n')
                    self.stdout.feed_data(b'{"type":"result","run_id":"run-456","output":"ok","steps":2,"usage":{"input_tokens":1,"output_tokens":1}}\n')
                    self.stdout.feed_eof()
                    self.returncode = 0
                async def wait(self):
                    return 0

            async def spawn(*args, **kwargs):
                return FakeProcess()

            agent = Agent(
                model="local", instructions="Resume.",
                provider=Provider.with_fallbacks(
                    Provider.openai_compatible("http://primary/v1", name="primary"),
                    ProviderFallback(Provider.openrouter(), model="openrouter/model-id"),
                ),
            )
            with patch.object(Agent, "_engine_path", return_value="/fake/tel"), patch("asyncio.create_subprocess_exec", spawn):
                result = await agent.resume("run-456")
            return captured["request"], result

        request, result = asyncio.run(exercise())
        self.assertEqual(request["resume_run_id"], "run-456")
        self.assertEqual(request["provider"]["fallbacks"][0]["name"], "openrouter")
        self.assertEqual(request["provider"]["fallbacks"][0]["model"], "openrouter/model-id")
        self.assertEqual(result.trace_id, "run-456")
        self.assertEqual(result.output, "ok")

    def test_engine_failure_exposes_checkpoint_run_id(self):
        async def exercise():
            class FakeStdin:
                def write(self, _data):
                    return None
                async def drain(self):
                    return None
                def close(self):
                    return None

            class FakeStderr:
                async def read(self):
                    return b"provider interrupted"

            class FakeProcess:
                def __init__(self):
                    self.stdin = FakeStdin()
                    self.stderr = FakeStderr()
                    self.stdout = asyncio.StreamReader()
                    self.stdout.feed_data(b'{"type":"run.failed","run_id":"run-789"}\n')
                    self.stdout.feed_eof()
                    self.returncode = 1
                async def wait(self):
                    return 1

            async def spawn(*_args, **_kwargs):
                return FakeProcess()

            agent = Agent(model="local", instructions="Resume me.")
            with patch.object(Agent, "_engine_path", return_value="/fake/tel"), patch("asyncio.create_subprocess_exec", spawn):
                with self.assertRaises(AgentRunError) as raised:
                    await agent.run("question")
            return raised.exception

        error = asyncio.run(exercise())
        self.assertEqual(error.run_id, "run-789")

    def test_subagent_tool_enforces_parent_depth_and_returns_usage(self):
        child = Agent(model="local", instructions="Research.")

        async def fake_child(input, **kwargs):
            self.assertEqual(input, "find facts")
            self.assertEqual(kwargs["max_steps"], 3)
            return RunResult({"fact": "42"}, "child-trace", 2, {"input_tokens": 4, "output_tokens": 2})

        child._run = fake_child
        delegated = subagent_tool("research", "Research facts.", child)
        with self.assertRaisesRegex(ValueError, "max_delegation_depth"):
            Agent(model="local", instructions="Delegate.", tools=[delegated])
        parent = Agent(model="local", instructions="Delegate.", tools=[delegated], max_delegation_depth=1)

        class FakeStdin:
            def __init__(self):
                self.lines = []
            def write(self, data):
                self.lines.append(data)
            async def drain(self):
                return None

        class FakeProcess:
            def __init__(self):
                self.stdin = FakeStdin()

        process = FakeProcess()
        asyncio.run(parent._answer_tool(process, {
            "tool": "research", "call_id": "call-1", "arguments": {"input": "find facts"},
            "delegation_depth": 1, "max_delegation_depth": 1,
            "remaining_steps": 3, "remaining_output_tokens": 10,
        }, {"research": delegated}))
        response = json.loads(process.stdin.lines[0])
        self.assertTrue(response["delegated"])
        self.assertEqual(response["steps"], 2)
        self.assertEqual(response["usage"]["output_tokens"], 2)

    def test_mcp_tools_resources_and_prompts(self):
        class FakeMCP:
            async def list_tools(self):
                return {"tools": [{
                    "name": "lookup", "description": "Look up a record.",
                    "inputSchema": {"type": "object", "properties": {"id": {"type": "integer"}}, "required": ["id"]},
                }]}

            async def call_tool(self, name, arguments):
                return {"content": [{"type": "text", "text": json.dumps({"name": name, "id": arguments["id"]})}]}

            async def read_resource(self, uri):
                return {"contents": [{"uri": uri, "text": "resource data"}]}

            async def get_prompt(self, name, arguments):
                return {"messages": [{"role": "user", "content": {"type": "text", "text": name}}]}

        async def exercise():
            client = FakeMCP()
            available = await tools_from_mcp(client)
            args = available[0].input_model.model_validate({"id": 7})
            result = await available[0].execute(**args.model_dump())
            resource = await read_mcp_resource(client, "file://guide")
            prompt = await get_mcp_prompt(client, "summarize")
            return result, resource, prompt

        result, resource, prompt = asyncio.run(exercise())
        self.assertEqual(result, {"name": "lookup", "id": 7})
        self.assertEqual(resource, "resource data")
        self.assertEqual(prompt[0]["role"], "user")

    def test_skills_load_metadata_progressively_and_confine_resources(self):
        with tempfile.TemporaryDirectory() as directory:
            skill_dir = os.path.join(directory, "summarize")
            os.makedirs(os.path.join(skill_dir, "references"))
            with open(os.path.join(skill_dir, "SKILL.md"), "w", encoding="utf-8") as file:
                file.write("---\nname: summarize\ndescription: Summarize reports.\n---\nUse concise bullets.\n")
            with open(os.path.join(skill_dir, "references", "style.md"), "w", encoding="utf-8") as file:
                file.write("Keep the language direct.")
            skills = load_skills(directory)
            agent = Agent(model="local", instructions="Help.", skills=skills)
            self.assertIn("summarize: Summarize reports.", agent.instructions)
            self.assertEqual(skills[0].read_resource("references/style.md"), "Keep the language direct.")
            with self.assertRaises(ValueError):
                skills[0].read_resource("../../outside.txt")

    def test_skills_accept_spec_fixture_with_optional_yaml_metadata(self):
        root = Path(__file__).resolve().parents[3] / "testdata" / "agent-skills"
        skills = load_skills(root)
        self.assertEqual(len(skills), 2)
        by_name = {skill.name: skill for skill in skills}
        self.assertIn("Use when working with PDF documents", by_name["pdf-processing"].description)
        self.assertEqual(
            by_name["literal-description"].description,
            "Preserve the first instruction sentence.\nKeep the second sentence on its own line.",
        )
        self.assertIn("searchable", by_name["pdf-processing"].read_resource("references/REFERENCE.md"))

    def test_skills_accept_quoted_description_and_crlf_frontmatter(self):
        with tempfile.TemporaryDirectory() as directory:
            skill_dir = Path(directory) / "quoted-description"
            skill_dir.mkdir()
            (skill_dir / "SKILL.md").write_bytes(
                b'---\r\nname: quoted-description\r\ndescription: "Keep # inside the quoted value" # trailing comment\r\nmetadata:\r\n  author: fixture\r\n---\r\nInstructions.\r\n'
            )
            skills = load_skills(directory)
            self.assertEqual(len(skills), 1)
            self.assertEqual(skills[0].description, "Keep # inside the quoted value")

    def test_retriever_tool_bounds_search_results(self):
        calls = []
        def search(query, limit):
            calls.append((query, limit))
            return [{"text": "relevant passage"}]
        selected = retriever_tool(search, top_k=3)
        arguments = selected.input_model.model_validate({"query": "budget"})
        result = selected.execute(**arguments.model_dump())
        self.assertEqual(calls, [("budget", 3)])
        self.assertEqual(result[0]["text"], "relevant passage")

    def test_file_vector_store_persists_search_and_delete(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "vectors" / "index.json"
            store = FileVectorStore(path)
            store.upsert([
                {"id": "guide", "text": "Closest guide", "vector": [0.9, 0.1], "metadata": {"kind": "guide"}},
                {"id": "other", "text": "Other direction", "vector": [0, 1]},
            ])
            results = FileVectorStore(path).search([1, 0], 1)
            self.assertEqual(results[0]["id"], "guide")
            self.assertEqual(results[0]["metadata"], {"kind": "guide"})
            if os.name != "nt":
                self.assertEqual(Path(path).stat().st_mode & 0o777, 0o600)
            store.delete(["guide"])
            self.assertEqual(FileVectorStore(path).search([1, 0], 1)[0]["id"], "other")
            with self.assertRaises(ValueError):
                store.upsert([{"id": "bad", "text": "Bad dimension", "vector": [1, 2, 3]}])

    def test_file_vector_store_can_delete_from_empty_index(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "vectors.json"
            store = FileVectorStore(path)
            store.upsert([{"id": "one", "text": "one", "vector": [1, 0]}])
            store.delete(["one"])
            reopened = FileVectorStore(path)
            self.assertEqual(reopened.search([1, 0]), [])

    def test_file_vector_store_filters_metadata(self):
        with tempfile.TemporaryDirectory() as directory:
            store = FileVectorStore(Path(directory) / "vectors.json")
            store.upsert([
                {"id": "other", "text": "other tenant", "vector": [1, 0], "metadata": {"tenant": "other"}},
                {"id": "target", "text": "target tenant", "vector": [0.8, 0.2], "metadata": {"tenant": "target", "active": True}},
            ])
            results = store.search([1, 0], metadata_filter={"tenant": "target", "active": True})
            self.assertEqual([item["id"] for item in results], ["target"])

    def test_project_conversation_tools_share_messages_between_agents(self):
        room = InMemoryProjectConversation()
        worker_tools = project_conversation_tools(room, "worker")
        reviewer_tools = project_conversation_tools(room, "reviewer")
        async def exercise():
            sent = await worker_tools[0].execute(**worker_tools[0].input_model.model_validate({
                "recipient": "reviewer", "content": "Parser is implemented; please review edge cases."
            }).model_dump())
            received = await reviewer_tools[1].execute(**reviewer_tools[1].input_model.model_validate({}).model_dump())
            other_tool = project_conversation_tools(room, "other")[1]
            other = await other_tool.execute(**other_tool.input_model.model_validate({}).model_dump())
            return sent, received, other
        sent, received, other = asyncio.run(exercise())
        self.assertEqual(sent["sender"], "worker")
        self.assertEqual([message["content"] for message in received], ["Parser is implemented; please review edge cases."])
        self.assertEqual(other, [])

    def test_project_conversation_bounds_retained_messages(self):
        room = InMemoryProjectConversation(max_messages=2)
        room.send("agent", "one")
        room.send("agent", "two")
        room.send("agent", "three")
        self.assertEqual([message["id"] for message in room.read("agent")], [2, 3])

    def test_provider_fallback_helper_keeps_order_and_approval_helper_marks_tool(self):
        primary = Provider.openai_compatible("http://primary/v1", name="primary")
        backup = Provider.openrouter()
        configured = Provider.with_fallbacks(primary, ProviderFallback(backup, model="openrouter/model"))
        self.assertEqual([(item.provider.name, item.model) for item in configured.fallbacks], [("openrouter", "openrouter/model")])
        selected = require_approval(tool(lambda value: value))
        self.assertTrue(selected.requires_approval)

    def test_protected_tool_waits_for_approval_callback(self):
        calls = []
        def change_setting(value: str):
            calls.append(value)
            return {"saved": value}
        selected = require_approval(tool(change_setting))

        class FakeStdin:
            def __init__(self):
                self.data = b""
            def write(self, data):
                self.data += data
            async def drain(self):
                return None

        class FakeProcess:
            def __init__(self):
                self.stdin = FakeStdin()

        event = {"call_id": "call-1", "tool": "change_setting", "arguments": {"value": "new"}, "requires_approval": True}
        async def exercise():
            denied = FakeProcess()
            await Agent(model="local", instructions="Review.", approve_tool=lambda _request: False)._answer_tool(denied, event, {selected.name: selected})
            allowed = FakeProcess()
            async def approve(_request):
                return True
            await Agent(model="local", instructions="Review.", approve_tool=approve)._answer_tool(allowed, event, {selected.name: selected})
            return json.loads(denied.stdin.data), json.loads(allowed.stdin.data)
        denied, allowed = asyncio.run(exercise())
        self.assertIn("denied", denied["error"])
        self.assertTrue(allowed["approved"])
        self.assertEqual(calls, ["new"])

    def test_vector_retriever_uses_embedding_callback(self):
        with tempfile.TemporaryDirectory() as directory:
            store = FileVectorStore(Path(directory) / "vectors.json")
            store.upsert([{"id": "one", "text": "matching text", "vector": [1.0, 0.0]}])
            selected = vector_retriever_tool(store, lambda _query: [1.0, 0.0], top_k=1)
            arguments = selected.input_model.model_validate({"query": "match"})
            results = asyncio.run(selected.execute(**arguments.model_dump()))
            self.assertEqual(results[0]["id"], "one")

    def test_wasm_tool_is_sent_to_engine_for_sandbox_execution(self):
        async def exercise(module_path):
            captured = {}

            class FakeStdin:
                def write(self, data):
                    captured["request"] = json.loads(data)
                async def drain(self):
                    return None
                def close(self):
                    return None

            class FakeStderr:
                async def read(self):
                    return b""

            class FakeProcess:
                def __init__(self):
                    self.stdin = FakeStdin()
                    self.stderr = FakeStderr()
                    self.stdout = asyncio.StreamReader()
                    self.stdout.feed_data(b'{"type":"result","run_id":"run-wasm","output":"ok","steps":1,"usage":{"input_tokens":1,"output_tokens":1}}\n')
                    self.stdout.feed_eof()
                    self.returncode = 0
                async def wait(self):
                    return 0

            async def spawn(*_args, **_kwargs):
                return FakeProcess()

            agent = Agent(model="local", instructions="Use the sandbox tool.", tools=[wasm_tool(
                "echo", "Echo JSON input", {"type": "object"}, module_path,
                timeout=2, memory_pages=4,
            )])
            with patch.object(Agent, "_engine_path", return_value="/fake/tel"), patch("asyncio.create_subprocess_exec", spawn):
                await agent.run("test")
            return captured["request"]

        with tempfile.TemporaryDirectory() as directory:
            module_path = Path(directory) / "echo.wasm"
            module_path.write_bytes(b"\x00asm\x01\x00\x00\x00")
            request = asyncio.run(exercise(module_path))
        self.assertEqual(request["tools"][0]["sandbox_module"], "AGFzbQEAAAA=")
        self.assertEqual(request["tools"][0]["sandbox"], {
            "timeout_millis": 2000,
            "memory_pages": 4,
            "max_input_bytes": 1 << 20,
            "max_output_bytes": 1 << 20,
        })


if __name__ == "__main__":
    unittest.main()
