"""Native settings for the Kubernetes contract's synthetic provider."""
import io
import json
import tarfile

ENDPOINT = "http://model:8080"
BINARIES = {"claude-code": "claude", "codex": "codex", "gemini-cli": "gemini", "opencode": "opencode", "pi": "pi", "kimi": "kimi"}

# Fixed test-image profiles. No task payload supplies a runtime or tool path.
ISOLATED = {
    "codex": {"protocol": "responses.v1", "model_path": "/v1/responses", "model": "gpt-5", "task_prefix": ["exec"], "cache": "provider-codex-0.171-alpha.13"},
    "pi": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-5", "task_prefix": ["--mode", "json"], "cache": "provider-pi-1.7.0",
           "render": "mcp__report__render", "skill": "read"},
    "opencode": {"protocol": "chat-completions.v1", "model_path": "/v1/chat/completions", "model": "gpt-4.1", "task_prefix": ["run"], "cache": "provider-opencode-1.19.6",
                 "render": "report_render", "skill": "skill"},
}


def native_file_check(agent):
    """Checks downloaded native bytes; the SaaS client has no CLI knowledge."""
    if agent == "codex":
        return codex_file_session
    if agent == "pi":
        return pi_file_session
    if agent == "opencode":
        return opencode_file_session
    raise ValueError("unverified file runtime: " + agent)


def native_text_check(agent, raw, session):
    if agent == "opencode":
        native = opencode_session(raw, session)
        last = native["messages"][-1]["info"]
        assert last["role"] == "assistant" and last["finish"] == "stop" and last["time"]["completed"] >= last["time"]["created"]
        assert not last.get("error")
        return
    native = jsonl_session(raw)
    if agent == "codex":
        assert native[0]["type"] == "session_meta" and native[0]["payload"]["id"] == session
    elif agent == "pi":
        assert native[0]["type"] == "session" and native[0]["version"] == 3 and native[0]["id"] == session
    else:
        raise ValueError("unverified text runtime: " + agent)


def jsonl_session(raw):
    with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
        entries = [entry for entry in archive if entry.isfile() and entry.name.endswith(".jsonl")]
        assert len(entries) == 1, "expected exactly one native JSONL session"
        return [json.loads(line) for line in archive.extractfile(entries[0]).read().splitlines()]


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


def environment(agent):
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
