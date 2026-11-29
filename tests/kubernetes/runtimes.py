"""Native settings for the Kubernetes contract's synthetic provider."""
import io
import json
import tarfile

from gemini_journal import current_turn as gemini_current_turn, file_turn as gemini_file_turn
from kimi_journal import current_turn as kimi_current_turn, file_turn as kimi_file_turn
from qwen_journal import current_turn as qwen_current_turn, file_turn as qwen_file_turn
from copilot_journal import current_turn as copilot_current_turn, file_turn as copilot_file_turn

ENDPOINT = "http://model:8080"
BINARIES = {"claude-code": "claude", "codex": "codex", "gemini-cli": "gemini", "opencode": "opencode", "pi": "pi", "kimi": "kimi", "copilot": "copilot", "qwen-code": "qwen"}

# Fixed test-image profiles. No task payload supplies a runtime or tool path.
ISOLATED = {
    "qwen-code": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-4.1",
                  "task_prefix": ["--auth-type", "openai"], "task_required_args": ["--output-format", "stream-json"],
                  "task_exclude_args": ["--version", "-v", "--help", "-h", "sessions"],
                  "counter_workspace": "/run/guest/run/workspace", "cache": "provider-qwen-0.29.0",
                  "dockerfile": "tests/kubernetes/Dockerfile.qwen", "render": "mcp__report__render", "skill": "native-extension-slash"},
    "codex": {"protocol": "responses.v1", "model_path": "/v1/responses", "model": "gpt-5", "task_prefix": ["exec"], "cache": "provider-codex-0.171-alpha.13"},
    "pi": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-5", "task_prefix": ["--mode", "json"], "cache": "provider-pi-1.7.0",
           "render": "mcp__report__render", "skill": "read"},
    "opencode": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-4.1", "task_prefix": ["run"], "cache": "provider-opencode-1.19.6",
                 "render": "report_render", "skill": "skill"},
    "claude-code": {"protocol": "messages.v1", "model_path": "/v1/messages?beta=true", "model": "claude-sonnet-4-6", "task_prefix": ["--bare"],
                    "cache": "provider-claude-2.1.330", "render": "mcp__report__render", "skill": "native-plugin-slash"},
    "gemini-cli": {"protocol": "generate-content.v1", "model_path": "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse",
                   "model": "gemini-2.5-flash", "task_prefix": ["--skip-trust"], "task_exclude_args": ["--list-sessions"],
                   "counter_workspace": "/run/guest/run/workspace", "cache": "provider-gemini-0.70.0",
                   "render": "mcp_report_render", "skill": "activate_skill"},
    "kimi": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-4.1",
             "task_prefix": ["--skills-dir"], "task_required_args": ["-p"], "task_exclude_args": ["--version", "-V"],
             "counter_workspace": "/run/guest/run/workspace",
             "cache": "provider-kimi-2.8.1", "render": "mcp__report__render", "skill": "Skill"},
    "copilot": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-4.1",
                "task_prefix": ["--no-auto-update"], "task_required_args": ["-p"],
                "counter_workspace": "/run/guest/run/workspace", "cache": "provider-copilot-1.0.117",
                "render": "report-render", "skill": "skill"},
}


def is_native_task(runtime, arguments):
    prefix = runtime["task_prefix"]
    return (arguments[:len(prefix)] == prefix and all(arg in arguments for arg in runtime.get("task_required_args", []))
            and not any(arg in arguments for arg in runtime.get("task_exclude_args", [])))


def native_file_check(agent, expected_skill_manifest=None, expected_skill_members=None):
    """Checks downloaded native bytes; the SaaS client has no CLI knowledge."""
    if agent == "codex":
        return codex_file_session
    if agent == "pi":
        return pi_file_session
    if agent == "opencode":
        return opencode_file_session
    if agent == "claude-code":
        return claude_file_session
    if agent == "gemini-cli":
        return gemini_file_session
    if agent == "kimi":
        return kimi_file_turn
    if agent == "qwen-code":
        original_events, observed = {}, set()
        def check(raw, session, arguments):
            proof = qwen_file_turn(raw, session, arguments, expected_skill_manifest)
            wire = proof["raw_events_bytes"]
            if (session, wire) not in observed and session in original_events:
                assert wire.startswith(original_events[session]), "Qwen changed previously observed raw history"
            if (session, wire) not in observed:
                original_events[session] = wire; observed.add((session, wire))
            return proof
        return check
    if agent == "copilot":
        original_events, observed = {}, set()
        def check(raw, session, arguments):
            proof = copilot_file_turn(raw, session, arguments, expected_skill_manifest, expected_skill_members)
            wire = proof["raw_events_bytes"]
            if (session, wire) not in observed and session in original_events:
                assert wire.startswith(original_events[session]), "Copilot changed or omitted previously observed original history"
            if (session, wire) not in observed:
                original_events[session] = wire
                observed.add((session, wire))
            return proof
        return check
    raise ValueError("unverified file runtime: " + agent)


