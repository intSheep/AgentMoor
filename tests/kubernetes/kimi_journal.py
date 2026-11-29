"""Independent bounded oracle for actual Kimi Code 2.8.1 Session trees.

The durable tool.result is authoritative: stdout and completed/done alone can
both report success after an MCP error. Source Session bytes are never changed.
"""
import io
import html
import json
import posixpath
import re
import tarfile

RENDER = "mcp__report__render"
SKILL = "Skill"
TYPES = {"metadata", "environment.set_binding", "changeNotifier.snapshot", "profile.bind", "mcp.tools_discovered",
         "permission.set_mode", "turn.prompt", "context.append_message", "plugin.session_start", "context.append_loop_event",
         "tool_select.initialized", "tool_select.tools_changed", "llm.tools_snapshot", "usage.record", "turn.ended",
         "token_counting.turn_recorded", "prompt.completed"}


def unique_object(pairs):
    value = {}
    for key, item in pairs:
        assert key not in value, "duplicate native JSON field"
        value[key] = item
    return value


def decode(raw):
    def invalid_constant(_):
        raise AssertionError("non-finite native JSON")
    return json.loads(raw, object_pairs_hook=unique_object, parse_constant=invalid_constant)


def identity(value):
    return isinstance(value, str) and bool(value.strip()) and len(value) <= 512


def absolute(value):
    return isinstance(value, str) and value.startswith("/") and posixpath.normpath(value) == value


def text(parts):
    assert isinstance(parts, list) and parts and all(isinstance(p, dict) and set(p) == {"type", "text"}
                                                    and p["type"] == "text" and isinstance(p["text"], str) for p in parts)
    return "".join(p["text"] for p in parts)


def session(raw, native_id):
    """Read the actual bucket/session_UUID archive, never a bare probe tree."""
    assert isinstance(raw, bytes) and len(raw) <= 64 << 20
    assert isinstance(native_id, str) and re.fullmatch(r"session_[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}", native_id)
    values, directories = {}, []
    with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
        for member in archive:
            name = member.name.rstrip("/")
            assert name and not name.startswith("/") and posixpath.normpath(name) == name and ".." not in name.split("/")
            assert member.name in (name, name + "/") and (member.isdir() or member.name == name)
            assert member.isfile() or member.isdir(), "native archive links are not Session files"
            assert name not in values and name not in directories, "duplicate native archive path"
            if member.isdir():
                directories.append(name)
                continue
            assert 0 <= member.size <= 32 << 20
            values[name] = archive.extractfile(member).read()
    states = [name for name in values if len(name.split("/")) == 3 and name.endswith("/state.json")]
    assert len(states) == 1, "exactly one assigned bucket/session tree is required"
    bucket, found, _ = states[0].split("/")
    assert re.fullmatch(r"wd_[A-Za-z0-9_-]+", bucket) and found == native_id
    prefix = bucket + "/" + native_id + "/"
    allowed = {"state.json", "agents/main/wire.jsonl", "notify/state.json", "logs/kimi-code.log"}
    assert all(name.startswith(prefix) and name[len(prefix):] in allowed for name in values), "extra root/index/session cannot hide in native assets"
    assert all(any(name.startswith(directory + "/") for name in values) for directory in directories)
    assert prefix + "agents/main/wire.jsonl" in values
    state = decode(values[states[0]])
    assert isinstance(state, dict) and set(state) <= {"id", "version", "cwd", "archived", "agents", "custom", "createdAt", "updatedAt", "lastTurnReason", "isCustomTitle", "title"}
    assert state["version"] == 2 and state["id"] == native_id and absolute(state["cwd"])
    assert state["archived"] is False and state["lastTurnReason"] == "completed" and state["custom"] == {}
    assert set(state["agents"]) == {"main"} and state["agents"]["main"]["type"] == "main"
    assert set(state["agents"]["main"]) == {"type", "homedir"}
    home = state["agents"]["main"]["homedir"]
    suffix = "/.kimi-code/sessions/" + bucket + "/" + native_id + "/agents/main"
    assert absolute(home) and home.endswith(suffix), "native history home must name its assigned tree"
    state = {**state, "_home": home[:-len(suffix)], "_bucket": bucket}
    if prefix + "notify/state.json" in values:
        assert decode(values[prefix + "notify/state.json"]) == {"enabled": False}
    wire = values[prefix + "agents/main/wire.jsonl"]
    assert wire and wire.endswith(b"\n") and len(wire.splitlines()) <= 50000
    rows = [decode(line) for line in wire.splitlines()]
    return state, rows


