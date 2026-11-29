"""Native Chat Completions fixture. All business work happens in native tools.

The model reads only its request, including native read results. It cannot read
the Skill package, report input or workspace on the fixture server filesystem.
"""
import json
import html
import re
import uuid

from model import ReportModel
from runtimes import ISOLATED


def content(value):
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        return "\n".join(content(item) for item in value)
    return value.get("text", "") if isinstance(value, dict) else ""


def reply(handler, body):
    if handler.server.adapter == "qwen-code":
        return qwen_reply(handler, body)
    if handler.server.adapter == "copilot":
        return copilot_reply(handler, body)
    if handler.server.adapter == "kimi":
        return kimi_reply(handler, body)
    runtime = ISOLATED[handler.server.adapter]
    render_name, skill_name = runtime["render"], runtime["skill"]
    messages = body["messages"]
    users = [content(message.get("content", "")) for message in messages if message.get("role") == "user"]
    latest = users[-1] if users else ""
    functions = {tool["function"]["name"]: tool["function"] for tool in body.get("tools", []) if tool.get("type") == "function"}
    render = functions.get(render_name)
    if render is None:
        if not any("Group region,amount_cents CSV" in text for text in users):
            return handler.send_error(400, "missing native report tool")
        answer = ReportModel.answer_for(handler, body)
        print("TEXT_MODEL written", flush=True)
        return emit(handler, body["model"], text=answer)
    if "workspace-only-" in json.dumps(body):
        return handler.send_error(400, "workspace marker leaked to model")
    if not any("Produce the file report" in text for text in users):
        return handler.send_error(400, "original native history missing")
    operation = next((op for match, op in (
        ("Hold the report tool", "hold"), ("Audit the saved report", "audit"),
        ("Revise the saved report", "revise"), ("Missing input report", "missing_input"),
        ("Simulate missing restored workspace", "lost_workspace")) if match in latest), "produce")
    skill = "policy" in render.get("parameters", {}).get("properties", {})
    call = "call_" + ("skill_" if skill else "file_") + operation + "_" + str(len(users))
    returned = [m for m in messages if m.get("role") == "tool" and m.get("tool_call_id") == call]
    if returned:
        confirmed = "written" in content(returned[-1].get("content", ""))
        print(("SKILL_MODEL " if skill else "FILE_MODEL ") + operation + (" written" if confirmed else " failed"), flush=True)
        return emit(handler, body["model"], text="done")
    args = {"operation": operation}
    if skill:
        read_id = "call_read_skill_" + str(len(users))
        read_results = [content(m.get("content", "")) for m in messages if m.get("role") == "tool" and m.get("tool_call_id") == read_id]
        if not read_results:
            # Pi advertises native Skill locations; a real read call must load
            # the manifest before the model can select its random policy.
            if skill_name == "skill" and skill_name in functions:
                return emit(handler, body["model"], call_id=read_id, name=skill_name, arguments={"name": "pinned-report"})
            locations = re.findall(r"(?:\(|<location>)(/[^\s<()]+/pinned-report/SKILL\.md)(?:\)|</location>)", json.dumps(body, ensure_ascii=False))
            if locations and skill_name == "read" and skill_name in functions:
                return emit(handler, body["model"], call_id=read_id, name=skill_name, arguments={"path": locations[-1]})
            args["policy"] = "missing-native-skill"
        else:
            policies = re.findall(r"SKILL_POLICY=([a-z0-9-]+)", read_results[-1])
            args["policy"] = policies[-1] if policies else "missing-native-skill"
    return emit(handler, body["model"], call_id=call, name=render_name, arguments=args)


KIMI_OPERATIONS = (("Hold the report tool", "hold"), ("Audit the saved report", "audit"),
                   ("Revise the saved report", "revise"), ("Missing input report", "missing_input"),
                   ("Simulate missing restored workspace", "lost_workspace"), ("Produce the file report", "produce"))
KIMI_ACTIVATION = "Skill tool loaded instructions for this request. Follow them.\n\n<skill-loaded "


