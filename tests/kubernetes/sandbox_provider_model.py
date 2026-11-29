"""Private HTTPS scripted model for the real sandbox-provider acceptance.

The existing file/Skill models request actual native MCP calls and never read
or compute the report input. Only the trusted gateway knows this listener's
synthetic upstream key; it is unrelated to the guest's delegated capability.
"""
import argparse
import hmac
import io
import json
import os
from pathlib import Path
import ssl
import stat
import sys
import uuid
from http.server import ThreadingHTTPServer

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from file_model import FileModel
from fixture_provider import Handler
from model import ReportModel
from skill_model import SkillModel
from sandbox_provider_chat import reply as chat_reply
from sandbox_provider_messages import reply as messages_reply, VERSION as MESSAGES_VERSION, BETAS as MESSAGES_BETAS
from sandbox_provider_generate import reply as generate_reply
from runtimes import ISOLATED

MAX_REQUEST_BYTES = 2 << 20


def shared_key(path):
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NONBLOCK), "rb") as source:
        if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
            raise ValueError("model fixture requires a regular private key file")
        raw = source.read(4097)
    if len(raw) > 4096:
        raise ValueError("model fixture key exceeds its bound")
    key = raw.strip()
    if not key or any(value < 33 or value > 126 for value in key):
        raise ValueError("model fixture key is invalid")
    return key.decode("ascii")


def skill_request(body):
    """Select the existing Skill fixture from native wire data, not task IDs.

    The advertised policy argument also selects SkillModel for the no-Skill
    negative control, where the required native Skill injection is absent.
    """
    wire = json.dumps(body.get("input", []), ensure_ascii=False)
    if "[$pinned-report](" in wire or "SKILL_POLICY=" in wire:
        return True
    for namespace in body.get("tools", []):
        if namespace.get("type") != "namespace" or namespace.get("name") != "mcp__report":
            continue
        for tool in namespace.get("tools", []):
            parameters = tool.get("parameters", tool.get("inputSchema", {}))
            if tool.get("name") == "render" and "policy" in parameters.get("properties", {}):
                return True
    return False


def text_request(body):
    # Only this known synthetic text spec selects the text fixture. A missing
    # report MCP namespace must still fail the file/Skill fixture as before.
    for message in body.get("input", []):
        if not isinstance(message, dict) or message.get("role") != "user":
            continue
        content = message.get("content", [])
        blocks = [content] if isinstance(content, str) else content
        for block in blocks:
            value = block if isinstance(block, str) else block.get("text", "") if isinstance(block, dict) else ""
            try:
                spec = json.loads(value)
            except (ValueError, TypeError):
                continue
            if isinstance(spec, dict) and isinstance(spec.get("instruction"), str) and spec["instruction"].startswith("Group region,amount_cents CSV") and isinstance(spec.get("input"), str) and spec["input"].startswith("region,amount_cents\n"):
                return True
    return False


class TextModel:
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        answer = ReportModel.answer_for(self, body)
        ident = uuid.uuid4().hex
        item = {"type": "message", "id": "msg_" + ident, "role": "assistant", "status": "completed",
                "content": [{"type": "output_text", "text": answer, "annotations": []}]}
        response = {"id": "resp_" + ident, "object": "response", "created_at": 1, "status": "completed",
                    "model": body["model"], "output": [item],
                    "usage": {"input_tokens": 10, "output_tokens": 3, "total_tokens": 13}}
        events = [("response.created", {"response": {**response, "status": "in_progress", "output": []}}),
                  ("response.output_item.added", {"output_index": 0, "item": {**item, "content": [], "status": "in_progress"}}),
                  ("response.output_text.delta", {"output_index": 0, "content_index": 0, "item_id": item["id"], "delta": answer}),
                  ("response.output_item.done", {"output_index": 0, "item": item}),
                  ("response.completed", {"response": response})]
        print("TEXT_MODEL written", flush=True)
        self.events([(name, {"type": name, "sequence_number": index, **value})
                     for index, (name, value) in enumerate(events)], named=True)


def text_format_shape(body):
    text = body.get("text")
    if text is None:
        return {"format": "absent", "verbosity": "absent"}
    if not isinstance(text, dict):
        return {"format": "invalid-text-object", "verbosity": "unknown"}
    value = text.get("format")
    if value is None:
        format_shape = "absent"
    elif isinstance(value, dict) and value == {"type": "text"}:
        format_shape = {"type": "text"}
    elif isinstance(value, dict):
        # Never print schema property names, descriptions, defaults or enums.
        known_type = value.get("type")
        format_shape = {"type": known_type if known_type in ("text", "json_schema") else "other",
                        "member_count": len(value)}
    else:
        format_shape = "invalid-format-object"
    verbosity = text.get("verbosity", "absent")
    return {"format": format_shape, "verbosity": verbosity if verbosity in ("absent", "low", "medium", "high") else "other"}


