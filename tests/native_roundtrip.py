"""Run one installed CLI against a local fixture provider, capture, replace, resume.

Usage: python3 tests/native_roundtrip.py codex /absolute/path/to/codex
Requires make build. Each run uses new temporary state and synthetic credentials.
"""
import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import uuid
from contextlib import contextmanager
from http.server import ThreadingHTTPServer
from pathlib import Path

from fixture_provider import Handler

MOOR = str(Path(__file__).resolve().parents[1] / "bin/agentmoor")


def call(*args, cwd, env, timeout=60, input_text=None, raw_output=False):
    command = list(map(str, args))
    input_data = input_text.encode() if raw_output and input_text is not None else input_text
    proc = subprocess.run(command, cwd=cwd, env=env, text=not raw_output, capture_output=True,
                          stdin=subprocess.DEVNULL if input_text is None else None, input=input_data, timeout=timeout)
    if proc.returncode:
        detail = proc.stderr + proc.stdout
        if raw_output:
            detail = detail.decode(errors="replace")
        raise RuntimeError(f"{Path(command[0]).name} exited {proc.returncode}: {detail[-1800:]}")
    return proc.stdout if raw_output else proc.stdout.strip()


@contextmanager
def platform_service(root, env):
    data = root / "platform"
    call(MOOR, "init", "--data", data, cwd=root, env=env)
    proc = subprocess.Popen([MOOR, "serve", "--data", str(data), "--listen", "127.0.0.1:0"],
                            cwd=root, env=env, stdout=subprocess.PIPE, text=True)
    try:
        addr = proc.stdout.readline().strip().split()[-1]
        yield data, "http://" + addr
    finally:
        proc.terminate()
        proc.wait(timeout=15)
        proc.stdout.close()