def kimi_operation(question):
    try:
        spec = json.loads(question)
    except ValueError:
        spec = None
    if isinstance(spec, dict) and isinstance(spec.get("instruction"), str):
        question = spec["instruction"]
    for phrase, operation in KIMI_OPERATIONS:
        if phrase in question:
            return operation
    # The fixed native research probe used this explicit synthetic operation
    # marker. Keep that actual-wire replay separate from SaaS report wording.
    match = re.search(r"(?:^|\s)operation=(produce|revise|audit)(?:\s|$)", question)
    return match[1] if match else None


def kimi_reply(handler, body):
    """Fixed 2.8.1 native Skill adds a user context, not a tool-result manifest."""
    try:
        return _kimi_reply(handler, body)
    except (AssertionError, ValueError, TypeError, KeyError, AttributeError):
        return handler.send_error(400, "unsupported native Kimi request")


def _kimi_reply(handler, body):
    assert set(body) <= {"model", "messages", "tools", "prompt_cache_key", "max_tokens", "stream", "stream_options", "store"}
    assert body["model"] == ISOLATED["kimi"]["model"] and body["max_tokens"] == 2048 and body["stream"] is True
    assert body["stream_options"] == {"include_usage": True} and body.get("store", False) is False
    # Actual fixed typed-text capture omits tools entirely; absence declares
    # zero functions, just as an empty array does, and cannot authorize calls.
    declared = body.get("tools", [])
    assert isinstance(declared, list) and all(tool["type"] == "function" for tool in declared)
    functions = {tool["function"]["name"]: tool["function"] for tool in declared}
    assert len(functions) == len(declared), "duplicate native Kimi tools"
    messages = body["messages"]
    users = [(index, content(message.get("content", ""))) for index, message in enumerate(messages) if message["role"] == "user"]
    if not functions:
        originals = []
        for _, value in users:
            try:
                spec = json.loads(value)
            except ValueError:
                continue
            if isinstance(spec, dict) and isinstance(spec.get("input"), str):
                originals.append(spec["input"])
        assert any(value.startswith("region,amount_cents\n") for value in originals), "original text CSV missing"
        assert not any(message.get("tool_calls") or message["role"] == "tool" for message in messages)
        print("TEXT_MODEL written", flush=True)
        return emit(handler, body["model"], text=ReportModel.answer_for(handler, body))
    assert set(functions) in ({"mcp__report__render"}, {"mcp__report__render", "Skill"})
    assert "workspace-only-" not in json.dumps(body)
    # Native date/permission reminders and Skill activation are also role=user.
    # The last actual business question, not the last user/context message,
    # identifies the current turn and its operation.
    business = [(index, value) for index, value in users if not value.startswith(("<system-reminder>", KIMI_ACTIVATION))
                and kimi_operation(value) is not None]
    assert business and kimi_operation(business[0][1]) == "produce"
    start, question = business[-1]
    operation = kimi_operation(question)
    # Optional policy alone is still file mode. A required policy without a
    # native loader is the real missing-pin control: call MCP with an explicit
    # missing value so its failure, rather than local schema rejection, occurs.
    native_skill_activation = "Skill" in functions
    parameters = functions["mcp__report__render"]["parameters"]
    requires_policy = "policy" in parameters.get("required", [])
    assert not (native_skill_activation or requires_policy) or "policy" in parameters.get("properties", {})
    calls, returned = {}, {}
    for position, message in enumerate(messages[start:], start):
        for call in message.get("tool_calls", []):
            assert message["role"] == "assistant" and call["id"] not in calls and call["function"]["name"] in functions
            calls[call["id"]] = {"name": call["function"]["name"], "args": json.loads(call["function"]["arguments"]), "position": position}
        if message["role"] == "tool":
            identity = message["tool_call_id"]
            assert identity in calls and identity not in returned and calls[identity]["position"] < position
            returned[identity] = {"text": content(message["content"]), "position": position}
    renders = [(identity, call) for identity, call in calls.items() if call["name"] == "mcp__report__render"]
    assert len(renders) <= 1
    args = {"operation": operation}
    if requires_policy:
        args["policy"] = "missing-native-skill"
    if native_skill_activation:
        loaders = [(identity, call) for identity, call in calls.items() if call["name"] == "Skill"]
        assert len(loaders) <= 1
        if not loaders:
            assert not renders, "report ran before the current native Skill loader"
            return emit(handler, body["model"], call_id="call_skill_" + uuid.uuid4().hex, name="Skill",
                        arguments={"skill": "pinned-report", "args": question})
        identity, call = loaders[0]
        assert call["args"] == {"skill": "pinned-report", "args": question} and identity in returned
        activated = [(position, value) for position, value in users if position > returned[identity]["position"] and value.startswith(KIMI_ACTIVATION)]
        assert len(activated) <= 1, "duplicate current native Skill activation"
        args["policy"] = "missing-native-skill"
        if activated:
            assert not renders or activated[0][0] < renders[0][1]["position"], "Skill activation followed report execution"
            loaded = activated[0][1]
            head = loaded.split(">", 1)[0]
            attributes = {key: html.unescape(value) for key, value in re.findall(r'([A-Za-z]+)="([^"]*)"', head)}
            assert attributes["name"] == "pinned-report" and attributes["trigger"] == "model-tool" and attributes["source"] == "user"
            assert attributes["args"] == question and attributes["dir"].endswith("/.kimi-code/skills/pinned-report")
            policies = re.findall(r"SKILL_POLICY=([a-z0-9-]+)", loaded)
            assert len(policies) == 1
            args["policy"] = policies[0]
    if renders:
        identity, call = renders[0]
        assert call["args"] == args and identity in returned
        value = returned[identity]["text"].strip()
        written = value == "written" or re.fullmatch(r"Wall time: [0-9.]+ seconds\nwritten", value) is not None
        print(("SKILL_MODEL " if native_skill_activation or requires_policy else "FILE_MODEL ") + operation + (" written" if written else " failed"), flush=True)
        # Keep the real negative: native may say done after a durable tool error.
        # The adapter plus independent Session oracle must still reject it.
        return emit(handler, body["model"], text="done")
    return emit(handler, body["model"], call_id="call_report_" + uuid.uuid4().hex, name="mcp__report__render", arguments=args)