def native_text_check(agent, raw, session):
    if agent == "qwen-code":
        qwen_current_turn(raw, session)
        return
    if agent == "copilot":
        copilot_current_turn(raw, session)
        return
    if agent == "kimi":
        kimi_current_turn(raw, session)
        return
    if agent == "opencode":
        native = opencode_session(raw, session)
        last = native["messages"][-1]["info"]
        assert last["role"] == "assistant" and last["finish"] == "stop" and last["time"]["completed"] >= last["time"]["created"]
        assert not last.get("error")
        return
    native = jsonl_session(raw, require_final_newline=agent == "gemini-cli")
    if agent == "codex":
        assert native[0]["type"] == "session_meta" and native[0]["payload"]["id"] == session
    elif agent == "pi":
        assert native[0]["type"] == "session" and native[0]["version"] == 3 and native[0]["id"] == session
    elif agent == "claude-code":
        claude_current_turn(native, session)
    elif agent == "gemini-cli":
        turn = gemini_current_turn(native, session)
        assert not any(message.get("toolCalls") for message in turn)
    else:
        raise ValueError("unverified text runtime: " + agent)


def jsonl_session(raw, require_final_newline=False):
    with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
        entries = [entry for entry in archive if entry.isfile() and entry.name.endswith(".jsonl")]
        assert len(entries) == 1, "expected exactly one native JSONL session"
        native = archive.extractfile(entries[0]).read()
        if require_final_newline:
            assert native.endswith(b"\n"), "native journal must have a complete final line"
        return [json.loads(line) for line in native.splitlines()]


def gemini_file_session(raw, session, expected_arguments):
    gemini_file_turn(jsonl_session(raw, require_final_newline=True), session, expected_arguments)


def codex_file_session(raw, session, expected_arguments):
    native = jsonl_session(raw)
    assert native[0]["type"] == "session_meta" and native[0]["payload"]["id"] == session
    messages = [event["payload"] for event in native if event["type"] == "response_item"
                and event["payload"].get("type") == "message" and event["payload"].get("role") == "assistant"]
    assert messages[-1]["content"][-1]["text"] == "done"
    calls = [event["payload"] for event in native if event["type"] == "response_item" and event["payload"].get("type") == "function_call"]
    assert any("render" in call.get("name", "") and json.loads(call["arguments"]) == expected_arguments for call in calls)


def pi_file_session(raw, session, expected_arguments):
    native = jsonl_session(raw)
    assert native[0]["type"] == "session" and native[0]["version"] == 3 and native[0]["id"] == session
    messages = [event["message"] for event in native if event["type"] == "message"]
    assert messages[-1]["role"] == "assistant" and messages[-1]["stopReason"] == "stop"
    assert messages[-1]["content"] == [{"type": "text", "text": "done"}]
    calls = [block for message in messages if message["role"] == "assistant"
             for block in message["content"] if block.get("type") == "toolCall" and block.get("name") == "mcp__report__render"]
    assert calls[-1]["arguments"] == expected_arguments
    results = [m for m in messages if m["role"] == "toolResult" and m.get("toolCallId") == calls[-1]["id"]]
    assert len(results) == 1 and results[0]["isError"] is False
    assert type(results[0]["durationMs"]) is int and results[0]["durationMs"] >= 0
    assert results[0]["content"] == [{"type": "text", "text": "written"}]


def opencode_session(raw, session):
    native = json.loads(raw)
    assert native["info"]["id"] == session
    assert native["info"]["directory"] == "/run/guest/run/workspace"
    assert native["messages"] and all(m["info"]["sessionID"] == session for m in native["messages"])
    return native


def opencode_file_session(raw, session, expected_arguments):
    native_text_check("opencode", raw, session)
    native = opencode_session(raw, session)
    last = native["messages"][-1]
    assert [p["text"] for p in last["parts"] if p["type"] == "text"] == ["done"]
    users = [i for i, m in enumerate(native["messages"]) if m["info"]["role"] == "user"]
    assert users, "file result must follow the current native user turn"
    tools = [p for m in native["messages"][users[-1] + 1:] for p in m["parts"] if p["type"] == "tool"]
    calls = [p["callID"] for p in tools]
    assert all(isinstance(call, str) and call for call in calls) and len(calls) == len(set(calls))
    for part in tools:
        state = part["state"]
        assert part["tool"] in ("skill", "report_render") and state["status"] == "completed" and "error" not in state
        assert state["metadata"]["truncated"] is False and 0 < state["time"]["start"] <= state["time"]["end"]
    renders = [p for p in tools if p["tool"] == "report_render"]
    assert len(renders) == 1, "expected one report execution in the current native turn"
    part = renders[0]
    state = part["state"]
    assert state["status"] == "completed" and state["input"] == expected_arguments and state["output"] == "written"
    assert state["metadata"]["truncated"] is False and state["time"]["end"] >= state["time"]["start"]