def view(state, rows, mode):
    """Derive all real turns, retaining causal order and global native IDs."""
    assert mode in ("text", "file", "skill") and rows
    assert isinstance(rows[0], dict) and rows[0].get("type") == "metadata" and rows[0].get("protocol_version") == "1.5" and rows[0].get("min_protocol_version") == "1.5"
    assert set(rows[0]) <= {"type", "protocol_version", "created_at", "min_protocol_version"}
    allowed = set() if mode == "text" else {RENDER} | ({SKILL} if mode == "skill" else set())
    profile_name = "agentmoor-text" if mode == "text" else "agentmoor-file"
    turns, calls, uuids, prompts, activations = [], set(), set(), set(), set()
    current = step = None
    profile_seen = False
    for position, row in enumerate(rows[1:], 1):
        assert isinstance(row, dict) and row.get("type") in TYPES - {"metadata"}, "unknown native control record"
        assert not any(key.startswith("$") for key in row), "unknown native control field"
        assert row.get("agentId") == "main", "foreign or missing native agent identity"
        kind = row["type"]
        if kind == "environment.set_binding":
            assert row["environmentId"] == "local"
        elif kind == "profile.bind":
            assert set(row) <= {"type", "agentId", "modelAlias", "profileName", "thinkingEffort", "systemPrompt", "environmentDisclosure", "agentsMdPaths", "activeToolNames", "disallowedTools", "subagents", "time"}
            assert row["profileName"] == profile_name and row["modelAlias"] == "agentmoor" and row["thinkingEffort"] == "off"
            assert row["agentsMdPaths"] == [] and row["subagents"] == [] and row["disallowedTools"] == ["select_tools"]
            assert len(row["activeToolNames"]) == len(allowed) and set(row["activeToolNames"]) == allowed
            assert row["environmentDisclosure"] == {"cwd": state["cwd"]} and isinstance(row["systemPrompt"], str)
            assert current is None or current["complete"], "profile changed during a native turn"
            profile_seen = True
        elif kind == "changeNotifier.snapshot":
            assert row["agentsMdFiles"] == {} and row["agentsMdHash"] is None and row["workspaceAdditionalDirs"] == []
            assert row["workspacePrimaryByWorkspace"] == {state["_bucket"]: state["cwd"]}
        elif kind == "mcp.tools_discovered":
            assert mode != "text" and row["serverName"] == "report" and row["enabledNames"] == ["render"]
            assert len(row["tools"]) == 1 and row["tools"][0]["name"] == "render"
        elif kind == "llm.tools_snapshot":
            names = [tool["name"] for tool in row["tools"]]
            assert len(names) == len(set(names)) == len(allowed) and set(names) == allowed, "native model tools exceeded assigned profile"
        elif kind == "permission.set_mode":
            assert row["mode"] == "auto"
        elif kind == "plugin.session_start":
            assert row["content"] is None, "project hook/plugin content reached native session"
        elif kind == "tool_select.tools_changed":
            assert row["added"] == [], "native tool pool grew during restore"
        elif kind == "usage.record":
            assert row["model"] == "agentmoor"
        elif kind == "turn.prompt":
            assert profile_seen and (current is None or current["complete"]) and step is None
            assert type(row["turnId"]) is int and row["turnId"] == len(turns)
            assert row["origin"] == {"kind": "user"} and row["trigger"] == "normal" and identity(row["promptId"]) and row["promptId"] not in prompts
            prompts.add(row["promptId"])
            current = {"id": row["turnId"], "prompt_id": row["promptId"], "input": row["input"], "question": text(row["input"]),
                       "business": False, "calls": [], "activation": None, "text": "", "steps": 0, "ended": False, "complete": False}
            turns.append(current)
        elif kind == "context.append_message":
            assert current and not current["ended"]
            message = row["message"]
            assert message["role"] == "user" and message.get("toolCalls") == []
            origin = message["origin"]
            if origin == {"kind": "user"}:
                assert not current["business"] and current["steps"] == 0 and message["id"] == current["prompt_id"] and message["content"] == current["input"]
                current["business"] = True
            elif origin.get("kind") == "injection":
                assert current["business"] and current["steps"] == 0 and origin["variant"] in ("date_change", "permission_mode", "loadable-tools")
                if origin["variant"] == "loadable-tools":
                    assert origin["disclosure"]["kind"] == "delta" and origin["disclosure"]["added"] == []
                    part, = message["content"]
                    assert set(part) == {"type", "text", "meta"} and part["type"] == "text" and isinstance(part["text"], str)
                    assert part["meta"] == {"kind": "tool_lifecycle", "added": [],
                                            "removed": [tool["name"] for tool in origin["disclosure"]["removed"]]}
                    assert part["text"].startswith("<system-reminder>")
                else:
                    assert text(message["content"]).startswith("<system-reminder>")
            else:
                assert mode == "skill" and origin.get("kind") == "skill_activation" and current["activation"] is None
                assert current["calls"] and current["calls"][-1]["name"] == SKILL and current["calls"][-1].get("result")
                assert step is None and origin["trigger"] == "model-tool" and origin["skillName"] == "pinned-report" and origin["skillSource"] == "user"
                assert identity(origin["activationId"]) and origin["activationId"] not in activations
                activations.add(origin["activationId"])
                assert origin["skillArgs"] == current["question"] and absolute(origin["skillPath"]) and origin["skillPath"].endswith("/.kimi-code/skills/pinned-report/SKILL.md")
                loaded = text(message["content"])
                assert loaded.startswith("Skill tool loaded instructions for this request. Follow them.\n\n<skill-loaded ")
                attributes = {key: html.unescape(value) for key, value in re.findall(r'([A-Za-z]+)="([^"]*)"', loaded.split(">", 1)[0])}
                assert attributes == {"name": "pinned-report", "trigger": "model-tool", "source": "user",
                                      "dir": posixpath.dirname(origin["skillPath"]), "args": current["question"]}
                # Fixed native body appends arguments with only angle brackets
                # escaped; its attribute escape additionally handles & and ".
                body_arguments = current["question"].replace("<", "&lt;").replace(">", "&gt;")
                ending = "\nARGUMENTS: " + body_arguments + "\n</skill-loaded>"
                assert loaded.endswith(ending) or loaded.endswith(ending + "\n")
                policies = re.findall(r"SKILL_POLICY=([a-z0-9-]+)", loaded)
                assert len(policies) == 1, "current Skill activation must carry one native policy"
                current["activation"] = {"origin": origin, "policy": policies[0], "position": position}
        elif kind == "context.append_loop_event":
            assert current and current["business"] and not current["ended"]
            event = row["event"]
            event_type = event["type"]
            if event_type == "step.begin":
                assert step is None and current["text"] == "" and event["turnId"] == str(current["id"])
                assert type(event["step"]) is int and event["step"] == current["steps"] + 1 and event["step"] <= 8
                assert identity(event["uuid"]) and event["uuid"] not in uuids
                uuids.add(event["uuid"])
                step = {"id": event["uuid"], "number": event["step"], "call": None, "text": ""}
                current["steps"] += 1
            elif event_type == "tool.result":
                assert set(event) == {"type", "parentUuid", "toolCallId", "result"}
                assert step and step["call"] and "result" not in step["call"]
                call = step["call"]
                assert event["parentUuid"] == call["uuid"] and event["toolCallId"] == call["id"], "foreign/unmatched native tool result"
                result = event["result"]
                assert isinstance(result, dict) and set(result) <= {"output", "isError", "durationMs"}
                assert result.get("isError", False) is False, "durable tool error cannot hide behind done/completed"
                assert type(result["durationMs"]) is int and result["durationMs"] >= 0
                assert result["output"] == ("written" if call["name"] == RENDER else 'Skill "pinned-report" loaded inline. Follow its instructions.')
                call["result"] = result
            else:
                assert step and event["turnId"] == str(current["id"]) and event["step"] == step["number"]
                if event_type == "step.end":
                    assert event["uuid"] == step["id"]
                    assert event["finishReason"] == ("tool_use" if step["call"] else "end_turn")
                    if step["call"]:
                        assert "result" in step["call"]
                    else:
                        assert step["text"].strip()
                        current["text"] = step["text"]
                    step = None
                else:
                    assert event_type in ("tool.call", "content.part") and event["stepUuid"] == step["id"]
                    assert identity(event["uuid"]) and event["uuid"] not in uuids
                    uuids.add(event["uuid"])
                    if event_type == "content.part":
                        assert set(event["part"]) == {"type", "text"} and event["part"]["type"] == "text" and isinstance(event["part"]["text"], str)
                        step["text"] += event["part"]["text"]
                    else:
                        assert set(event) <= {"type", "uuid", "turnId", "step", "stepUuid", "toolCallId", "name", "args", "argsRaw", "display"}
                        assert step["call"] is None and event["name"] in allowed and identity(event["toolCallId"]) and event["toolCallId"] not in calls
                        assert isinstance(event["args"], dict) and decode(event["argsRaw"]) == event["args"]
                        calls.add(event["toolCallId"])
                        if event["name"] == SKILL:
                            assert current["calls"] == [] and event["args"] == {"skill": "pinned-report", "args": current["question"]}
                        elif mode == "skill":
                            assert current["activation"] and len(current["calls"]) == 1
                            assert event["args"].get("policy") == current["activation"]["policy"]
                        else:
                            assert current["calls"] == []
                        step["call"] = {"uuid": event["uuid"], "id": event["toolCallId"], "name": event["name"], "args": event["args"], "position": position}
                        current["calls"].append(step["call"])
        elif kind == "turn.ended":
            assert current and not current["ended"] and step is None and current["text"].strip() and row["turnId"] == current["id"] and row["reason"] == "completed"
            assert row["replyModel"] == {"provider": "openai", "model": "gpt-4.1"}
            assert row["modelSteps"] == [{"provider": "openai", "model": "gpt-4.1", "isKfc": False, "step": index, "role": "step"}
                                         for index in range(1, current["steps"] + 1)], "native model-step ledger must cover every completed step"
            assert [call["name"] for call in current["calls"]] == ([] if mode == "text" else [SKILL, RENDER] if mode == "skill" else [RENDER])
            current["ended"] = True
        elif kind == "prompt.completed":
            assert current and current["ended"] and not current["complete"] and row["promptId"] == current["prompt_id"] and row["reason"] == "completed"
            current["complete"] = True
        # Remaining known records are token counts and tool catalogs, not new
        # execution authority. Unknown record/event kinds were rejected above.
    assert turns and current["complete"] and step is None, "historical completion cannot satisfy the current turn"
    if mode == "skill":
        assert current["activation"]["origin"]["skillPath"] == state["_home"] + "/.kimi-code/skills/pinned-report/SKILL.md"
    return turns


def current_turn(raw, native_id):
    state, rows = session(raw, native_id)
    return view(state, rows, "text")[-1]


def file_turn(raw, native_id, expected):
    state, rows = session(raw, native_id)
    skill = "policy" in expected
    turns = view(state, rows, "skill" if skill else "file")
    assert turns[-1]["calls"][-1]["args"] == expected and turns[-1]["text"] == "done"
    if skill:
        assert all(turn["activation"]["policy"] == expected["policy"] for turn in turns), "historical/current Skill pin policy changed"