def copilot_plain(value):
    return re.sub(r"\A<current_datetime>[^<]+</current_datetime>\n\n", "", content(value))


def copilot_reply(handler, body):
    """Fixed BYOK wire only; policy comes from actual native Skill context."""
    try:
        return _copilot_reply(handler, body)
    except (AssertionError, ValueError, TypeError, KeyError, AttributeError):
        return handler.send_error(400, "unsupported native Copilot request")


def _copilot_reply(handler, body):
    assert set(body) <= {"model", "messages", "temperature", "top_p", "frequency_penalty", "presence_penalty", "max_tokens", "tools", "stream", "stream_options", "store"}
    assert body["model"] == ISOLATED["copilot"]["model"] and type(body["max_tokens"]) is int and body["max_tokens"] == getattr(handler.server, "output_budget", 2048)
    assert body["stream"] is True and body["stream_options"] == {"include_usage": True} and body.get("store", False) is False
    for key, expected in (("temperature", 0), ("top_p", .95), ("frequency_penalty", 0), ("presence_penalty", 0)):
        assert type(body[key]) in (int, float) and body[key] == expected
    declared = body.get("tools", [])
    assert isinstance(declared, list)
    functions = {}
    for tool in declared:
        assert set(tool) == {"type", "function"} and tool["type"] == "function"
        function = tool["function"]
        assert set(function) <= {"name", "description", "parameters"} and function["name"] not in functions
        functions[function["name"]] = function
    assert set(functions) in (set(), {"report-render"}, {"report-render", "skill"})
    messages = body["messages"]
    if not functions:
        assert not any(message.get("tool_calls") or message["role"] == "tool" for message in messages)
        plain = {**body, "messages": [{**message, "content": copilot_plain(message.get("content", ""))} for message in messages]}
        assert any('"input"' in message["content"] and "region,amount_cents" in message["content"] for message in plain["messages"] if message["role"] == "user")
        print("TEXT_MODEL written", flush=True)
        return emit(handler, body["model"], text=ReportModel.answer_for(handler, plain))
    assert "workspace-only-" not in json.dumps(body)
    parameters = functions["report-render"]["parameters"]
    assert parameters["type"] == "object" and "operation" in parameters["properties"] and set(parameters["properties"]) <= {"operation", "policy"}
    native_skill = "skill" in functions
    requires_policy = "policy" in parameters.get("required", [])
    if native_skill:
        assert set(functions["skill"]["parameters"]["properties"]) == {"skill"} and functions["skill"]["parameters"]["required"] == ["skill"]
    assert not (native_skill or requires_policy) or "policy" in parameters["properties"]
    business = [(i, copilot_plain(message.get("content", ""))) for i, message in enumerate(messages)
                if message["role"] == "user" and not copilot_plain(message.get("content", "")).startswith(("<skill-context ", "<system_reminder>"))
                and kimi_operation(copilot_plain(message.get("content", ""))) is not None]
    assert business and kimi_operation(business[0][1]) == "produce"
    start, question = business[-1]
    operation = kimi_operation(question)
    calls, results, contexts = {}, {}, []
    for position, message in enumerate(messages):
        for call in message.get("tool_calls", []):
            assert message["role"] == "assistant" and call["id"] not in calls and call["function"]["name"] in functions
            calls[call["id"]] = {"name": call["function"]["name"], "args": json.loads(call["function"]["arguments"]), "position": position}
        if message["role"] == "tool":
            identity = message["tool_call_id"]
            assert identity in calls and identity not in results and calls[identity]["position"] < position
            results[identity] = {"content": content(message["content"]), "position": position}
        value = content(message.get("content", ""))
        if message["role"] == "user" and value.startswith('<skill-context name="pinned-report">\n'):
            loaders = [identity for identity, call in calls.items() if call["name"] == "skill" and call["args"] == {"skill": "pinned-report"}
                       and identity in results and results[identity]["position"] < position
                       and results[identity]["content"] == 'Skill "pinned-report" loaded successfully. Follow the instructions in the skill context.']
            # Captured fixed native serialization has both zero and one final
            # LF after the same closed context; neither form changes its body.
            assert loaders and value.endswith(("\n</skill-context>", "\n</skill-context>\n"))
            policies = re.findall(r"SKILL_POLICY=([A-Za-z0-9_-]+)", value)
            assert len(policies) == 1
            contexts.append((position, policies[0]))
    current = [(identity, call) for identity, call in calls.items() if call["position"] > start]
    loaders = [(identity, call) for identity, call in current if call["name"] == "skill"]
    renders = [(identity, call) for identity, call in current if call["name"] == "report-render"]
    assert len(loaders) <= 1 and len(renders) <= 1
    args = {"operation": operation}
    if native_skill:
        if not contexts and not loaders:
            assert not renders
            return emit(handler, body["model"], call_id="call_skill_" + uuid.uuid4().hex, name="skill", arguments={"skill": "pinned-report"})
        if loaders:
            identity, call = loaders[0]
            assert call["args"] == {"skill": "pinned-report"} and identity in results
        args["policy"] = contexts[-1][1] if contexts else "missing-native-skill"
        if renders and contexts:
            assert contexts[-1][0] < renders[0][1]["position"]
    elif requires_policy:
        args["policy"] = "missing-native-skill"
    if renders:
        identity, call = renders[0]
        assert call["args"] == args and identity in results
        written = results[identity]["content"].strip() == "written"
        print(("SKILL_MODEL " if native_skill or requires_policy else "FILE_MODEL ") + operation + (" written" if written else " failed"), flush=True)
        return emit(handler, body["model"], text="done")
    return emit(handler, body["model"], call_id="call_report_" + uuid.uuid4().hex, name="report-render", arguments=args)


