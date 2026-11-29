"""Independent fixed Copilot1.0.117 raw Session oracle; no native execution."""
import hashlib
import copy
import io
import json
import math
from pathlib import PurePosixPath
import re
import tarfile
import uuid

FILES = {"events.jsonl", "workspace.yaml", ".workspace-fork.lock", "checkpoints/index.md", "rewind-file-snapshots/tracking.json"}
CHECKPOINTS = b"# Checkpoint History\n\nCheckpoints are listed in chronological order. Checkpoint 1 is the oldest, higher numbers are more recent.\n\n| # | Title | File |\n|---|-------|------|\n"
GUIDANCE = "<system_reminder>\n<environment_limitations>\nCurrent command-sandbox guidance, superseding earlier sandbox status:\nYou are *not* operating in a sandboxed environment dedicated to this task. You may be sharing the environment with other users.\n</environment_limitations>\n</system_reminder>"
KEYS = {
    "session.start": "sessionId version producer copilotVersion startTime selectedModel contextTier context remoteSteerable alreadyInUse managedModelControls",
    "session.resume": "resumeTime selectedModel contextTier sessionLimits context remoteSteerable eventsFileSizeBytes eventCount alreadyInUse sessionWasActive managedModelControls responsesReasoningKept",
    "session.context_changed": "cwd", "instruction.update": "content authority lifetime boundary fallback name",
    "user.message": "content hasSubmittedTask transformedContent messageId supportedNativeDocumentMimeTypes delivery interactionId turnId parentAgentTaskId",
    "system.message": "role content metadata interactionId", "assistant.turn_start": "turnId interactionId agentMode",
    "session.tool_baseline": "model surface tools", "session.usage_record": "apiCallIdFromUsageId usage",
    "assistant.message": "messageId originatingMessageId model content toolRequests interactionId turnId rte apiCallId",
    "tool.execution_start": "toolCallId toolName arguments turnId model toolTitle mcpServerName mcpConfigServerName mcpTransport mcpConfigSource mcpToolName",
    "tool.execution_complete": "toolCallId model interactionId turnId rte success result toolTelemetry error",
    "skill.invoked": "name path content allowedTools source pluginName pluginVersion description trigger model invokedAtTurn",
    "skill.context_delivered_ref": "interactionId source contentId prefix suffix", "assistant.turn_end": "turnId",
    "session.usage_checkpoint": "totalNanoAiu totalPremiumRequests modelCacheState promptCacheBreakState",
    "session.shutdown": "accountingSnapshot agentInvocationCounts providerModelMetrics usageAccountingWatermarks shutdownType totalPremiumRequests totalNanoAiu totalApiDurationMs sessionStartTime eventsFileSizeBytes codeChanges modelMetrics agentMetrics currentModel currentTokens systemTokens conversationTokens toolDefinitionsTokens",
}


def decode(raw):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            assert key not in result, "duplicate Copilot JSON field"
            assert not key.startswith("$"), "unknown journal control"
            result[key] = value
        return result
    def number(value):
        result = float(value)
        assert math.isfinite(result)
        return result
    def invalid(_):
        raise AssertionError("nonfinite JSON number")
    return json.loads(raw, object_pairs_hook=unique, parse_float=number, parse_constant=invalid)


def identity(value):
    assert isinstance(value, str) and str(uuid.UUID(value)) == value
    return value


def absolute(value):
    assert isinstance(value, str) and value.startswith("/") and not value.startswith("//") and not any(ord(char) < 32 or ord(char) == 127 for char in value)
    path = PurePosixPath(value)
    assert str(path) == value and ".." not in path.parts
    return value


