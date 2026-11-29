"""Native settings for the Kubernetes contract's synthetic provider."""
import json

ENDPOINT = "http://model:8080"
BINARIES = {"claude-code": "claude", "codex": "codex", "gemini-cli": "gemini", "opencode": "opencode", "pi": "pi", "kimi": "kimi"}


def native_file_check(agent):
    """Checks downloaded native bytes; the SaaS client has no CLI knowledge."""
    if agent == "codex":
        return codex_file_session
    if agent == "pi":
        return pi_file_session
    raise ValueError("unverified file runtime: " + agent)


def codex_file_session(raw, session, expected_arguments):
    native = [json.loads(line) for line in raw.splitlines()]
    assert native[0]["type"] == "session_meta" and native[0]["payload"]["id"] == session
    messages = [event["payload"] for event in native if event["type"] == "response_item"
                and event["payload"].get("type") == "message" and event["payload"].get("role") == "assistant"]
    assert messages[-1]["content"][-1]["text"] == "done"
    calls = [event["payload"] for event in native if event["type"] == "response_item" and event["payload"].get("type") == "function_call"]
    assert any("render" in call.get("name", "") and json.loads(call["arguments"]) == expected_arguments for call in calls)


def pi_file_session(raw, session, expected_arguments):
    native = [json.loads(line) for line in raw.splitlines()]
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