def emit(handler, model, text=None, call_id=None, name=None, arguments=None):
    common = {"id": "chatcmpl_" + uuid.uuid4().hex, "object": "chat.completion.chunk", "created": 1, "model": model}
    delta = {"role": "assistant"}
    if call_id:
        delta["tool_calls"] = [{"index": 0, "id": call_id, "type": "function", "function": {"name": name, "arguments": json.dumps(arguments)}}]
    else:
        delta["content"] = text
    chunks = [
        {**common, "choices": [{"index": 0, "delta": delta, "finish_reason": None}]},
        {**common, "choices": [{"index": 0, "delta": {}, "finish_reason": "tool_calls" if call_id else "stop"}]},
        {**common, "choices": [], "usage": {"prompt_tokens": 10, "completion_tokens": 3, "total_tokens": 13}},
    ]
    return handler.events([("", chunk) for chunk in chunks], done=True)


def qwen_question(value):
    """Read only native-request content; never inspect server-side Skill files."""
    if not value.startswith('Base directory for this skill: '):
        return value, None
    first, rest = value.split('\n', 1)
    assert first.endswith('/.qwen/extensions/agentmoor-pins/skills/pinned-report')
    body, invocation = rest.split('\n/agentmoor-pins:pinned-report ', 1)
    question, trailer = invocation.split('\n\nYour invocation arguments have been written verbatim', 1)
    assert trailer.endswith('<skill-args>' + question + '</skill-args>\n')
    policies = re.findall(r'SKILL_POLICY=([A-Za-z0-9_-]+)', body)
    assert len(policies) == 1
    return question, policies[0]