class SandboxProviderModel(Handler):
    def send_error(self, code, message=None, explain=None):
        # Record the branch without echoing headers, input, message or key.
        print("SANDBOX_MODEL_REJECT code=" + str(int(code)), flush=True)
        return super().send_error(code, message, explain)

    def do_GET(self):
        self.send_error(404)

    def do_POST(self):
        expected_path = ISOLATED[self.server.adapter]["model_path"]
        if self.path != expected_path:
            return self.send_error(404)
        protocol = ISOLATED[self.server.adapter]["protocol"]
        messages, generate = protocol == "messages.v1", protocol == "generate-content.v1"
        credential_header = "X-Api-Key" if messages else "X-Goog-Api-Key" if generate else "Authorization"
        authorization = self.headers.get_all(credential_header, [])
        expected = self.server.upstream_key if messages or generate else "Bearer " + self.server.upstream_key
        if len(authorization) != 1 or not hmac.compare_digest(authorization[0].encode("utf-8"), expected.encode("ascii")):
            return self.send_error(401, "model fixture authentication rejected")
        if generate and (self.headers.get_all("Authorization") or self.headers.get_all("X-Api-Key")):
            return self.send_error(401, "unexpected upstream credential")
        if self.server.adapter in ("kimi", "copilot", "qwen-code") and any(self.headers.get_all(name) for name in ("X-Api-Key", "X-Goog-Api-Key", "Proxy-Authorization", "Cookie")):
            return self.send_error(401, "unexpected native upstream credential")
        if messages:
            if self.headers.get_all("Authorization"):
                return self.send_error(401, "unexpected upstream bearer credential")
            versions, betas = self.headers.get_all("Anthropic-Version", []), self.headers.get_all("Anthropic-Beta", [])
            if versions != [MESSAGES_VERSION] or len(betas) != 1:
                return self.send_error(400, "unexpected Messages protocol headers")
            flags = [flag.strip() for flag in betas[0].split(",")]
            if len(flags) != len(MESSAGES_BETAS) or set(flags) != MESSAGES_BETAS:
                return self.send_error(400, "unexpected Messages beta set")
        lengths = self.headers.get_all("Content-Length", [])
        if len(lengths) != 1 or self.headers.get("Transfer-Encoding"):
            return self.send_error(400, "model fixture requires a bounded request")
        try:
            size = int(lengths[0])
        except ValueError:
            return self.send_error(400, "invalid request size")
        if not 0 < size <= MAX_REQUEST_BYTES:
            return self.send_error(413, "model fixture request exceeds its bound")
        raw = self.rfile.read(size)
        try:
            body = json.loads(raw)
            if generate:
                if len(raw) != size or not isinstance(body, dict) or not isinstance(body.get("contents"), list):
                    raise ValueError("invalid fixture envelope")
                print("SANDBOX_MODEL_AUTH verified adapter=" + self.server.adapter, flush=True)
                return generate_reply(self, body)
            if messages:
                if len(raw) != size or not isinstance(body, dict) or not isinstance(body.get("messages"), list) or not isinstance(body.get("model"), str):
                    raise ValueError("invalid fixture envelope")
                print("SANDBOX_MODEL_AUTH verified adapter=" + self.server.adapter, flush=True)
                return messages_reply(self, body)
            if ISOLATED[self.server.adapter]["protocol"] == "chat-completions.v1":
                if len(raw) != size or not isinstance(body, dict) or not isinstance(body.get("messages"), list) or not isinstance(body.get("model"), str):
                    raise ValueError("invalid fixture envelope")
                print("SANDBOX_MODEL_AUTH verified adapter=" + self.server.adapter, flush=True)
                return chat_reply(self, body)
            if len(raw) != size or not isinstance(body, dict) or not isinstance(body.get("input"), list) or not isinstance(body.get("tools"), list) or not isinstance(body.get("model"), str):
                raise ValueError("invalid fixture envelope")
            selected = TextModel if text_request(body) else SkillModel if skill_request(body) else FileModel
        except (ValueError, TypeError, AttributeError, KeyError):
            return self.send_error(400, "invalid model fixture request")
        kind = "text" if selected is TextModel else "skill" if selected is SkillModel else "file"
        print("SANDBOX_MODEL_AUTH verified kind=" + kind, flush=True)
        advertised = any(isinstance(namespace, dict) and namespace.get("type") == "namespace" and
                         namespace.get("name") == "mcp__report" and isinstance(namespace.get("tools"), list) and
                         any(isinstance(tool, dict) and tool.get("name") == "render" for tool in namespace["tools"])
                         for namespace in body["tools"])
        shape = {"users": sum(isinstance(item, dict) and item.get("role") == "user" for item in body["input"]),
                 "function_outputs": sum(isinstance(item, dict) and item.get("type") == "function_call_output" for item in body["input"]),
                 "mcp_report_render": advertised, "tools": len(body["tools"])}
        if selected is TextModel:
            shape["text"] = text_format_shape(body)
        print("SANDBOX_MODEL_SHAPE " + json.dumps(shape, sort_keys=True), flush=True)
        original = self.rfile
        self.rfile = io.BytesIO(raw)
        try:
            selected.do_POST(self)
        finally:
            self.rfile = original


def make_server(address, key, adapter="codex"):
    server = ThreadingHTTPServer(address, SandboxProviderModel)
    server.daemon_threads = True
    server.upstream_key = key
    server.adapter = adapter
    return server