def unpack(raw, session):
    identity(session)
    assert len(raw) <= 64 << 20
    files, names = {}, set()
    with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
        for entry in archive:
            name = entry.name.rstrip("/") if entry.isdir() else entry.name
            path = PurePosixPath(name)
            assert name not in names and not path.is_absolute() and ".." not in path.parts and str(path) == name
            assert path.parts and path.parts[0] == session and (entry.isfile() or entry.isdir())
            names.add(name)
            if entry.isfile():
                relative = "/".join(path.parts[1:])
                assert relative in FILES and entry.size <= 16 << 20
                files[relative] = archive.extractfile(entry).read()
    assert set(files) == FILES
    assert all(name in {session + "/research", session + "/files"} or any((session + "/" + item).startswith(name + "/") for item in FILES)
               for name in names if name not in {session + "/" + item for item in FILES})
    assert files[".workspace-fork.lock"] == b"" and files["checkpoints/index.md"] == CHECKPOINTS
    tracking = decode(files["rewind-file-snapshots/tracking.json"])
    assert set(tracking) == {"schema", "tracking"} and type(tracking["schema"]) is int and tracking["schema"] == 1 and tracking["tracking"] is True
    workspace = {}
    for line in files["workspace.yaml"].decode().splitlines():
        key, separator, value = line.partition(": ")
        assert separator and key not in workspace and key in {"id", "cwd", "client_name", "last_client_name", "name", "user_named", "summary_count", "fork_count", "created_at", "updated_at"}
        workspace[key] = value
    assert workspace["id"] == session and workspace["client_name"] == workspace["last_client_name"] == "github/cli"
    assert workspace["user_named"] == "false" and workspace["summary_count"] == workspace["fork_count"] == "0"
    absolute(workspace["cwd"])
    wire = files["events.jsonl"]
    assert wire and wire.endswith(b"\n") and len(wire) <= 16 << 20
    events = [decode(line) for line in wire.split(b"\n")[:-1]]
    assert 0 < len(events) <= 50000
    return events, workspace


def manifest_body(raw):
    assert isinstance(raw, bytes) and len(raw) <= 32 << 20
    match = re.fullmatch(rb"(?:\xef\xbb\xbf)?---[ \t]*\r?\n(.*?)\r?\n---[ \t]*\r?\n(.*)", raw, re.S)
    assert match, "original pinned manifest required"
    headers = {}
    for line in match[1].decode().splitlines():
        key, separator, value = line.partition(":")
        assert separator and key in {"name", "description"} and key not in headers
        headers[key] = value.strip().strip('"').strip("'")
    assert headers["name"] == "pinned-report"
    return match[2].decode(), headers["description"]