def qwen_operation(question):
    operation = kimi_operation(question)
    if operation is not None: return operation
    for name in ('produce', 'revise', 'audit'):
        if question.startswith(name + ' the synthetic report '): return name
    return None


def qwen_reply(handler, body):
    try:
        assert set(body) <= {'model', 'messages', 'max_tokens', 'stream', 'stream_options', 'tools', 'store'}
        # The trusted gateway adds store:false even when native wire omits it.
        # bool identity matters: JSON 0 must not pass as Python False.
        assert 'store' not in body or body['store'] is False
        assert body['model'] == getattr(handler.server, 'fixture_model', ISOLATED['qwen-code']['model']) and type(body['max_tokens']) is int and body['max_tokens'] == getattr(handler.server, 'output_budget', 2048)
        assert body['stream'] is True and body['stream_options'] == {'include_usage': True}
        messages = body['messages'];assert isinstance(messages, list) and messages
        functions = {}
        for tool in body.get('tools', []):
            assert tool['type'] == 'function' and set(tool) == {'type', 'function'}
            function = tool['function'];assert set(function) <= {'name', 'description', 'parameters'} and function['name'] == 'mcp__report__render' and function['name'] not in functions
            functions[function['name']] = function
        if not functions:
            assert not any(m.get('tool_calls') or m['role'] == 'tool' for m in messages)
            print('TEXT_MODEL written', flush=True)
            return emit(handler, body['model'], text=ReportModel.answer_for(handler, body))
        assert 'workspace-only-' not in json.dumps(body)
        users = []
        for i, message in enumerate(messages):
            if message['role'] != 'user': continue
            value = message.get('content', '')
            units = [value] if isinstance(value, str) else [part['text'] for part in value if part.get('type') == 'text']
            if isinstance(value, list):
                assert all(set(part) == {'type', 'text'} and part['type'] == 'text' and isinstance(part['text'], str) for part in value)
            for unit in units:
                if unit.startswith(('<system-reminder>', '<system_reminder>')): continue
                users.append((i, *qwen_question(unit)))
        business = [(i, question, policy) for i, question, policy in users if qwen_operation(question) is not None]
        assert business and qwen_operation(business[0][1]) == 'produce'
        assert len({i for i, _, _ in business}) == len(business)
        start, question, policy = business[-1];operation = qwen_operation(question)
        required = functions['mcp__report__render']['parameters'].get('required', [])
        args = {'operation': operation}
        if policy is not None or 'policy' in required: args['policy'] = policy or 'missing-native-skill'
        calls = []
        for message in messages[start+1:]:
            for call in message.get('tool_calls', []):
                assert call['type'] == 'function' and call['function']['name'] == 'mcp__report__render'
                assert json.loads(call['function']['arguments']) == args
                calls.append(call)
        assert len(calls) <= 1
        if calls:
            results = [m for m in messages[start+1:] if m['role'] == 'tool']
            assert len(results) == 1 and results[0].get('tool_call_id') == calls[0]['id']
            assert messages.index(results[0]) > next(i for i, m in enumerate(messages) if calls[0] in m.get('tool_calls', []))
            written = content(results[0]['content']).strip() == 'written'
            print(('SKILL_MODEL ' if 'policy' in args else 'FILE_MODEL ') + operation + (' written' if written else ' failed'), flush=True)
            return emit(handler, body['model'], text='done')
        assert not any(m['role'] == 'tool' for m in messages[start+1:])
        return emit(handler, body['model'], call_id='call_qwen_' + uuid.uuid4().hex, name='mcp__report__render', arguments=args)
    except (AssertionError, ValueError, TypeError, KeyError, AttributeError):
        return handler.send_error(400, 'unsupported native Qwen request')