def check():
    """Real loopback HTTP dispatch/auth smoke; TLS is checked by the E2E run."""
    import contextlib
    import threading
    import copy
    import html
    import urllib.error
    import urllib.request

    key = "explicit-synthetic-upstream-model-key"
    server = make_server(("127.0.0.1", 0), key)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    origin = "http://127.0.0.1:" + str(server.server_port)

    def request(body, token=key, path="/v1/responses", headers=None):
        raw = json.dumps(body).encode()
        call = urllib.request.Request(origin + path, data=raw, method="POST",
                                      headers=headers if headers is not None else {"Authorization": "Bearer " + token})
        try:
            with urllib.request.urlopen(call, timeout=3) as response:
                return response.status, response.read()
        except urllib.error.HTTPError as error:
            return error.code, error.read()

    def body(users, policy=False):
        properties = {"operation": {"type": "string"}}
        if policy:
            properties["policy"] = {"type": "string"}
        return {"model": "synthetic-fixed-model", "input": [{"role": "user", "content": text} for text in users],
                "tools": [{"type": "namespace", "name": "mcp__report", "tools": [
                    {"type": "function", "name": "render", "parameters": {"type": "object", "properties": properties}}]}]}

    def arguments(raw):
        for line in raw.decode().splitlines():
            if line.startswith("data: "):
                event = json.loads(line[6:])
                if event.get("type") == "response.output_item.done":
                    return json.loads(event["item"]["arguments"])
        raise AssertionError("native tool request event missing")

    def text_answer(raw):
        frames = raw.decode().strip().split("\n\n")
        names = []
        response = None
        delta = ""
        for index, frame in enumerate(frames):
            event, data = frame.splitlines()
            assert event.startswith("event: ") and data.startswith("data: ")
            value = json.loads(data[6:])
            assert value["type"] == event[7:] and value["sequence_number"] == index
            names.append(value["type"])
            if value["type"] == "response.output_text.delta":
                delta += value["delta"]
            if value["type"] == "response.completed":
                response = value["response"]
        assert names == ["response.created", "response.output_item.added", "response.output_text.delta", "response.output_item.done", "response.completed"]
        assert response["status"] == "completed" and response["output"][0]["content"][0]["text"] == delta
        return json.loads(delta)

    try:
        schema = {"type": "json_schema", "name": "must-not-be-logged", "schema": {"description": "private-description"}}
        diagnostic = text_format_shape({"text": {"format": schema, "verbosity": "private-verbosity"}})
        assert diagnostic == {"format": {"type": "json_schema", "member_count": 3}, "verbosity": "other"}
        assert "private" not in json.dumps(diagnostic) and "must-not-be-logged" not in json.dumps(diagnostic)
        file_body = body(["Produce the file report from input.txt."])
        status, raw = request(file_body)
        assert status == 200 and arguments(raw) == {"operation": "produce"}
        path = "/run/guest/private/skills/pinned-report/SKILL.md"
        skill_body = body(["<skill><path>" + path + "</path>SKILL_POLICY=policy-synthetic</skill>",
                           "Produce the file report from input.txt. [$pinned-report](" + path + ")"], policy=True)
        status, raw = request(skill_body)
        assert status == 200 and arguments(raw) == {"operation": "produce", "policy": "policy-synthetic"}
        status, raw = request(body(["Produce the file report from input.txt."], policy=True))
        assert status == 200 and arguments(raw)["policy"] == "missing-native-skill"
        text_spec = {"instruction": "Group region,amount_cents CSV by region and sum integer cents. Return JSON.",
                     "input": "region,amount_cents\neast-synthetic,105\nwest,31\neast-synthetic,-7\n"}
        history = [json.dumps(text_spec)]
        for message, expected in [
                (None, {"totals_cents": {"east-synthetic": 98, "west": 31}}),
                ("Repeat the totals from the original CSV. Confirmation " + "a" * 24,
                 {"totals_cents": {"east-synthetic": 98, "west": 31}, "confirmation": "a" * 24}),
                ("Recall the last confirmation and totals. Check " + "b" * 24,
                 {"totals_cents": {"east-synthetic": 98, "west": 31}, "confirmation": "a" * 24, "check": "b" * 24})]:
            if message is not None:
                history.append(message)
            text_body = body(history)
            text_body["tools"] = []
            text_body["text"] = {"format": {"type": "text"}, "verbosity": "low"}
            status, raw = request(text_body)
            assert status == 200 and text_answer(raw) == expected
        status, raw = request(file_body, token="not-the-upstream-key")
        assert status == 401 and key.encode() not in raw
        assert request(file_body, path="/v1/tasks/private")[0] == 404
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=3)
        assert not thread.is_alive()
    for adapter in ("pi", "opencode"):
        server = make_server(("127.0.0.1", 0), key, adapter)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        origin = "http://127.0.0.1:" + str(server.server_port)
        try:
            def chat(body):
                status, raw = request(body, path="/v1/chat/completions")
                assert status == 200 and raw.endswith(b"data: [DONE]\n\n")
                frames = [json.loads(line[6:]) for line in raw.decode().splitlines() if line.startswith("data: {")]
                return frames[0]["choices"][0]["delta"]

            render_name, skill_name = ISOLATED[adapter]["render"], ISOLATED[adapter]["skill"]
            location = "/run/guest/private/skills/pinned-report/SKILL.md"
            tools = [{"type": "function", "function": {"name": render_name, "parameters": {
                "type": "object", "properties": {"operation": {"type": "string"}, "policy": {"type": "string"}}}}},
                {"type": "function", "function": {"name": skill_name, "parameters": {"type": "object", "properties": {("path" if skill_name == "read" else "name"): {"type": "string"}}}}}]
            body = {"model": "synthetic-fixed-model", "messages": [
                {"role": "system", "content": "<location>" + location + "</location>"},
                {"role": "user", "content": [{"type": "text", "text": "Produce the file report from input.txt."}]}], "tools": tools}
            delta = chat(body)
            call, = delta["tool_calls"]
            assert call["function"]["name"] == skill_name and json.loads(call["function"]["arguments"]) == ({"path": location} if skill_name == "read" else {"name": "pinned-report"})
            body["messages"].extend([
                {"role": "assistant", "content": None, "tool_calls": [{k: v for k, v in call.items() if k != "index"}]},
                {"role": "tool", "tool_call_id": call["id"], "content": "SKILL_POLICY=policy-only-from-native-read"}])
            call, = chat(body)["tool_calls"]
            assert call["function"]["name"] == render_name
            assert json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "policy-only-from-native-read"}
            body["messages"].extend([
                {"role": "assistant", "content": None, "tool_calls": [{k: v for k, v in call.items() if k != "index"}]},
                {"role": "tool", "tool_call_id": call["id"], "content": "written"}])
            assert chat(body)["content"] == "done"
            assert request(body, token="not-the-upstream-key", path="/v1/chat/completions")[0] == 401
            assert request(body, path="/v1/responses")[0] == 404
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=3)
            assert not thread.is_alive()
    server = make_server(("127.0.0.1", 0), key, "kimi")
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    origin = "http://127.0.0.1:" + str(server.server_port)
    try:
        render, loader = "mcp__report__render", "Skill"

        def kimi_body(question, skill=False, text_only=False):
            properties = {"operation": {"type": "string"}}
            if skill:
                properties["policy"] = {"type": "string"}
            functions = [] if text_only else [{"type": "function", "function": {"name": render, "parameters": {"type": "object", "properties": properties}}}]
            if skill:
                functions.append({"type": "function", "function": {"name": loader, "parameters": {"type": "object", "properties": {"skill": {"type": "string"}, "args": {"type": "string"}}}}})
            return {"model": ISOLATED["kimi"]["model"], "messages": [{"role": "user", "content": question},
                    {"role": "user", "content": "<system-reminder>Synthetic native reminder.</system-reminder>"}],
                    "tools": functions, "max_tokens": 2048, "stream": True, "stream_options": {"include_usage": True}}

        def kimi_chat(value):
            status, raw = request(value, path="/v1/chat/completions")
            assert status == 200 and raw.endswith(b"data: [DONE]\n\n")
            return [json.loads(line[6:]) for line in raw.decode().splitlines() if line.startswith("data: {")][0]["choices"][0]["delta"]

        def native_tool(value, call, result):
            value["messages"].extend([{"role": "assistant", "content": None, "tool_calls": [{k: v for k, v in call.items() if k != "index"}]},
                                      {"role": "tool", "tool_call_id": call["id"], "content": result}])

        def native_activation(question, policy):
            # Synthetic emulation of captured native injection for this check;
            # the running fixture only reads real native request messages.
            return {"role": "user", "content": ('Skill tool loaded instructions for this request. Follow them.\n\n'
                    '<skill-loaded name="pinned-report" trigger="model-tool" source="user" dir="/private/home/.kimi-code/skills/pinned-report" args="'
                    + html.escape(question, quote=True) + '">\nSKILL_POLICY=' + policy + '\nARGUMENTS: ' + question + '\n</skill-loaded>\n')}

        question = "Produce the file report from input.txt."
        value = kimi_body(question)
        call, = kimi_chat(value)["tool_calls"]
        assert call["function"]["name"] == render and json.loads(call["function"]["arguments"]) == {"operation": "produce"}
        native_tool(value, call, "Wall time: 0.002 seconds\nwritten")
        assert kimi_chat(value)["content"] == "done"
        value["messages"][-1]["content"] = "Wall time: 0.001 seconds\nsynthetic report failed: FileNotFoundError"
        assert kimi_chat(value)["content"] == "done", "model must expose the native error/done false-success control"

        # Actual file MCP can advertise optional policy. It must neither load a
        # Skill nor invent a policy. The missing-pin MCP instead requires policy
        # without advertising a loader; reach that tool and preserve error/done.
        optional_policy = kimi_body(question)
        parameters = optional_policy["tools"][0]["function"]["parameters"]
        parameters["properties"]["policy"] = {"type": "string"}
        parameters["required"] = ["operation"]
        call, = kimi_chat(optional_policy)["tool_calls"]
        assert call["function"]["name"] == render and json.loads(call["function"]["arguments"]) == {"operation": "produce"}
        native_tool(optional_policy, call, "written")
        assert kimi_chat(optional_policy)["content"] == "done"
        missing_pin = kimi_body(question)
        parameters = missing_pin["tools"][0]["function"]["parameters"]
        parameters["properties"]["policy"] = {"type": "string"}
        parameters["required"] = ["operation", "policy"]
        call, = kimi_chat(missing_pin)["tool_calls"]
        assert call["function"]["name"] == render and json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "missing-native-skill"}
        native_tool(missing_pin, call, "Wall time: 0.001 seconds\nsynthetic report failed: no assigned skill")
        captured = io.StringIO()
        with contextlib.redirect_stdout(captured):
            assert kimi_chat(missing_pin)["content"] == "done"
        assert "SKILL_MODEL produce failed" in captured.getvalue(), "missing-pin must record the failed native tool, even when model says done"

        value = kimi_body(question, skill=True)
        call, = kimi_chat(value)["tool_calls"]
        assert call["function"]["name"] == loader and json.loads(call["function"]["arguments"]) == {"skill": "pinned-report", "args": question}
        native_tool(value, call, 'Skill "pinned-report" loaded inline. Follow its instructions.')
        value["messages"].append(native_activation(question, "policy-old"))
        call, = kimi_chat(value)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "policy-old"}
        native_tool(value, call, "Wall time: 0.002 seconds\nwritten")
        assert kimi_chat(value)["content"] == "done"
        value["messages"].append({"role": "assistant", "content": "done"})
        current_question = 'Audit the saved report. Current confirmation "quoted".'
        value["messages"].append({"role": "user", "content": current_question})
        call, = kimi_chat(value)["tool_calls"]
        assert call["function"]["name"] == loader and json.loads(call["function"]["arguments"])["args"] == current_question
        native_tool(value, call, 'Skill "pinned-report" loaded inline. Follow its instructions.')
        # Historical policy cannot substitute for a missing current activation.
        call_missing, = kimi_chat(value)["tool_calls"]
        assert json.loads(call_missing["function"]["arguments"])["policy"] == "missing-native-skill"
        stale = copy.deepcopy(value)
        stale["messages"].append(native_activation(question, "policy-old"))
        assert request(stale, path="/v1/chat/completions")[0] == 400
        value["messages"].append(native_activation(current_question, "policy-current"))
        call, = kimi_chat(value)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "audit", "policy": "policy-current"}
        native_tool(value, call, "written")
        assert kimi_chat(value)["content"] == "done"
        late = copy.deepcopy(value)
        activation = late["messages"].pop(-3)
        late["messages"].append(activation)
        assert request(late, path="/v1/chat/completions")[0] == 400
        spec = {"instruction": "Group region,amount_cents CSV and return totals_cents JSON.", "input": "region,amount_cents\neast,12\nwest,7\n"}
        text = kimi_body(json.dumps(spec), text_only=True)
        text.pop("tools")  # Actual fixed typed-text wire has no tools key.
        assert json.loads(kimi_chat(text)["content"]) == {"totals_cents": {"east": 12, "west": 7}}
        for change in ({"max_tokens": 2049}, {"model": "foreign"}, {"tools": None}, {"tools": [{"type": "function", "function": {"name": "Bash"}}]}):
            assert request({**text, **change}, path="/v1/chat/completions")[0] == 400
        assert request(text, token="wrong", path="/v1/chat/completions")[0] == 401
        assert request(text, path="/v1/chat/completions", headers={"Authorization": "Bearer " + key, "X-Api-Key": "extra"})[0] == 401
        assert request(text, path="/v1/responses")[0] == 404
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=3)
        assert not thread.is_alive()
    server = make_server(("127.0.0.1", 0), key, "copilot")
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    origin = "http://127.0.0.1:" + str(server.server_port)
    try:
        def copilot_body(question, skill=False, policy=False, required_policy=False, text_only=False):
            parameters = {"type": "object", "properties": {"operation": {"type": "string"}}, "required": ["operation"], "additionalProperties": False}
            if skill or policy or required_policy:
                parameters["properties"]["policy"] = {"type": "string"}
            if required_policy:
                parameters["required"].append("policy")
            tools = [] if text_only else [{"type": "function", "function": {"name": "report-render", "description": "synthetic report", "parameters": parameters}}]
            if skill:
                tools.insert(0, {"type": "function", "function": {"name": "skill", "parameters": {"type": "object", "properties": {"skill": {"type": "string"}}, "required": ["skill"]}}})
            return {"model": "gpt-4.1", "messages": [{"role": "user", "content": "<current_datetime>2026-11-29T00:00:00Z</current_datetime>\n\n" + question}],
                    "temperature": 0, "top_p": .95, "frequency_penalty": 0, "presence_penalty": 0, "max_tokens": 2048,
                    "stream": True, "stream_options": {"include_usage": True}, **({"tools": tools} if not text_only else {})}

        def copilot_chat(value):
            status, raw = request(value, path="/v1/chat/completions")
            assert status == 200 and raw.endswith(b"data: [DONE]\n\n")
            return [json.loads(line[6:]) for line in raw.decode().splitlines() if line.startswith("data: {")][0]["choices"][0]["delta"]

        value = copilot_body("Produce the file report from input.txt.", policy=True)
        call, = copilot_chat(value)["tool_calls"]
        assert call["function"]["name"] == "report-render" and json.loads(call["function"]["arguments"]) == {"operation": "produce"}
        native_tool(value, call, "written")
        assert copilot_chat(value)["content"] == "done"
        missing = copilot_body("Produce the file report from input.txt.", required_policy=True)
        call, = copilot_chat(missing)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "missing-native-skill"}
        native_tool(missing, call, "synthetic report failed: no assigned skill")
        captured = io.StringIO()
        with contextlib.redirect_stdout(captured):
            assert copilot_chat(missing)["content"] == "done"
        assert "SKILL_MODEL produce failed" in captured.getvalue()

        value = copilot_body("Produce the file report from input.txt.", skill=True)
        call, = copilot_chat(value)["tool_calls"]
        assert call["function"]["name"] == "skill" and json.loads(call["function"]["arguments"]) == {"skill": "pinned-report"}
        native_tool(value, call, 'Skill "pinned-report" loaded successfully. Follow the instructions in the skill context.')
        # Synthetic reproduction of the captured native context envelope. The
        # running model reads actual request text, never the original package.
        value["messages"].append({"role": "user", "content": '<skill-context name="pinned-report">\nBase directory for this skill: /private/home/.copilot/pinned-plugin/skills/pinned-report\n\nSKILL_POLICY=policy-current\n\n</skill-context>\n'})
        call, = copilot_chat(value)["tool_calls"]
        assert call["function"]["name"] == "report-render" and json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "policy-current"}
        native_tool(value, call, "written")
        assert copilot_chat(value)["content"] == "done"
        value["messages"].extend([{"role": "assistant", "content": "done"}, {"role": "user", "content": "<current_datetime>2026-11-29T00:01:00Z</current_datetime>\n\nAudit the saved report and restored marker."}])
        call, = copilot_chat(value)["tool_calls"]
        assert call["function"]["name"] == "report-render" and json.loads(call["function"]["arguments"]) == {"operation": "audit", "policy": "policy-current"}, "restored native context must not force another Skill loader"
        native_tool(value, call, "synthetic tool failure")
        captured = io.StringIO()
        with contextlib.redirect_stdout(captured):
            assert copilot_chat(value)["content"] == "done"
        assert "SKILL_MODEL audit failed" in captured.getvalue()
        spec = {"instruction": "Group region,amount_cents CSV and return totals_cents JSON.", "input": "region,amount_cents\neast,12\nwest,7\n"}
        text = copilot_body(json.dumps(spec), text_only=True)
        assert json.loads(copilot_chat(text)["content"]) == {"totals_cents": {"east": 12, "west": 7}}
        for changed in ({"max_tokens": 2049}, {"frequency_penalty": .001}, {"presence_penalty": None}, {"frequency_penalty": False}, {"tools": None}, {"model": "foreign"}, {"tools": [{"type": "function", "function": {"name": "bash", "parameters": {}}}]}):
            assert request({**text, **changed}, path="/v1/chat/completions")[0] == 400
        assert request(text, token="wrong", path="/v1/chat/completions")[0] == 401
        assert request(text, path="/v1/chat/completions", headers={"Authorization": "Bearer " + key, "X-Api-Key": "extra"})[0] == 401
        assert request(text, path="/v1/responses")[0] == 404
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=3)
        assert not thread.is_alive()
    server = make_server(("127.0.0.1", 0), key, "qwen-code")
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    origin = "http://127.0.0.1:" + str(server.server_port)
    try:
        def qwen_body(question, required_policy=False, optional_policy=False, text_only=False):
            properties = {"operation": {"type": "string"}}
            if required_policy or optional_policy:
                properties["policy"] = {"type": "string"}
            parameters = {"type": "object", "properties": properties,
                          "required": ["operation"] + (["policy"] if required_policy else []), "additionalProperties": False}
            return {"model": "gpt-4.1", "messages": [{"role": "user", "content": [
                {"type": "text", "text": "<system-reminder>synthetic native reminder</system-reminder>"},
                {"type": "text", "text": question}]}], "max_tokens": 2048,
                "stream": True, "stream_options": {"include_usage": True},
                **({} if text_only else {"tools": [{"type": "function", "function": {
                    "name": "mcp__report__render", "description": "synthetic report", "parameters": parameters}}]})}

        def qwen_chat(value):
            status, raw = request(value, path="/v1/chat/completions")
            assert status == 200 and raw.endswith(b"data: [DONE]\n\n")
            return [json.loads(line[6:]) for line in raw.decode().splitlines() if line.startswith("data: {")][0]["choices"][0]["delta"]

        def qwen_activation(question, policy):
            # Synthetic envelope from fixed native capture, not a live provider claim.
            return ("Base directory for this skill: /synthetic/home/.qwen/extensions/agentmoor-pins/skills/pinned-report\n"
                    "Important: ALWAYS resolve absolute paths from this base directory when working with skills.\n\n"
                    "SKILL_POLICY=" + policy + "\n\n/agentmoor-pins:pinned-report " + question
                    + "\n\nYour invocation arguments have been written verbatim to <skill-args-file>synthetic</skill-args-file>\n"
                    + "<skill-args>" + question + "</skill-args>\n")

        value = qwen_body("Produce the file report from input.txt.", optional_policy=True)
        # Native direct wire omits store. The trusted Chat gateway injects
        # store:false before this upstream fixture sees the same request.
        gateway_value = copy.deepcopy(value)
        gateway_value["store"] = False
        gateway_call, = qwen_chat(gateway_value)["tool_calls"]
        assert json.loads(gateway_call["function"]["arguments"]) == {"operation": "produce"}
        native_tool(gateway_value, gateway_call, "written")
        assert qwen_chat(gateway_value)["content"] == "done"
        call, = qwen_chat(value)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "produce"}, "optional policy must not imply Skill"
        native_tool(value, call, "written")
        assert qwen_chat(value)["content"] == "done"
        value = qwen_body(qwen_activation("Produce the file report from input.txt.", "policy-first"), required_policy=True)
        call, = qwen_chat(value)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "policy-first"}
        native_tool(value, call, "written")
        assert qwen_chat(value)["content"] == "done"
        value["messages"].extend([{"role": "assistant", "content": "done"}, {"role": "user", "content": [
            {"type": "text", "text": "<system-reminder>synthetic resumed permission</system-reminder>"},
            {"type": "text", "text": qwen_activation("Revise the saved report from input.txt.", "policy-current")}]}])
        call, = qwen_chat(value)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "revise", "policy": "policy-current"}, "old activation cannot replace current Skill content"
        native_tool(value, call, "synthetic actual tool error")
        captured = io.StringIO()
        with contextlib.redirect_stdout(captured):
            assert qwen_chat(value)["content"] == "done"
        assert "SKILL_MODEL revise failed" in captured.getvalue()
        value["messages"].extend([{"role": "assistant", "content": "done"}, {"role": "user", "content": "Audit the saved report and restored marker."}])
        call, = qwen_chat(value)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "audit", "policy": "missing-native-skill"}
        missing = qwen_body("Produce the file report from input.txt.", required_policy=True)
        call, = qwen_chat(missing)["tool_calls"]
        assert json.loads(call["function"]["arguments"]) == {"operation": "produce", "policy": "missing-native-skill"}
        native_tool(missing, call, "synthetic report failed: no assigned skill")
        captured = io.StringIO()
        with contextlib.redirect_stdout(captured): assert qwen_chat(missing)["content"] == "done"
        assert "SKILL_MODEL produce failed" in captured.getvalue()
        spec = {"instruction": "Group region,amount_cents CSV and return totals_cents JSON.", "input": "region,amount_cents\neast,12\nwest,7\n"}
        text = qwen_body(json.dumps(spec), text_only=True)
        assert json.loads(qwen_chat(text)["content"]) == {"totals_cents": {"east": 12, "west": 7}}
        for changed in ({"max_tokens": 2049}, {"model": "foreign"}, {"tools": None}, {"tools": [{"type": "function", "function": {"name": "Bash", "parameters": {}}}]},
                        {"store": True}, {"store": None}, {"store": 0}, {"store": "false"}):
            assert request({**text, **changed}, path="/v1/chat/completions")[0] == 400
        duplicate = qwen_body("Produce the file report from input.txt.")
        duplicate["tools"] *= 2
        assert request(duplicate, path="/v1/chat/completions")[0] == 400
        assert request(text, token="wrong", path="/v1/chat/completions")[0] == 401
        assert request(text, path="/v1/chat/completions", headers={"Authorization": "Bearer " + key, "X-Api-Key": "extra"})[0] == 401
        assert request(text, path="/v1/responses")[0] == 404
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=3)
        assert not thread.is_alive()
    server = make_server(("127.0.0.1", 0), key, "claude-code")
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    origin = "http://127.0.0.1:" + str(server.server_port)
    native_headers = {"X-Api-Key": key, "Anthropic-Version": MESSAGES_VERSION,
                      "Anthropic-Beta": ",".join(sorted(MESSAGES_BETAS))}
    try:
        def messages_request(body, headers=native_headers, path="/v1/messages?beta=true"):
            return request(body, path=path, headers=headers)

        def message_frames(body):
            status, raw = messages_request(body)
            assert status == 200 and raw.endswith(b"\n\n")
            frames = []
            for frame in raw.decode().removesuffix("\n\n").split("\n\n"):
                event, data = frame.splitlines()
                assert event.startswith("event: ") and data.startswith("data: ")
                value = json.loads(data[6:])
                assert event[7:] == value["type"]
                frames.append(value)
            assert [frame["type"] for frame in frames] == ["message_start", "content_block_start", "ping", "content_block_delta",
                                                          "content_block_stop", "message_delta", "message_stop"]
            assert frames[2] == {"type": "ping"}
            assert frames[0]["message"]["usage"]["cache_creation_input_tokens"] == 0
            assert frames[0]["message"]["usage"]["cache_read_input_tokens"] == 0
            frames = [frame for frame in frames if frame["type"] != "ping"]
            assert frames[0]["message"]["model"] == body["model"]
            return frames

        tool = {"name": "mcp__report__render", "input_schema": {"type": "object", "properties": {
            "operation": {"type": "string"}, "policy": {"type": "string"}}}}
        native = {"model": "synthetic-fixed-model", "messages": [{"role": "user", "content": [{"type": "text", "text":
                  "Base directory for this skill: /private/assigned/skill\nSKILL_POLICY=policy-current\nProduce the file report from input.txt."}]}], "tools": [tool]}
        frames = message_frames(native)
        call = frames[1]["content_block"]
        args = json.loads(frames[2]["delta"]["partial_json"])
        assert frames[4]["delta"]["stop_reason"] == "tool_use" and args == {"operation": "produce", "policy": "policy-current"}
        native["messages"].extend([
            {"role": "assistant", "content": [{**call, "input": args}]},
            {"role": "user", "content": [{"type": "tool_result", "tool_use_id": call["id"], "content": [{"type": "text", "text": "written"}]}]}])
        frames = message_frames(native)
        assert frames[2]["delta"] == {"type": "text_delta", "text": "done"} and frames[4]["delta"]["stop_reason"] == "end_turn"
        native["messages"].append({"role": "user", "content": [{"type": "text", "text": "Revise the saved report from input.txt."}]})
        frames = message_frames(native)
        assert json.loads(frames[2]["delta"]["partial_json"]) == {"operation": "revise", "policy": "missing-native-skill"}
        text_body = {"model": "synthetic-fixed-model", "messages": [{"role": "user", "content": [{"type": "text", "text": json.dumps(text_spec)}]}]}
        answer = json.loads(message_frames(text_body)[2]["delta"]["text"])
        assert answer == {"totals_cents": {"east-synthetic": 98, "west": 31}}
        assert messages_request(native, {**native_headers, "X-Api-Key": "wrong-upstream-key"})[0] == 401
        assert messages_request(native, {**native_headers, "Authorization": "Bearer " + key})[0] == 401
        assert messages_request(native, {**native_headers, "Anthropic-Version": "unknown"})[0] == 400
        assert messages_request(native, {**native_headers, "Anthropic-Beta": "unknown"})[0] == 400
        assert messages_request(native, path="/v1/messages?beta=false")[0] == 404
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=3)
        assert not thread.is_alive()
    server = make_server(("127.0.0.1", 0), key, "gemini-cli")
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    origin = "http://127.0.0.1:" + str(server.server_port)
    native_headers = {"X-Goog-Api-Key": key}
    native_path = ISOLATED["gemini-cli"]["model_path"]
    try:
        def generate_request(body, headers=native_headers, path=native_path):
            return request(body, path=path, headers=headers)

        def generate_parts(body):
            status, raw = generate_request(body)
            assert status == 200 and raw.endswith(b"\n\n")
            lines = raw.decode().splitlines()
            assert len(lines) == 2 and lines[0].startswith("data: ") and lines[1] == ""
            value = json.loads(lines[0][6:])
            candidate, = value["candidates"]
            assert candidate["index"] == 0 and candidate["finishReason"] == "STOP" and candidate["content"]["role"] == "model"
            assert value["modelVersion"] == ISOLATED["gemini-cli"]["model"]
            assert value["responseId"] and all(rating["blocked"] is False for rating in candidate["safetyRatings"])
            assert value["usageMetadata"]["thoughtsTokenCount"] == 0
            return candidate["content"]["parts"]

        def returned(call, response):
            return {"role": "user", "parts": [{"functionResponse": {"id": call["id"], "name": call["name"], "response": response}}]}

        tool = {"name": "mcp_report_render", "parametersJsonSchema": {"type": "object", "properties": {
            "operation": {"type": "string"}, "policy": {"type": "string"}}}}
        activation = {"name": "activate_skill", "parametersJsonSchema": {"type": "object", "properties": {"name": {"type": "string"}}}}
        native = {"contents": [{"role": "user", "parts": [{"text": "Produce the file report from input.txt."}]}],
                  "tools": [{"functionDeclarations": [tool, activation]}], "generationConfig": {"maxOutputTokens": 1024}}
        part, = generate_parts(native)
        call = part["functionCall"]
        assert call["name"] == "activate_skill" and call["args"] == {"name": "pinned-report"}
        native["contents"].extend([{"role": "model", "parts": [part]}, returned(call, {"output": "SKILL_POLICY=policy-current"})])
        part, = generate_parts(native)
        call = part["functionCall"]
        assert call["name"] == "mcp_report_render" and call["args"] == {"operation": "produce", "policy": "policy-current"}
        native["contents"].extend([{"role": "model", "parts": [part]}, returned(call, {"output": "<untrusted_context>\nwritten\n</untrusted_context>"})])
        assert generate_parts(native) == [{"text": "done"}]
        native["contents"].append({"role": "user", "parts": [{"text": "Revise the saved report from input.txt."}]})
        part, = generate_parts(native)
        assert part["functionCall"]["name"] == "activate_skill", "historical activation cannot satisfy the current turn"
        native["tools"] = [{"functionDeclarations": [tool]}]
        part, = generate_parts(native)
        assert part["functionCall"]["args"] == {"operation": "revise", "policy": "missing-native-skill"}
        # Native may say done even after an actual tool error. Preserve the
        # case so the adapter/checkpoint oracle must prove real tool success.
        native["contents"].extend([{"role": "model", "parts": [part]}, returned(part["functionCall"], {"error": "synthetic tool error"})])
        assert generate_parts(native) == [{"text": "done"}]
        text_body = {"contents": [{"role": "user", "parts": [{"text": json.dumps(text_spec)}]}]}
        assert json.loads(generate_parts(text_body)[0]["text"]) == {"totals_cents": {"east-synthetic": 98, "west": 31}}
        assert generate_request(native, {"X-Goog-Api-Key": "wrong-upstream-key"})[0] == 401
        assert generate_request(native, {**native_headers, "Authorization": "Bearer " + key})[0] == 401
        assert generate_request(native, {**native_headers, "X-Api-Key": key})[0] == 401
        assert generate_request(native, path=native_path.replace("gemini-2.5-flash", "other-model"))[0] == 404
        assert generate_request(native, path=native_path + "&key=foreign")[0] == 404
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=3)
        assert not thread.is_alive()
    print("sandbox provider scripted model checks passed", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    parser.add_argument("--adapter", choices=ISOLATED, default="codex")
    parser.add_argument("--listen", default="0.0.0.0")
    parser.add_argument("--port", type=int, default=8443)
    parser.add_argument("--tls-cert")
    parser.add_argument("--tls-key")
    parser.add_argument("--upstream-key-file")
    options = parser.parse_args()
    if options.check:
        return check()
    if not options.tls_cert or not options.tls_key or not options.upstream_key_file or not 1 <= options.port <= 65535:
        parser.error("TLS certificate/key, private upstream-key-file and a fixed port are required")
    key = shared_key(options.upstream_key_file)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.set_alpn_protocols(["http/1.1"])
    context.load_cert_chain(options.tls_cert, options.tls_key)
    with make_server((options.listen, options.port), key, options.adapter) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        print("SANDBOX_MODEL_READY tls=true port=" + str(options.port), flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()