def journal(events, session, mode, expected_skill_manifest=None, expected_skill_members=None):
    assert mode in {"text", "file", "skill"}
    allowed = set() if mode == "text" else {"report-render", "skill"} if mode == "skill" else {"report-render"}
    expected_body, description = manifest_body(expected_skill_manifest) if expected_skill_manifest is not None else (None, None)
    head, current, step, last_skill, loaded = None, None, None, None, None
    ids, users, interactions, messages, calls = set(), set(), set(), set(), set()
    turns, usage_sequence, model, latest_cwd, ready = [], 0, None, None, False
    system_cwd, retained_checkpoint = None, None
    for index, row in enumerate(events):
        assert isinstance(row, dict) and set(row) == {"type", "data", "id", "timestamp", "parentId"}
        kind, data, event_id = row["type"], row["data"], identity(row["id"])
        assert event_id not in ids and kind in KEYS and isinstance(data, dict) and set(data) <= set(KEYS[kind].split())
        ids.add(event_id)
        assert isinstance(row["timestamp"], str) and row["timestamp"]
        auxiliary = kind in {"session.tool_baseline", "session.usage_record", "skill.context_delivered_ref"}
        parent = step["id"] if kind in {"session.tool_baseline", "session.usage_record"} and step else last_skill["id"] if kind == "skill.context_delivered_ref" and last_skill else head
        assert row["parentId"] == parent, "foreign, orphan or extra Copilot branch"
        if not auxiliary:
            head = event_id
        if kind in {"session.start", "session.resume"}:
            assert step is None and (index == 0 and kind == "session.start" or current and current["closed"] and kind == "session.resume")
            assert data["selectedModel"] and data.get("remoteSteerable") is False and data.get("contextTier") is None
            assert data.get("alreadyInUse") is False
            if model is None:
                model = data["selectedModel"]
                assert data["sessionId"] == session and type(data["version"]) is int and data["version"] == 1 and data["producer"] == "copilot-agent" and data["copilotVersion"] == "1.0.117"
            assert data["selectedModel"] == model
            assert data["managedModelControls"] == {"model": "none", "modelMatchesSelection": False, "autoTier": "none", "autoTierMatchesSelection": False, "effort": "none", "contextTier": "none", "fusionSelected": False}
            assert set(data["context"]) == {"cwd"}
            cwd = absolute(data["context"]["cwd"])
            if cwd != latest_cwd:
                system_cwd, retained_checkpoint = None, None
            latest_cwd = cwd
            ready = True
            if kind == "session.resume":
                assert data["eventCount"] == index and data.get("sessionLimits") is None and data.get("sessionWasActive") is False and data.get("responsesReasoningKept") is False
        elif kind == "session.context_changed":
            assert step is None
            latest_cwd = absolute(data["cwd"])
            system_cwd, retained_checkpoint = None, None
            if current and not current["closed"]:
                current["system"] = current["inherited_context"] = False
        elif kind == "instruction.update":
            assert step is None and data == {"content": GUIDANCE, "authority": "runtime", "lifetime": "persistent", "boundary": "nextModelRequest", "fallback": "rebuildSystemPrompt", "name": "sandbox-guidance"}
            system_cwd, retained_checkpoint = None, None
            if current and not current["closed"]:
                current["system"] = current["inherited_context"] = False
        elif kind == "user.message":
            assert ready and step is None and (current is None or current["closed"])
            ready = False
            message_id, interaction = identity(data["messageId"]), identity(data["interactionId"])
            assert message_id not in users and interaction not in interactions and data["turnId"] == "0"
            users.add(message_id); interactions.add(interaction)
            assert isinstance(data["content"], str) and data["content"].strip() and data["hasSubmittedTask"] is True and data["supportedNativeDocumentMimeTypes"] == [] and data["delivery"] == "idle"
            assert data["transformedContent"].endswith("\n\n" + data["content"])
            inherited = system_cwd == latest_cwd and bool(turns)
            current = {"id": message_id, "interaction": interaction, "question": data["content"], "steps": 0, "closed": False, "system": inherited, "system_seen": False, "inherited_context": inherited, "final": None, "calls": [], "rows": [], "checkpoint": False}
            turns.append(current)
        elif kind == "system.message":
            assert current and not current["system_seen"] and current["steps"] == 0 and data["role"] == "system" and data["interactionId"] == current["interaction"] and isinstance(data["content"], str) and data["content"].strip()
            current["system"] = current["system_seen"] = True
            current["inherited_context"] = False
            system_cwd = latest_cwd
        elif kind == "assistant.turn_start":
            assert current and current["system"] and not current["closed"] and current["final"] is None and step is None
            assert data == {"turnId": str(current["steps"]), "interactionId": current["interaction"], "agentMode": "interactive"}
            assert current["steps"] < 8
            step = {"id": event_id, "turn": data["turnId"], "assistant": None, "call": None, "start": None, "complete": None, "usage": None, "skill": None, "context": False, "baseline": False}
            current["steps"] += 1
        elif kind == "session.tool_baseline":
            assert step and not step["baseline"] and step["assistant"] is None and data["model"] == model and data["surface"] == "chat:byok:none:agent="
            step["baseline"] = True
            assert isinstance(data["tools"], list) and len(data["tools"]) == len(allowed)
            assert {x["name"] for x in data["tools"]} == allowed and all(set(x) == {"name", "deferred"} and x["deferred"] is False for x in data["tools"])
        elif kind == "session.usage_record":
            assert step and step["usage"] is None and data["apiCallIdFromUsageId"] is True
            usage = data["usage"]; usage_sequence += 1
            assert usage["model"] == model and usage["accounting"]["sourceSessionId"] == session and usage["accounting"]["sequence"] == usage_sequence
            assert type(usage["accounting"]["sequence"]) is int and type(usage["availableToolCount"]) is int
            assert usage["aiCreditsStatus"] == "unavailable" and usage["availableToolCount"] == len(allowed) and usage["contentFilterTriggered"] is False
            step["usage"] = usage
        elif kind == "assistant.message":
            assert step and step["assistant"] is None and step["usage"]
            identity(data["messageId"])
            assert data["messageId"] not in messages and data["originatingMessageId"] == current["id"] and data["interactionId"] == current["interaction"] and data["model"] == model and data["turnId"] == step["turn"] and data["rte"] is False
            messages.add(data["messageId"])
            assert isinstance(data["content"], str) and data["apiCallId"] == step["usage"]["accounting"]["usageId"] and isinstance(data["toolRequests"], list) and len(data["toolRequests"]) <= 1
            step["assistant"] = data
            if data["toolRequests"]:
                call, = data["toolRequests"]
                assert call["type"] == "function" and call["name"] in allowed and isinstance(call["toolCallId"], str) and call["toolCallId"] and call["toolCallId"] not in calls and isinstance(call["arguments"], dict)
                calls.add(call["toolCallId"]); step["call"] = call
                if call["name"] == "skill":
                    assert call["arguments"] == {"skill": "pinned-report"}
                else:
                    assert call.get("mcpServerName") == "report" and call.get("mcpToolName") == "render"
            else:
                assert data["content"].strip()
        elif kind == "tool.execution_start":
            call = step["call"] if step else None
            assert call and step["start"] is None and data["toolCallId"] == call["toolCallId"] and data["toolName"] == call["name"] and data["arguments"] == call["arguments"] and data["turnId"] == step["turn"] and data["model"] == model
            if call["name"] == "report-render":
                assert data["mcpServerName"] == data["mcpConfigServerName"] == "report" and data["mcpToolName"] == "render" and data["mcpTransport"] == "stdio" and data["mcpConfigSource"] == "user"
            step["start"] = event_id
        elif kind == "tool.execution_complete":
            assert step and step["start"] and step["complete"] is None
            assert data["toolCallId"] == step["call"]["toolCallId"] and data["model"] == model and data["interactionId"] == current["interaction"] and data["turnId"] == step["turn"] and data["rte"] is False
            assert data["success"] is True and data.get("error") is None, "Copilot native tool failure cannot be erased by final success"
            assert isinstance(data["result"], dict) and isinstance(data["result"].get("content"), str) and data["result"]["content"].strip() and not data["result"].get("error") and not data["result"].get("isError")
            if step["call"]["name"] == "skill":
                assert data["result"]["content"] == 'Skill "pinned-report" loaded successfully. Follow the instructions in the skill context.'
            step["complete"] = data
            current["calls"].append({"id": data["toolCallId"], "name": step["call"]["name"], "args": step["call"]["arguments"], "result": data["result"]["content"]})
        elif kind == "skill.invoked":
            assert mode == "skill" and step and step["call"]["name"] == "skill" and step["complete"] and step["skill"] is None
            assert data["name"] == "pinned-report" and data["source"] == "plugin" and data["pluginName"] == "agentmoor-pins" and data["pluginVersion"] == "1.0.0" and data["allowedTools"] == [] and data["trigger"] == "agent-invoked" and data["model"] == model
            path = absolute(data["path"])
            assert path.endswith("/pinned-plugin/skills/pinned-report/SKILL.md")
            if expected_body is not None:
                assert data["content"] == expected_body and data["description"] == description, "native Skill differs from original frozen pin"
            if loaded:
                assert loaded["content"] == data["content"]
            step["skill"] = data; last_skill = {"id": event_id, **data}
        elif kind == "skill.context_delivered_ref":
            assert step and step["skill"] and not step["context"] and data["interactionId"] == current["interaction"] and data["source"] == "skill-pinned-report"
            pin = step["skill"]; directory = str(PurePosixPath(pin["path"]).parent)
            assert data["contentId"] == "sha256:" + hashlib.sha256(pin["content"].encode()).hexdigest()
            prefix = '<skill-context name="pinned-report">\nBase directory for this skill: ' + directory + '\n\n'
            assert data["prefix"].startswith(prefix) and data["suffix"] == "\n</skill-context>"
            resources = data["prefix"][len(prefix):]
            if resources:
                header = "Additional skill files available if needed (use as directed by SKILL.md):\n"
                assert resources.startswith(header) and resources.endswith("\n\n")
                listed = resources[len(header):-1].splitlines()
                paths = [line.removeprefix("  - ") for line in listed]
                assert all(line.startswith("  - ") for line in listed) and len(paths) == len(set(paths))
                for path in paths:
                    absolute(path); assert path.startswith(directory + "/") and "/../" not in path
                if expected_skill_members is not None:
                    assert set(paths) == {directory + "/" + name for name in expected_skill_members if name != "SKILL.md"}
            elif expected_skill_members is not None:
                assert set(expected_skill_members) == {"SKILL.md"}
            step["context"] = True; loaded = pin
        elif kind == "assistant.turn_end":
            assert step and step["assistant"] and data == {"turnId": step["turn"]}
            if step["call"]:
                assert step["start"] and step["complete"] and step["usage"]["finishReason"] == "tool_calls"
                if step["call"]["name"] == "skill":
                    assert step["skill"] and step["context"]
            else:
                assert step["usage"]["finishReason"] == "stop"
                current["final"] = step["assistant"]["content"]
            step = None
        elif kind == "session.usage_checkpoint":
            assert current and current["final"] and step is None and not current["closed"] and not current["checkpoint"] and data["totalPremiumRequests"] == data["totalNanoAiu"] == 0 and data["modelCacheState"] == []
            current["checkpoint"] = True
            retained_checkpoint = data
        elif kind == "session.shutdown":
            assert current and current["final"] and (current["checkpoint"] or current["inherited_context"] and retained_checkpoint is not None) and step is None and not current["closed"] and data["shutdownType"] == "routine" and data["currentModel"] == model and data["agentInvocationCounts"] == {}
            assert data["usageAccountingWatermarks"] == {session: usage_sequence}
            assert data["codeChanges"] == {"linesAdded": 0, "linesRemoved": 0, "filesModified": []}
            renders = [call for call in current["calls"] if call["name"] == "report-render"]
            assert len(renders) == (0 if mode == "text" else 1)
            if mode == "skill":
                assert loaded, "report did not follow the original native Skill activation"
            current["closed"] = True
        else:
            raise AssertionError("unknown Copilot event")
        if current:
            current["rows"].append(row)
    assert turns and turns[-1]["closed"] and step is None and events[-1]["type"] == "session.shutdown"
    return {"turn": turns[-1], "turns": turns, "model": model, "cwd": latest_cwd, "skill": loaded}