def claude_file_session(raw, session, expected_arguments):
    events = jsonl_session(raw)
    turn = claude_current_turn(events, session)
    all_calls = [part for event in events if event.get("type") == "assistant"
                 for part in event["message"]["content"] if part.get("type") == "tool_use"]
    ids = [part.get("id") for part in all_calls]
    assert all(isinstance(call, str) and call.strip() for call in ids) and len(ids) == len(set(ids))
    calls = [(index, part) for index, event in enumerate(turn) if event["type"] == "assistant"
             for part in event["message"]["content"] if part.get("type") == "tool_use"]
    assert len(calls) == 1
    call_index, call = calls[0]
    assert call["name"] == "mcp__report__render" and call["input"] == expected_arguments
    results = [(index, part) for index, event in enumerate(turn) if event["type"] == "user" and isinstance(event["message"]["content"], list)
               for part in event["message"]["content"] if part.get("type") == "tool_result"]
    assert len(results) == 1
    result_index, result = results[0]
    assert call_index < result_index < len(turn) - 1 and result["tool_use_id"] == call["id"]
    assert result.get("is_error") is None or result.get("is_error") is False
    assert result["content"] == [{"type": "text", "text": "written"}]
    assert turn[-1]["message"]["content"] == [{"type": "text", "text": "done"}]


def claude_current_turn(events, session):
    # Unknown native bookkeeping remains opaque. Actual conversation rows must
    # all belong to the restored session, including user tool-result records.
    messages = [event for event in events if event.get("type") in ("user", "assistant")]
    assert messages and all(event.get("sessionId") == session for event in messages)
    for event in messages:
        message = event.get("message")
        assert isinstance(message, dict) and message.get("role") == event["type"]
        content = message.get("content")
        assert isinstance(content, str) or isinstance(content, list) and all(isinstance(part, dict) for part in content)
        if event["type"] == "assistant":
            assert isinstance(content, list)
    users = [index for index, event in enumerate(messages) if event["type"] == "user" and not event.get("isMeta")
             and not (isinstance(event["message"]["content"], list) and
                      any(part.get("type") == "tool_result" for part in event["message"]["content"]))]
    assert users, "native result must follow the current business user turn"
    turn = messages[users[-1]:]
    assert len(turn) > 1 and turn[-1]["type"] == "assistant", "historical completion cannot answer the current user turn"
    final = turn[-1]["message"]
    assert final.get("stop_reason") == "end_turn"
    assert any(part.get("type") == "text" and isinstance(part.get("text"), str) and part["text"].strip() for part in final["content"])
    return turn


def worker_configuration(agent):
    return {"control_dir": "/run/task/controller", "execution_policy": "trusted-local.v1"} if agent == "qwen-code" else {}


def environment(agent):
    if agent == "qwen-code":
        return {"OPENAI_BASE_URL": ENDPOINT + "/v1", "OPENAI_API_KEY": "fixture", "QWEN_MODEL": "agentmoor-qwen-test"}
    if agent == "copilot":
        return {"COPILOT_PROVIDER_TYPE": "openai", "COPILOT_PROVIDER_WIRE_API": "completions",
                "COPILOT_PROVIDER_BASE_URL": ENDPOINT + "/v1", "COPILOT_PROVIDER_API_KEY": "fixture",
                "COPILOT_PROVIDER_MODEL_ID": "gpt-4.1", "COPILOT_PROVIDER_WIRE_MODEL": "gpt-4.1",
                "COPILOT_PROVIDER_MAX_PROMPT_TOKENS": "131072", "COPILOT_PROVIDER_MAX_OUTPUT_TOKENS": "1024"}
    if agent == "kimi":
        return {"OPENAI_BASE_URL": ENDPOINT + "/v1", "OPENAI_API_KEY": "fixture", "KIMI_MODEL": "agentmoor-test"}
    if agent == "pi":
        return {"OPENAI_BASE_URL": ENDPOINT + "/v1", "OPENAI_API_KEY": "fixture", "PI_MODEL": "agentmoor-test"}
    if agent == "opencode":
        return {"XDG_DATA_HOME": "/run/task/native/data", "XDG_CONFIG_HOME": "/run/task/native/config",
                "XDG_STATE_HOME": "/run/task/native/state", "XDG_CACHE_HOME": "/run/task/native/cache",
                "OPENAI_API_KEY": "fixture", "OPENAI_BASE_URL": ENDPOINT + "/v1", "OPENCODE_MODEL": "openai/gpt-4.1",
                "OPENCODE_DISABLE_MODELS_FETCH": "1", "OPENCODE_DISABLE_AUTOUPDATE": "1"}
    if agent == "gemini-cli":
        return {"GEMINI_CLI_HOME": "/run/task/native", "GEMINI_API_KEY": "fixture",
                "GOOGLE_GEMINI_BASE_URL": ENDPOINT, "GEMINI_MODEL": "gemini-2.5-flash"}
    if agent == "codex":
        return {"OPENAI_API_KEY": "fixture", "OPENAI_BASE_URL": ENDPOINT + "/v1",
                "CODEX_HOME": "/run/task/native", "CODEX_MODEL": "gpt-5"}
    if agent == "claude-code":
        return {"CLAUDE_CONFIG_DIR": "/run/task/native", "ANTHROPIC_MODEL": "claude-sonnet-4-6",
                "ANTHROPIC_API_KEY": "fixture", "ANTHROPIC_BASE_URL": ENDPOINT,
                "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1"}
    raise ValueError(agent)