def runtime_env(state, endpoint, agent=None):
    # Give the child process its own genuine user/config directories and no inherited credentials.
    state.mkdir(parents=True, exist_ok=True)
    if agent == "qwen-code":
        home = state / "home"
        env = {"PATH": os.environ["PATH"], "LANG": "en_US.UTF-8", "HOME": str(home), "CI": "true", "NO_COLOR": "1",
               "QWEN_HOME": str(home / ".qwen"), "QWEN_RUNTIME_DIR": str(home / ".qwen"),
               "QWEN_CONVERSATIONS_DIR": str(home / ".qwen/conversations"),
               "QWEN_CODE_MCP_APPROVALS_PATH": str(home / ".qwen/mcp-approvals.json"),
               "QWEN_CODE_HOOK_APPROVALS_PATH": str(home / ".qwen/hook-approvals.json"),
               "QWEN_CODE_TRUSTED_FOLDERS_PATH": str(home / ".qwen/trusted-folders.json"),
               "QWEN_CODE_SYSTEM_SETTINGS_PATH": str(home / "system-settings.json"),
               "QWEN_CODE_SYSTEM_DEFAULTS_PATH": str(home / "system-defaults.json"),
               "TMPDIR": str(state / "tmp"), "XDG_CONFIG_HOME": str(state / "config"), "XDG_DATA_HOME": str(state / "data"),
               "XDG_STATE_HOME": str(state / "state"), "XDG_CACHE_HOME": str(state / "cache"),
               "NODE_DISABLE_COMPILE_CACHE": "1", "DO_NOT_TRACK": "1", "DISABLE_TELEMETRY": "1",
               "NO_PROXY": "127.0.0.1,localhost", "QWEN_CODE_MAX_OUTPUT_TOKENS": "1024",
               "OPENAI_API_KEY": "fixture", "OPENAI_BASE_URL": endpoint + "/v1", "OPENAI_MODEL": "agentmoor-qwen-test"}
        for key in ("HOME", "QWEN_HOME", "QWEN_CONVERSATIONS_DIR", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"):
            Path(env[key]).mkdir(parents=True, exist_ok=True, mode=0o700)
        settings = Path(env["QWEN_CODE_SYSTEM_SETTINGS_PATH"])
        settings.write_text(json.dumps({"disableAllHooks": True}))
        settings.chmod(0o600)
        Path(env["QWEN_CODE_SYSTEM_DEFAULTS_PATH"]).write_text("{}")
        return env
    if agent == "copilot":
        home = state / "home"
        env = {"PATH": os.environ["PATH"], "LANG": "en_US.UTF-8", "HOME": str(home), "CI": "true", "NO_COLOR": "1",
               "TMPDIR": str(state / "tmp"), "COPILOT_HOME": str(home / ".copilot"), "COPILOT_CACHE_HOME": str(state / "cache"),
               "GH_CONFIG_DIR": str(state / "gh"), "XDG_CONFIG_HOME": str(state / "config"), "XDG_DATA_HOME": str(state / "data"),
               "XDG_STATE_HOME": str(state / "state"), "XDG_CACHE_HOME": str(state / "xdg-cache"),
               "COPILOT_OFFLINE": "true", "COPILOT_AUTO_UPDATE": "false", "COPILOT_PLUGIN_DIR_ONLY": "true",
               "COPILOT_DISABLE_LOGIN_SHELL_ENV": "true", "COPILOT_DISABLE_RESUME_AUTO_CD": "true",
               "COPILOT_MCP_TOOL_CACHE": "false", "COPILOT_TELEMETRY_DISABLED": "true", "USE_TGREP": "false",
               "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_SYSTEM": "/dev/null", "NO_PROXY": "127.0.0.1,localhost",
               "COPILOT_PROVIDER_TYPE": "openai", "COPILOT_PROVIDER_WIRE_API": "completions", "COPILOT_PROVIDER_BASE_URL": endpoint + "/v1",
               "COPILOT_PROVIDER_MODEL_ID": "gpt-4.1", "COPILOT_PROVIDER_WIRE_MODEL": "gpt-4.1", "COPILOT_PROVIDER_API_KEY": "fixture",
               "COPILOT_PROVIDER_MAX_PROMPT_TOKENS": "131072", "COPILOT_PROVIDER_MAX_OUTPUT_TOKENS": "1024"}
        for key in ("HOME", "TMPDIR", "COPILOT_HOME", "COPILOT_CACHE_HOME", "GH_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"):
            Path(env[key]).mkdir(parents=True, exist_ok=True, mode=0o700)
        return env
    env = {"PATH": os.environ["PATH"], "LANG": "en_US.UTF-8", "HOME": str(state),
           "TMPDIR": str(state / "tmp"), "CI": "true", "NO_COLOR": "1", "TERM": "dumb",
           "XDG_CONFIG_HOME": str(state / "config"), "XDG_STATE_HOME": str(state / "state"),
           "XDG_CACHE_HOME": str(state / "cache"), "XDG_DATA_HOME": str(state / "data"),
           "CLAUDE_CONFIG_DIR": str(state / "claude"), "CODEX_HOME": str(state / "codex"),
           "GEMINI_CLI_HOME": str(state / "gemini"), "GEMINI_API_KEY": "fixture",
           "PI_CODING_AGENT_DIR": str(state / ".pi/agent"), "PI_OFFLINE": "1",
           "KIMI_CODE_HOME": str(state / ".kimi-code"), "KIMI_CODE_TRUST_WORKSPACE": "0",
           "KIMI_CODE_NO_AUTO_UPDATE": "1", "KIMI_DISABLE_TELEMETRY": "1", "KIMI_DISABLE_CRON": "1",
           "KIMI_CODE_WATCH": "0", "KIMI_CODE_BACKGROUND_KEEP_ALIVE_ON_EXIT": "0",
           "KIMI_CODE_BACKGROUND_PRINT_BACKGROUND_MODE": "exit",
           "ANTHROPIC_BASE_URL": endpoint, "ANTHROPIC_API_KEY": "fixture",
           "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "GOOGLE_GEMINI_BASE_URL": endpoint,
           "OPENAI_API_KEY": "fixture", "OPENCODE_DISABLE_AUTOUPDATE": "1",
           "OPENCODE_DISABLE_MODELS_FETCH": "1", "DISABLE_TELEMETRY": "1",
           "NO_PROXY": "127.0.0.1,localhost", "DO_NOT_TRACK": "1"}
    if agent == "opencode":
        # --pure still initializes the native package manager. This synthetic
        # capture/resume test uses only bundled providers and must not install.
        env["npm_config_offline"] = "true"
    for key in ("TMPDIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "GEMINI_CLI_HOME"):
        Path(env[key]).mkdir(parents=True, exist_ok=True)
    settings = Path(env["GEMINI_CLI_HOME"]) / ".gemini/settings.json"
    settings.parent.mkdir(exist_ok=True)
    settings.write_text(json.dumps({"security": {"auth": {"selectedType": "gemini-api-key"}}}))
    return env


def validate_pi_turn(output, session, workspace):
    # JSONL records end at LF only: Unicode paragraph separators can occur in
    # valid message strings and must not split a native record.
    records = output.split("\n")
    if records and records[-1] == "":
        records.pop()
    try:
        events = [json.loads(record) for record in records]
    except (ValueError, TypeError) as error:
        raise ValueError("Pi returned invalid JSONL") from error
    if not events or any(not isinstance(event, dict) for event in events):
        raise ValueError("Pi returned no structured events")
    header = events[0]
    if (header.get("type") != "session" or header.get("version") != 3
            or header.get("id") != session or header.get("cwd") != str(workspace.resolve())
            or str(uuid.UUID(session)) != session
            or sum(event.get("type") == "session" for event in events) != 1):
        raise ValueError("Pi returned a different native session or workspace")
    assistants, ends, settled = [], [], []
    for index, event in enumerate(events):
        update = event.get("assistantMessageEvent", {})
        if (event.get("type") == "error" or event.get("error") is not None
                or event.get("errorMessage") or event.get("finalError") or event.get("isError") is True
                or event.get("aborted") is True
                or isinstance(update, dict) and update.get("type") == "error"):
            raise ValueError("Pi reported a failed or aborted turn")
        if event.get("type") == "message_end":
            message = event.get("message", {})
            if isinstance(message, dict) and message.get("role") == "assistant":
                if message.get("stopReason") in ("error", "aborted") or message.get("errorMessage"):
                    raise ValueError("Pi reported an unsuccessful assistant message")
                assistants.append((index, message))
        elif event.get("type") == "agent_end":
            ends.append((index, event))
        elif event.get("type") == "agent_settled":
            settled.append((index, event))
    if not assistants or len(ends) != 1 or len(settled) != 1:
        raise ValueError("Pi omitted its successful terminal events")
    index, message = assistants[-1]
    content = message.get("content")
    text = "".join(block.get("text", "") for block in content
                   if isinstance(block, dict) and block.get("type") == "text"
                   and isinstance(block.get("text"), str)) if isinstance(content, list) else ""
    final_messages = ends[0][1].get("messages")
    final_assistants = [item for item in final_messages
                        if isinstance(item, dict) and item.get("role") == "assistant"] if isinstance(final_messages, list) else []
    if (message.get("stopReason") != "stop" or not text.strip()
            or not final_assistants or final_assistants[-1].get("stopReason") != "stop"
            or final_assistants[-1].get("content") != content or final_assistants[-1].get("errorMessage")
            or ends[0][1].get("willRetry") is not False or settled[0][1].get("aborted") is not False
            or not index < ends[0][0] < settled[0][0] == len(events) - 1):
        raise ValueError("Pi did not finish a nonempty successful assistant turn")


KIMI_TEXT_PROMPT = "You are a text-only assistant. Reply directly without tools."


def kimi_session_directory(native, session):
    if (not isinstance(session, str) or not session.startswith("session_")
            or str(uuid.UUID(session.removeprefix("session_"))) != session.removeprefix("session_")):
        raise ValueError("Kimi returned an invalid native session ID")
    matches = list((native / "sessions").glob("*/" + session + "/state.json"))
    if len(matches) != 1:
        raise ValueError("Kimi needs exactly one assigned native session tree")
    return matches[0].parent


def kimi_records(raw):
    # Like stdout, the persisted wire is JSONL, split only at LF.
    lines = raw.split(b"\n") if isinstance(raw, bytes) else raw.split("\n")
    try:
        records = [json.loads(line) for line in lines if line.strip()]
    except (ValueError, TypeError) as error:
        raise ValueError("Kimi returned invalid JSONL") from error
    if not records or any(not isinstance(record, dict) for record in records):
        raise ValueError("Kimi returned no structured records")
    return records


def validate_kimi_turn(output, native, workspace, session=None, previous_wire=b""):
    events = kimi_records(output)
    hints = [event for event in events if event.get("role") == "meta" and event.get("type") == "session.resume_hint"]
    if (events[0].get("role") != "meta" or events[0].get("type") != "system.version"
            or events[0].get("version") != "2.8.1" or len(hints) != 1 or events[-1] != hints[0]
            or any(event.get("role") == "error" or event.get("error") is not None for event in events)):
        raise ValueError("Kimi omitted its successful version and session events")
    native_id = hints[0].get("session_id")
    if session is not None and native_id != session:
        raise ValueError("Kimi changed the assigned native session ID")
    if any(event.get("role") == "tool" or event.get("tool_calls") not in (None, []) for event in events):
        raise ValueError("Kimi emitted a tool event in stdout")
    replies = [event.get("content") for event in events if event.get("role") == "assistant"]
    if not replies or any(not isinstance(text, str) for text in replies) or not "".join(replies).strip():
        raise ValueError("Kimi returned no assistant text")
    directory = kimi_session_directory(native, native_id)
    state = json.loads((directory / "state.json").read_bytes())
    # SessionMeta.lastTurnReason is an optional asynchronous outcome mirror.
    # Only omission is permitted; explicit null or a conflicting value fails.
    # Completion is established below from this invocation's durable wire.
    if (not isinstance(state, dict) or state.get("version") != 2 or state.get("id") != native_id or state.get("cwd") != str(workspace.resolve())
            or state.get("archived") is not False
            or "lastTurnReason" in state and state["lastTurnReason"] != "completed"):
        raise ValueError("Kimi returned an incomplete or mismatched session state")
    wire = (directory / "agents/main/wire.jsonl").read_bytes()
    if (len(wire) > 32 << 20 or not wire.endswith(b"\n") or not wire.startswith(previous_wire)
            or len(wire) <= len(previous_wire) or previous_wire and not previous_wire.endswith(b"\n")):
        raise ValueError("Kimi did not append the current native turn to its original wire")
    records = kimi_records(wire)
    profiles = [record for record in records if record.get("type") == "profile.bind" and record.get("agentId") == "main"]
    if not profiles:
        raise ValueError("Kimi omitted its text-only native profile")
    profile = profiles[-1]
    if (profile.get("profileName") != "agentmoor-text" or profile.get("modelAlias") != "agentmoor"
            or profile.get("systemPrompt") != KIMI_TEXT_PROMPT or profile.get("activeToolNames") != []
            or profile.get("subagents") != [] or profile.get("disallowedTools") != ["select_tools"]):
        raise ValueError("Kimi changed its assigned text-only native profile")
    fresh = kimi_records(wire[len(previous_wire):])
    for record in fresh:
        if record.get("type") == "context.append_loop_event":
            event = record.get("event")
            if (record.get("agentId") != "main" or not isinstance(event, dict)
                    or event.get("type") not in ("step.begin", "content.part", "step.end")):
                raise ValueError("Kimi emitted a tool or unsupported non-text loop event")
    prompts = [(index, record) for index, record in enumerate(fresh)
               if record.get("type") == "turn.prompt" and record.get("agentId") == "main"]
    if len(prompts) != 1:
        raise ValueError("Kimi did not persist exactly one new main turn")
    begin, prompt = prompts[0]
    turn_id, prompt_id = prompt.get("turnId"), prompt.get("promptId")
    if type(turn_id) is not int or turn_id < 0 or not isinstance(prompt_id, str) or not prompt_id:
        raise ValueError("Kimi omitted the current turn identity")
    steps = [(index, record["event"]) for index, record in enumerate(fresh)
             if record.get("type") == "context.append_loop_event" and record.get("agentId") == "main"
             and isinstance(record.get("event"), dict) and record["event"].get("type") == "step.end"
             and record["event"].get("turnId") == str(turn_id)]
    ended = [(index, record) for index, record in enumerate(fresh)
             if record.get("type") == "turn.ended" and record.get("agentId") == "main"
             and record.get("turnId") == turn_id]
    completed = [(index, record) for index, record in enumerate(fresh)
                 if record.get("type") == "prompt.completed" and record.get("agentId") == "main"
                 and record.get("promptId") == prompt_id]
    if (not steps or len(ended) != 1 or len(completed) != 1
            or steps[-1][1].get("finishReason") != "end_turn"
            or steps[-1][1].get("providerFinishReason") != "completed"
            or steps[-1][1].get("rawFinishReason") != "stop"
            or ended[0][1].get("reason") != "completed" or ended[0][1].get("continuation") != "none"
            or completed[0][1].get("reason") != "completed"
            or not begin < steps[-1][0] < ended[0][0] < completed[0][0]):
        raise ValueError("Kimi did not complete the current native model turn successfully")
    # journal.ts persists complete content parts, not streaming deltas. Bind
    # stdout to this turn's sole completed step rather than trusting a hint or
    # an assistant line that could be stale or partial.
    starts = [(index, record["event"]) for index, record in enumerate(fresh)
              if record.get("type") == "context.append_loop_event" and record.get("agentId") == "main"
              and isinstance(record.get("event"), dict) and record["event"].get("type") == "step.begin"]
    if (len(steps) != 1 or len(starts) != 1 or type(steps[0][1].get("step")) is not int
            or steps[0][1]["step"] != 1 or type(starts[0][1].get("step")) is not int or starts[0][1]["step"] != 1
            or starts[0][1].get("turnId") != str(turn_id) or not isinstance(starts[0][1].get("uuid"), str) or not starts[0][1]["uuid"]
            or starts[0][1]["uuid"] != steps[0][1].get("uuid") or not begin < starts[0][0] < steps[0][0]):
        raise ValueError("Kimi did not bind one current text step to its terminal event")
    parts = [(index, record["event"]) for index, record in enumerate(fresh)
             if record.get("type") == "context.append_loop_event" and record.get("agentId") == "main"
             and isinstance(record.get("event"), dict) and record["event"].get("type") == "content.part"]
    text = []
    for block, (index, event) in enumerate(parts):
        part = event.get("part")
        if (not starts[0][0] < index < steps[0][0] or event.get("turnId") != str(turn_id)
                or event.get("stepUuid") != starts[0][1]["uuid"] or type(event.get("step")) is not int or event["step"] != 1
                or type(event.get("block")) is not int or event["block"] != block or not isinstance(part, dict)):
            raise ValueError("Kimi returned an unbound or out-of-order content part")
        if part.get("type") != "text" or not isinstance(part.get("text"), str):
            raise ValueError("Kimi returned an invalid non-text native part")
        text.append(part["text"])
    if not text or not "".join(text).strip() or "".join(replies) != "".join(text):
        raise ValueError("Kimi stdout differs from the current persisted native answer")
    return native_id


def turn(agent, exe, prompt, env, workspace, endpoint, session=None):
    if agent == "qwen-code":
        sys.path.insert(0, str(Path(__file__).resolve().parent / "kubernetes"))
        from qwen_journal import current_turn, check_stdout
        import io
        import tarfile
        control = Path(env["HOME"]).parent / "controller"
        control.mkdir(mode=0o700, exist_ok=True)
        projects = Path(env["QWEN_HOME"]) / "projects"
        previous = b""
        if session:
            files = list(projects.glob("*/chats/" + session + ".jsonl"))
            assert len(files) == 1
            previous = files[0].read_bytes()
        else:
            session = str(uuid.uuid4())
        args = ["--auth-type", "openai", "--bare", "--model", "agentmoor-qwen-test", "--advisor", "off", "--workflow-mode", "off",
                "--output-format", "stream-json", "--chat-recording", "true", "--max-tool-calls", "0", "--exclude-tools",
                "read_file", "run_shell_command", "get_goal", "update_goal", "notebook_edit", "edit"]
        args += ["--resume" if previous else "--session-id", session]
        output = call(exe, *args, cwd=control, env=env, input_text=prompt, raw_output=True)
        files = list(projects.glob("*/chats/" + session + ".jsonl"));assert len(files) == 1
        wire = files[0].read_bytes();assert wire.startswith(previous) and len(wire) > len(previous)
        stream = io.BytesIO()
        with tarfile.open(fileobj=stream, mode="w") as archive:
            entry = tarfile.TarInfo(str(files[0].relative_to(projects)));entry.size = len(wire);archive.addfile(entry, io.BytesIO(wire))
        proof = current_turn(stream.getvalue(), session)
        assert proof["turn"]["question"] == prompt + "\n\n" and proof["model"] == "agentmoor-qwen-test"
        check_stdout(output, proof, session)
        return output.decode()
    if agent == "copilot":
        sys.path.insert(0, str(Path(__file__).resolve().parent / "kubernetes"))
        from copilot_journal import current_turn, check_stdout
        import io
        import tarfile
        native = Path(env["COPILOT_HOME"])
        control = native.parents[1] / "controller"
        control.mkdir(mode=0o700, exist_ok=True)
        settings = {"autoUpdate": False, "remoteExport": False, "ide": {"autoConnect": False}, "toolSearch": False,
                    "contextManagementTools": False, "disableAllHooks": True, "imageGeneration": False, "askUser": False,
                    "sessionManagementTools": {"enabled": False}, "disabledSkills": ["customize-cloud-agent", "github-pr-media", "pr-stack"],
                    "ignoredSkillsLocations": [str(workspace), str(Path(env["HOME"]) / ".agents/skills")]}
        (native / "settings.json").write_text(json.dumps(settings))
        previous = b""
        args = ["--no-auto-update", "--disable-client-telemetry", "--disable-builtin-mcps", "--no-ask-user", "--no-bash-env",
                "--no-experimental", "--sync-session=off", "--log-level", "none", "--dynamic-retrieval", "skills=off",
                "--secret-env-vars", "COPILOT_PROVIDER_API_KEY", "--model", "gpt-4.1", "--output-format", "json",
                "--no-custom-instructions", "--available-tools", "agentmoor_no_builtin_tools"]
        if session:
            previous = (native / "session-state" / session / "events.jsonl").read_bytes()
            args += ["--resume", session]
        else:
            session = str(uuid.uuid4())
            args += ["--session-id", session]
        args += ["-p", prompt]
        output = call(exe, *args, cwd=control, env=env)
        directory = native / "session-state" / session
        wire = (directory / "events.jsonl").read_bytes()
        assert wire.startswith(previous) and len(wire) > len(previous)
        stream = io.BytesIO()
        with tarfile.open(fileobj=stream, mode="w") as archive:
            for path in sorted(directory.rglob("*")):
                if path.is_file():
                    assert not path.is_symlink()
                    raw = path.read_bytes()
                    entry = tarfile.TarInfo(session + "/" + str(path.relative_to(directory)))
                    entry.size = len(raw)
                    archive.addfile(entry, io.BytesIO(raw))
        proof = current_turn(stream.getvalue(), session)
        assert proof["turn"]["question"] == prompt
        check_stdout(output, proof, session)
        return output
    elif agent == "claude-code":
        args = ["--bare", "--setting-sources", "", "--tools", "", "--model", "claude-sonnet-4-6",
                "--output-format", "json", "-p", prompt]
        if session:
            args.extend(["--resume", session])
    elif agent == "codex":
        args = ["exec", "--skip-git-repo-check", "-m", "gpt-5", "-c", 'model_provider="operator"',
                "-c", 'model_providers.operator.name="Fixture"', "-c", f'model_providers.operator.base_url="{endpoint}/v1"',
                "-c", 'model_providers.operator.wire_api="responses"', "--json"]
        args += ["resume", session, prompt] if session else [prompt]
    elif agent == "gemini-cli":
        args = ["--skip-trust", "-m", "gemini-2.5-flash", "-p", prompt, "--output-format", "json"]
        if session:
            args.extend(["--resume", session])
    elif agent == "kimi":
        native = Path(env["KIMI_CODE_HOME"])
        native.mkdir(parents=True, exist_ok=True)
        skills = native / "skills"
        skills.mkdir(exist_ok=True)
        (native / "config.toml").write_text(f'''default_model = "agentmoor"
telemetry = false
auto_session_title = false
builtin_product_skills = false
hooks = []
[providers.agentmoor]
type = "openai"
base_url = {json.dumps(endpoint + "/v1")}
api_key_env = "OPENAI_API_KEY"
[models.agentmoor]
provider = "agentmoor"
model = "agentmoor-test"
max_context_size = 262144
[thinking]
enabled = false
[workspace]
require_trust = true
[tools]
disabled = ["select_tools"]
[loop_control]
max_steps_per_turn = 1
max_attempts_per_step = 1
''')
        args = ["--skills-dir", str(skills), "-m", "agentmoor", "-p", prompt, "--output-format", "stream-json"]
        previous_wire = b""
        if session:
            directory = kimi_session_directory(native, session)
            previous_wire = (directory / "agents/main/wire.jsonl").read_bytes()
            args += ["--session", session]
        else:
            profile = native / "text-agent.md"
            profile.write_text("---\nname: agentmoor-text\ndescription: AgentMoor text-only task\ntools: []\n"
                               "subagents: []\ndisallowedTools: [select_tools]\n---\n" + KIMI_TEXT_PROMPT + "\n")
            args += ["--agent-file", str(profile)]
        output = call(exe, *args, cwd=workspace, env=env)
        validate_kimi_turn(output, native, workspace, session, previous_wire)
        return output
    elif agent == "pi":
        agent_dir = Path(env["PI_CODING_AGENT_DIR"])
        history = agent_dir / "sessions"
        agent_dir.mkdir(parents=True, exist_ok=True)
        model = "agentmoor-test"
        (agent_dir / "models.json").write_text(json.dumps({"providers": {"agentmoor": {
            "baseUrl": endpoint + "/v1", "api": "openai-completions", "apiKey": "$OPENAI_API_KEY",
            "models": [{"id": model, "name": model, "reasoning": False, "input": ["text"],
                        "contextWindow": 128000, "maxTokens": 8192,
                        "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0}}],
        }}}))
        args = ["--mode", "json", "--provider", "agentmoor", "--model", model,
                "--agent-dir", str(agent_dir), "--session-dir", str(history),
                "--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates",
                "--no-themes", "--no-context-files", "--no-approve", "--offline"]
        if session:
            # Resume the actual restored JSONL, including its original native
            # ID and message tree; the test never resubmits the old prompt.
            matches = []
            for file in history.glob("*.jsonl"):
                with file.open() as transcript:
                    header = json.loads(transcript.readline())
                if header.get("type") == "session" and header.get("id") == session:
                    matches.append(file)
            if len(matches) != 1:
                raise ValueError("Pi restore needs exactly one original session file")
            args += ["--session", str(matches[0])]
        else:
            session = str(uuid.uuid4())
            args += ["--session-id", session]
        output = call(exe, *args, cwd=workspace, env=env, input_text=prompt)
        validate_pi_turn(output, session, workspace)
        return output
    elif agent == "opencode":
        env["OPENCODE_CONFIG_CONTENT"] = json.dumps({"permission": "deny",
            "provider": {"openai": {"options": {"baseURL": endpoint + "/v1", "apiKey": "fixture"}}}})
        args = ["run", "--pure", "--model", "openai/gpt-4.1", "--format", "json"]
        if session:
            args += ["--session", session]
        # OpenCode quotes positional multi-word prompts. Stdin preserves the user's text.
        return call(exe, *args, cwd=workspace, env=env, input_text=prompt)
    else:
        raise ValueError("unsupported native agent: " + agent)
    return call(exe, *args, cwd=workspace, env=env)


def session_root(agent, state, workspace, exe, env):
    if agent == "qwen-code":
        return Path(env["QWEN_HOME"]) / "projects"
    if agent == "copilot":
        return Path(env["COPILOT_HOME"]) / "session-state"
    if agent == "codex":
        return state / "codex/sessions"
    if agent == "gemini-cli":
        return next(p.parent for p in (state / "gemini").rglob("session-*.json*") if p.parent.name == "chats")
    if agent == "claude-code":
        return next(p.parent for p in (state / "claude/projects").glob("*/*.jsonl"))
    if agent == "pi":
        return Path(env["PI_CODING_AGENT_DIR"]) / "sessions"
    if agent == "kimi":
        return Path(env["KIMI_CODE_HOME"]) / "sessions"
    if agent == "opencode":
        return Path(env["XDG_DATA_HOME"])
    raise ValueError("unsupported native agent: " + agent)


def verify(agent, exe, root):
    provider = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    evidence = {"nonce": "first-" + uuid.uuid4().hex, "followup": "second-" + uuid.uuid4().hex,
                "first_seen": False, "restored_history_seen": False}
    provider.evidence = evidence
    threading.Thread(target=provider.serve_forever, daemon=True).start()
    endpoint = f"http://127.0.0.1:{provider.server_port}"
    try:
        state, ws = root / "runtime", root / "work"
        ws.mkdir()
        (ws / "example.txt").write_text("workspace content")
        env = runtime_env(state, endpoint, agent)
        version = call(exe, "--version", cwd=ws, env=env)
        if agent == "copilot" and version != "GitHub Copilot CLI 1.0.117.\nRun 'copilot update' to check for updates.":
            raise ValueError("unexpected fixed Copilot raw version output")
        first = turn(agent, exe, "Remember " + evidence["nonce"], env, ws, endpoint)
        if not evidence["first_seen"]:
            raise AssertionError("native CLI did not send the first turn to the fixture: " + first[-1200:])
        source = session_root(agent, state, ws, exe, env)
        relative_source = source.relative_to(state)
        with platform_service(root, env) as (data, url):
            scope = dict(tenant="fixture", project="project", runtime="agent", adapter=agent)
            flags = [part for key, value in scope.items() for part in ("--" + key, value)]
            token = call(MOOR, "issue", "--data", data, "--write", *flags, cwd=root, env=env)
            moor_env = dict(env, AGENTMOOR_TOKEN=token)
            cfg = root / "worker.json"
            config = dict(scope=scope, endpoint=url, workspace=str(ws), runtime_cli=exe,
                          state_dir=str(root / "journal"))
            if agent == "opencode":
                config["native_sessions"] = True
            else:
                config["sessions"] = str(source)
            cfg.write_text(json.dumps(config))

            def moor(command, *args):
                return call(MOOR, command, "--config", cfg, *args, cwd=root, env=moor_env)

            moor("sync")
            sessions = [row for row in json.loads(moor("assets")) if row["kind"] == "session"]
            session = sessions[0]["id"]
            shutil.rmtree(state)
            shutil.rmtree(ws)
            env = runtime_env(state, endpoint, agent)
            moor("restore", "--kind", "workspace", "--id", "root", "--to", ws)
            dest = state / relative_source
            dest.parent.mkdir(parents=True, exist_ok=True)
            if agent == "opencode":
                moor("restore-native", "--id", session, "--to", dest)
            else:
                moor("restore", "--kind", "session", "--id", session, "--to", dest)
            result = turn(agent, exe, "Please acknowledge " + evidence["followup"], env, ws, endpoint, session)
            if not evidence["restored_history_seen"]:
                raise AssertionError("follow-up lacked prior history: " + result[-1200:])
        print(f"PASS {agent} {version}: new runtime sent both turns from restored session", flush=True)
    finally:
        provider.shutdown()
        provider.server_close()


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("agent", choices=("claude-code", "codex", "gemini-cli", "opencode", "pi", "kimi", "copilot", "qwen-code"))
    p.add_argument("executable", type=Path)
    args = p.parse_args()
    with tempfile.TemporaryDirectory(prefix="agentmoor-native-") as tmp:
        verify(args.agent, str(args.executable.resolve()), Path(tmp).resolve())