def check_stdout(output, proof, session):
    rows = [decode(line) for line in output.splitlines() if line]
    terminal = [row for row in rows if row.get("type") == "result"]
    assert len(terminal) == 1 and rows[-1] is terminal[0] and terminal[0]["sessionId"] == session and type(terminal[0]["exitCode"]) is int and terminal[0]["exitCode"] == 0
    persisted = {row["id"]: row for row in proof["turn"]["rows"]}
    first_start = next(row for row in proof["turn"]["rows"] if row["type"] == "assistant.turn_start")
    current_user = next(row for row in proof["turn"]["rows"] if row["type"] == "user.message")
    critical = {"user.message", "assistant.message", "assistant.turn_start", "assistant.turn_end", "tool.execution_start", "tool.execution_complete"}
    allowed = set(KEYS) | {"result", "session.skills_loaded", "session.info", "session.tools_updated", "session.mcp_servers_loaded", "session.mcp_server_status_changed", "session.mcp_server_tools_loaded", "session.custom_agents_updated", "prompt_cache_prefix_change", "model.call_start", "model.call_finished", "model.call_final_result", "assistant.message_start", "assistant.message_delta", "assistant.tool_call_delta", "assistant.idle"}
    observed = set()
    for row in rows:
        assert row.get("type") in allowed and not row.get("data", {}).get("error")
        if row.get("type") == "model.call_final_result":
            assert row["data"]["result"] == "success"
        if row.get("type") == "session.custom_agents_updated":
            assert row["data"] == {"agents": [], "warnings": [], "errors": []}
        if row.get("type") in critical | {"skill.invoked", "skill.context_delivered_ref"}:
            assert row["id"] in persisted and row["id"] not in observed
            observed.add(row["id"])
            view = copy.deepcopy(row)
            if row["type"] == "tool.execution_complete":
                result = view["data"]["result"]
                assert result.pop("detailedContent", result["content"]) == result["content"]
                contents = result.pop("contents", None)
                if contents is not None:
                    part, = contents
                    assert set(part) == {"type", "text"} and part["type"] == "text"
                    if part["text"] != result["content"]:
                        assert decode(part["text"]) == decode(result["content"])
            durable = persisted[row["id"]]
            if proof["turn"]["inherited_context"] and row["type"] == "assistant.turn_start" and row["id"] == first_start["id"]:
                # Fixed1.0.117 same-context resume prints an orphan parent for
                # this first start. The durable graph remains authoritative.
                identity(view["parentId"])
                assert durable["parentId"] == current_user["id"]
                assert {key: value for key, value in view.items() if key != "parentId"} == {key: value for key, value in durable.items() if key != "parentId"}
            else:
                assert view == durable
    assert {row["id"] for row in proof["turn"]["rows"] if row["type"] in critical} <= observed
    assistant = [row for row in rows if row.get("type") == "assistant.message"]
    assert assistant and assistant[-1]["data"]["content"] == proof["turn"]["final"]


def current_turn(raw, session):
    events, workspace = unpack(raw, session)
    proof = journal(events, session, "text")
    assert workspace["cwd"] == proof["cwd"]
    return proof


def file_turn(raw, session, expected_arguments, expected_skill_manifest=None, expected_skill_members=None):
    events, workspace = unpack(raw, session)
    skill = "policy" in expected_arguments
    assert not skill or expected_skill_manifest is not None, "original Skill manifest must be supplied by trusted test catalog"
    proof = journal(events, session, "skill" if skill else "file", expected_skill_manifest, expected_skill_members)
    assert workspace["cwd"] == proof["cwd"] and proof["turn"]["final"] == "done"
    render, = [call for call in proof["turn"]["calls"] if call["name"] == "report-render"]
    assert render["args"] == expected_arguments and render["result"] == "written"
    with tarfile.open(fileobj=io.BytesIO(raw)) as archive:
        proof["raw_events_bytes"] = archive.extractfile(session + "/events.jsonl").read()
    return proof
