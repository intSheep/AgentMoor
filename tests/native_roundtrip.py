"""Run one installed CLI against a local fixture provider, capture, replace, resume.

Usage: python3 tests/native_roundtrip.py codex /absolute/path/to/codex
Requires make build. Each run uses new temporary state and synthetic credentials.
"""
import argparse
import json
import os
import shutil
import subprocess
import tempfile
import threading
import uuid
from contextlib import contextmanager
from http.server import ThreadingHTTPServer
from pathlib import Path

from fixture_provider import Handler

MOOR = str(Path(__file__).resolve().parents[1] / "bin/agentmoor")


def call(*args, cwd, env, timeout=60, input_text=None):
    command = list(map(str, args))
    proc = subprocess.run(command, cwd=cwd, env=env, text=True, capture_output=True,
                          stdin=subprocess.DEVNULL if input_text is None else None, input=input_text, timeout=timeout)
    if proc.returncode:
        raise RuntimeError(f"{Path(command[0]).name} exited {proc.returncode}: {(proc.stderr + proc.stdout)[-1800:]}")
    return proc.stdout.strip()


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


def runtime_env(state, endpoint):
    # Give the child process its own genuine user/config directories and no inherited credentials.
    state.mkdir(parents=True, exist_ok=True)
    env = {"PATH": os.environ["PATH"], "LANG": "en_US.UTF-8", "HOME": str(state),
           "TMPDIR": str(state / "tmp"), "CI": "true", "NO_COLOR": "1", "TERM": "dumb",
           "XDG_CONFIG_HOME": str(state / "config"), "XDG_STATE_HOME": str(state / "state"),
           "XDG_CACHE_HOME": str(state / "cache"), "XDG_DATA_HOME": str(state / "data"),
           "CLAUDE_CONFIG_DIR": str(state / "claude"), "CODEX_HOME": str(state / "codex"),
           "GEMINI_CLI_HOME": str(state / "gemini"), "GEMINI_API_KEY": "fixture",
           "PI_CODING_AGENT_DIR": str(state / ".pi/agent"), "PI_OFFLINE": "1",
           "ANTHROPIC_BASE_URL": endpoint, "ANTHROPIC_API_KEY": "fixture",
           "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "GOOGLE_GEMINI_BASE_URL": endpoint,
           "OPENAI_API_KEY": "fixture", "OPENCODE_DISABLE_AUTOUPDATE": "1",
           "OPENCODE_DISABLE_MODELS_FETCH": "1", "DISABLE_TELEMETRY": "1",
           "NO_PROXY": "127.0.0.1,localhost", "DO_NOT_TRACK": "1"}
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


def turn(agent, exe, prompt, env, workspace, endpoint, session=None):
    if agent == "claude-code":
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
    if agent == "codex":
        return state / "codex/sessions"
    if agent == "gemini-cli":
        return next(p.parent for p in (state / "gemini").rglob("session-*.json*") if p.parent.name == "chats")
    if agent == "claude-code":
        return next(p.parent for p in (state / "claude/projects").glob("*/*.jsonl"))
    if agent == "pi":
        return Path(env["PI_CODING_AGENT_DIR"]) / "sessions"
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
        env = runtime_env(state, endpoint)
        version = call(exe, "--version", cwd=ws, env=env)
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
            env = runtime_env(state, endpoint)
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
    p.add_argument("agent", choices=("claude-code", "codex", "gemini-cli", "opencode", "pi"))
    p.add_argument("executable", type=Path)
    args = p.parse_args()
    with tempfile.TemporaryDirectory(prefix="agentmoor-native-") as tmp:
        verify(args.agent, str(args.executable.resolve()), Path(tmp).resolve())
