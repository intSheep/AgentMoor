import copy
import io
import json
from pathlib import Path
import tarfile
import unittest
import uuid

from runtimes import native_text_check, native_file_check, is_native_task, ISOLATED
from copilot_journal import GUIDANCE


def archive(*rows):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w") as tar:
        for index, row in enumerate(rows):
            raw = (json.dumps(row) + "\n").encode()
            entry = tarfile.TarInfo(str(index) + ".jsonl")
            entry.size = len(raw)
            tar.addfile(entry, io.BytesIO(raw))
    return output.getvalue()


def transcript(rows):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w") as tar:
        raw = b"".join((json.dumps(row) + "\n").encode() for row in rows)
        entry = tarfile.TarInfo("session.jsonl")
        entry.size = len(raw)
        tar.addfile(entry, io.BytesIO(raw))
    return output.getvalue()


def copilot_fixture(skill=False, text_only=False, rounds=1):
    """Small synthetic event graph; real native replay is recorded separately."""
    session, model = str(uuid.UUID(int=1)), "gpt-4.1"
    rows, head, serial, sequence = [], None, 10, 0
    manifest = b"---\nname: pinned-report\ndescription: Synthetic original pin.\n---\nSKILL_POLICY=policy-unit\nOriginal immutable instructions.\n"
    body = manifest.split(b"---\n", 2)[2].decode()
    members = ("SKILL.md", "scripts/check.py", "references/rule.json")
    directory = "/synthetic/home-0/.copilot/pinned-plugin/skills/pinned-report"

    def uid():
        nonlocal serial
        serial += 1
        return str(uuid.UUID(int=serial))

    def emit(kind, data, auxiliary=None):
        nonlocal head
        row = {"type": kind, "data": data, "id": uid(), "timestamp": "2026-11-29T00:00:00.000Z", "parentId": head if auxiliary is None else auxiliary}
        rows.append(row)
        if auxiliary is None:
            head = row["id"]
        return row["id"]

    managed = {"model": "none", "modelMatchesSelection": False, "autoTier": "none", "autoTierMatchesSelection": False, "effort": "none", "contextTier": "none", "fusionSelected": False}
    emit("session.start", {"sessionId": session, "version": 1, "producer": "copilot-agent", "copilotVersion": "1.0.117", "startTime": "synthetic", "selectedModel": model, "contextTier": None, "context": {"cwd": "/synthetic/controller-0"}, "remoteSteerable": False, "alreadyInUse": False, "managedModelControls": managed})
    emit("session.context_changed", {"cwd": "/synthetic/controller-0"})
    emit("instruction.update", {"content": GUIDANCE, "authority": "runtime", "lifetime": "persistent", "boundary": "nextModelRequest", "fallback": "rebuildSystemPrompt", "name": "sandbox-guidance"})
    for round_ in range(rounds):
        if round_:
            emit("session.resume", {"resumeTime": "synthetic", "selectedModel": model, "contextTier": None, "sessionLimits": None, "context": {"cwd": "/synthetic/controller-" + str(round_)}, "remoteSteerable": False, "eventsFileSizeBytes": 1, "eventCount": len(rows), "alreadyInUse": False, "sessionWasActive": False, "managedModelControls": managed, "responsesReasoningKept": False})
        user, interaction = uid(), uid()
        operation = ("produce", "revise", "audit")[round_]
        question = "Synthetic original question " + str(round_)
        emit("user.message", {"content": question, "hasSubmittedTask": True, "transformedContent": "<current_datetime>synthetic</current_datetime>\n\n" + question, "messageId": user, "supportedNativeDocumentMimeTypes": [], "delivery": "idle", "interactionId": interaction, "turnId": "0", "parentAgentTaskId": uid()})
        emit("system.message", {"role": "system", "content": "Synthetic system context", "metadata": {}, "interactionId": interaction})
        names = [] if text_only else (["skill"] if skill and round_ == 0 else []) + ["report-render"]
        for step, name in enumerate([*names, None]):
            turn = str(step)
            start = emit("assistant.turn_start", {"turnId": turn, "interactionId": interaction, "agentMode": "interactive"})
            if round_ == step == 0 and not text_only:
                emit("session.tool_baseline", {"model": model, "surface": "chat:byok:none:agent=", "tools": [{"name": name, "deferred": False} for name in (["skill"] if skill else []) + ["report-render"]]}, start)
            sequence += 1
            emit("session.usage_record", {"apiCallIdFromUsageId": True, "usage": {"model": model, "accounting": {"sourceSessionId": session, "sequence": sequence, "usageId": "api-" + str(sequence)}, "aiCreditsStatus": "unavailable", "availableToolCount": 0 if text_only else 2 if skill else 1, "contentFilterTriggered": False, "finishReason": "tool_calls" if name else "stop"}}, start)
            args = {"skill": "pinned-report"} if name == "skill" else {"operation": operation, **({"policy": "policy-unit"} if skill else {})}
            call = {"toolCallId": "call-" + uid(), "name": name, "arguments": args, "type": "function"}
            if name == "report-render":
                call.update(mcpServerName="report", mcpToolName="render", toolTitle="render")
            emit("assistant.message", {"messageId": uid(), "originatingMessageId": user, "model": model, "content": "" if name else "Synthetic answer" if text_only else "done", "toolRequests": [call] if name else [], "interactionId": interaction, "turnId": turn, "rte": False, "apiCallId": "api-" + str(sequence)})
            if name:
                metadata = {"mcpServerName": "report", "mcpConfigServerName": "report", "mcpToolName": "render", "mcpTransport": "stdio", "mcpConfigSource": "user"} if name == "report-render" else {}
                emit("tool.execution_start", {"toolCallId": call["toolCallId"], "toolName": name, "arguments": args, "turnId": turn, "model": model, **metadata})
                emit("tool.execution_complete", {"toolCallId": call["toolCallId"], "model": model, "interactionId": interaction, "turnId": turn, "rte": False, "success": True, "result": {"content": 'Skill "pinned-report" loaded successfully. Follow the instructions in the skill context.' if name == "skill" else "written"}})
                if name == "skill":
                    invoked = emit("skill.invoked", {"name": "pinned-report", "path": directory + "/SKILL.md", "content": body, "allowedTools": [], "source": "plugin", "pluginName": "agentmoor-pins", "pluginVersion": "1.0.0", "description": "Synthetic original pin.", "trigger": "agent-invoked", "model": model, "invokedAtTurn": 1})
                    import hashlib
                    emit("skill.context_delivered_ref", {"interactionId": interaction, "source": "skill-pinned-report", "contentId": "sha256:" + hashlib.sha256(body.encode()).hexdigest(), "prefix": '<skill-context name="pinned-report">\nBase directory for this skill: ' + directory + '\n\nAdditional skill files available if needed (use as directed by SKILL.md):\n' + ''.join('  - ' + directory + '/' + member + '\n' for member in members if member != 'SKILL.md') + '\n', "suffix": "\n</skill-context>"}, invoked)
            emit("assistant.turn_end", {"turnId": turn})
        emit("session.usage_checkpoint", {"totalPremiumRequests": 0, "totalNanoAiu": 0, "modelCacheState": [], "promptCacheBreakState": []})
        emit("session.shutdown", {"shutdownType": "routine", "currentModel": model, "agentInvocationCounts": {}, "usageAccountingWatermarks": {session: sequence}, "codeChanges": {"linesAdded": 0, "linesRemoved": 0, "filesModified": []}})
    return session, rows, manifest, members


def copilot_archive(session, rows, extra=None, wire=None, directories=('research', 'files')):
    from copilot_journal import CHECKPOINTS
    cwd = next(row['data']['context']['cwd'] for row in reversed(rows) if row['type'] in ('session.start', 'session.resume'))
    files = {'events.jsonl': wire if wire is not None else b''.join((json.dumps(row) + '\n').encode() for row in rows),
             'workspace.yaml': f'id: {session}\ncwd: {cwd}\nclient_name: github/cli\nlast_client_name: github/cli\nname: synthetic\nuser_named: false\nsummary_count: 0\nfork_count: 0\n'.encode(),
             '.workspace-fork.lock': b'', 'checkpoints/index.md': CHECKPOINTS, 'rewind-file-snapshots/tracking.json': b'{"schema":1,"tracking":true}\n'}
    files.update(extra or {})
    stream = io.BytesIO()
    with tarfile.open(fileobj=stream, mode='w') as archive:
        for name in directories:
            entry = tarfile.TarInfo(session + '/' + name);entry.type = tarfile.DIRTYPE;archive.addfile(entry)
        for name, raw in files.items():
            entry = tarfile.TarInfo(session + '/' + name);entry.size = len(raw);archive.addfile(entry, io.BytesIO(raw))
    return stream.getvalue()


def kimi_fixture(skill=False, text_only=False, rounds=1):
    """Synthetic native-shaped controls; actual fixed-native replay is separate."""
    session = "session_" + str(uuid.UUID(int=1))
    bucket, home = "wd_controller_synthetic", "/private/home-current"
    state = {"id": session, "version": 2, "cwd": "/run/guest/run/controller", "archived": False, "custom": {},
             "agents": {"main": {"type": "main", "homedir": home + "/.kimi-code/sessions/" + bucket + "/" + session + "/agents/main"}},
             "lastTurnReason": "completed"}
    names = [] if text_only else ["Skill", "mcp__report__render"] if skill else ["mcp__report__render"]
    rows = [{"type": "metadata", "protocol_version": "1.5", "min_protocol_version": "1.5"},
            {"type": "profile.bind", "agentId": "main", "profileName": "agentmoor-text" if text_only else "agentmoor-file",
             "modelAlias": "agentmoor", "thinkingEffort": "off", "systemPrompt": "Synthetic closed profile",
             "environmentDisclosure": {"cwd": state["cwd"]}, "agentsMdPaths": [], "activeToolNames": names,
             "disallowedTools": ["select_tools"], "subagents": []}]
    serial = 1

    def uid():
        nonlocal serial
        serial += 1
        return str(uuid.UUID(int=serial))

    for index in range(rounds):
        prompt_id, operation = "msg_synthetic_" + str(index), ("produce", "revise", "audit")[index]
        question = "Synthetic original CSV question " + str(index)
        parts = [{"type": "text", "text": question}]
        rows += [{"type": "turn.prompt", "agentId": "main", "turnId": index, "promptId": prompt_id, "input": parts,
                  "origin": {"kind": "user"}, "trigger": "normal"},
                 {"type": "context.append_message", "agentId": "main", "message": {"role": "user", "content": parts,
                  "id": prompt_id, "toolCalls": [], "origin": {"kind": "user"}}}]
        names = [] if text_only else ["Skill", "mcp__report__render"] if skill else ["mcp__report__render"]
        for step, name in enumerate([*names, None], 1):
            step_id = uid()

            def event(value):
                rows.append({"type": "context.append_loop_event", "agentId": "main", "event": value})

            common = {"turnId": str(index), "step": step}
            event({"type": "step.begin", "uuid": step_id, **common})
            if name:
                call_id, call_uuid = "call_" + uid(), uid()
                args = {"skill": "pinned-report", "args": question} if name == "Skill" else {"operation": operation}
                if skill and name != "Skill":
                    args["policy"] = "policy-original"
                event({"type": "tool.call", "uuid": call_uuid, "stepUuid": step_id, "toolCallId": call_id,
                       "name": name, "args": args, "argsRaw": json.dumps(args), **common})
                event({"type": "tool.result", "parentUuid": call_uuid, "toolCallId": call_id,
                       "result": {"output": 'Skill "pinned-report" loaded inline. Follow its instructions.' if name == "Skill" else "written", "durationMs": 0}})
            else:
                event({"type": "content.part", "uuid": uid(), "stepUuid": step_id,
                       "part": {"type": "text", "text": '{"answer":"synthetic"}' if text_only else "done"}, **common})
            event({"type": "step.end", "uuid": step_id, "finishReason": "tool_use" if name else "end_turn", **common})
            if name == "Skill":
                path = home + "/.kimi-code/skills/pinned-report/SKILL.md"
                loaded = ('Skill tool loaded instructions for this request. Follow them.\n\n<skill-loaded name="pinned-report" '
                          'trigger="model-tool" source="user" dir="' + str(Path(path).parent) + '" args="' + question + '">\n'
                          'SKILL_POLICY=policy-original\nARGUMENTS: ' + question + '\n</skill-loaded>\n')
                rows.append({"type": "context.append_message", "agentId": "main", "message": {"role": "user", "toolCalls": [],
                             "content": [{"type": "text", "text": loaded}], "origin": {"kind": "skill_activation", "activationId": uid(),
                             "skillName": "pinned-report", "skillArgs": question, "trigger": "model-tool", "skillSource": "user", "skillPath": path}}})
        rows += [{"type": "turn.ended", "agentId": "main", "turnId": index, "reason": "completed",
                  "replyModel": {"provider": "openai", "model": "gpt-4.1"}, "modelSteps": [
                      {"provider": "openai", "model": "gpt-4.1", "isKfc": False, "step": step, "role": "step"}
                      for step in range(1, len(names) + 2)]},
                 {"type": "prompt.completed", "agentId": "main", "promptId": prompt_id, "reason": "completed"}]
    return state, rows


def kimi_archive(state, rows, extra=None, bare=False):
    prefix = "" if bare else state["agents"]["main"]["homedir"].split("/.kimi-code/sessions/")[1].removesuffix("/agents/main") + "/"
    entries = {prefix + "state.json": json.dumps(state).encode(),
               prefix + "agents/main/wire.jsonl": b"".join((json.dumps(row) + "\n").encode() for row in rows)}
    entries.update(extra or {})
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w") as tar:
        for name, raw in entries.items():
            member = tarfile.TarInfo(name)
            member.size = len(raw)
            tar.addfile(member, io.BytesIO(raw))
    return output.getvalue()


class NativeAssets(unittest.TestCase):
    def test_kimi_native_tasks_use_private_controller_and_fixed_business_counter(self):
        runtime = ISOLATED["kimi"]
        self.assertEqual(runtime["counter_workspace"], "/run/guest/run/workspace")
        self.assertTrue(is_native_task(runtime, ["--skills-dir", "/private/skills", "-S", "session_original", "-p", "current question"]))
        for args in (["--version"], ["--skills-dir", "/private/skills", "--version"],
                     ["--skills-dir", "/private/skills", "session", "inspect", "session_original"],
                     ["--skills-dir", "/private/skills", "export", "session_original"]):
            with self.subTest(arguments=args):
                self.assertFalse(is_native_task(runtime, args))

    def test_kimi_durable_result_and_current_causal_identity_are_required(self):
        state, rows = kimi_fixture(rounds=2)
        check = native_file_check("kimi")
        check(kimi_archive(state, rows), state["id"], {"operation": "revise"})
        for failure in ("tool error followed by done", "duplicate result", "foreign result parent", "foreign tool call id",
                        "wrong step", "foreign agent", "unanswered latest question", "unknown control", "profile grew tools",
                        "args differ from native bytes", "only historical render", "missing final step", "false model ledger", "reused content uuid"):
            with self.subTest(failure=failure):
                changed = copy.deepcopy(rows)
                events = [row["event"] for row in changed if row["type"] == "context.append_loop_event"]
                result = [event for event in events if event["type"] == "tool.result"][-1]
                call = [event for event in events if event["type"] == "tool.call"][-1]
                if failure == "tool error followed by done":
                    result["result"]["isError"] = True
                elif failure == "duplicate result":
                    position = next(i for i, row in enumerate(changed) if row.get("event") is result)
                    changed.insert(position + 1, copy.deepcopy(changed[position]))
                elif failure == "foreign result parent":
                    result["parentUuid"] = "foreign"
                elif failure == "foreign tool call id":
                    result["toolCallId"] = "foreign"
                elif failure == "wrong step":
                    call["step"] = 99
                elif failure == "foreign agent":
                    changed[-1]["agentId"] = "foreign"
                elif failure == "unanswered latest question":
                    changed.append({"type": "turn.prompt", "agentId": "main", "turnId": 2, "promptId": "new-current",
                                    "input": [{"type": "text", "text": "new question"}], "origin": {"kind": "user"}, "trigger": "normal"})
                elif failure == "unknown control":
                    changed.append({"type": "context.replace_messages", "agentId": "main", "messages": []})
                elif failure == "profile grew tools":
                    changed[1]["activeToolNames"].append("Bash")
                elif failure == "args differ from native bytes":
                    call["argsRaw"] = '{"operation":"audit"}'
                elif failure == "only historical render":
                    changed = [row for row in changed if row.get("event", {}).get("type") not in ("tool.call", "tool.result") or row["event"] not in (call, result)]
                elif failure == "false model ledger":
                    ended = [row for row in changed if row["type"] == "turn.ended"][-1]
                    ended["modelSteps"][-1]["model"] = "foreign-model"
                elif failure == "reused content uuid":
                    [event for event in events if event["type"] == "content.part"][-1]["uuid"] = call["uuid"]
                else:
                    last = [event for event in events if event["type"] == "step.end"][-1]
                    changed = [row for row in changed if row.get("event") is not last]
                with self.assertRaises(AssertionError):
                    check(kimi_archive(state, changed), state["id"], {"operation": "revise"})

    def test_kimi_skill_must_activate_in_the_current_turn_with_original_pin_policy(self):
        state, rows = kimi_fixture(skill=True, rounds=2)
        check = native_file_check("kimi")
        expected = {"operation": "revise", "policy": "policy-original"}
        check(kimi_archive(state, rows), state["id"], expected)
        for failure in ("historical activation only", "old question reused", "foreign current path", "activation before result", "changed original pin"):
            with self.subTest(failure=failure):
                changed = copy.deepcopy(rows)
                activations = [row for row in changed if row.get("message", {}).get("origin", {}).get("kind") == "skill_activation"]
                last = activations[-1]
                if failure == "historical activation only":
                    changed.remove(last)
                elif failure == "old question reused":
                    last["message"]["origin"]["skillArgs"] = activations[0]["message"]["origin"]["skillArgs"]
                elif failure == "foreign current path":
                    last["message"]["origin"]["skillPath"] = "/other/.kimi-code/skills/pinned-report/SKILL.md"
                elif failure == "activation before result":
                    position = changed.index(last)
                    changed.remove(last)
                    changed.insert(position - 2, last)
                else:
                    activations[0]["message"]["content"][0]["text"] = activations[0]["message"]["content"][0]["text"].replace("policy-original", "policy-tampered")
                with self.assertRaises(AssertionError):
                    check(kimi_archive(state, changed), state["id"], expected)

    def test_kimi_native_tree_must_be_the_assigned_bucket_session_without_extra_roots(self):
        state, rows = kimi_fixture()
        check = native_file_check("kimi")
        for raw in (kimi_archive(state, rows, bare=True), kimi_archive(state, rows, {"index.json": b"{}"}),
                    kimi_archive(state, rows, {"wd_other/session_foreign/state.json": b"{}"})):
            with self.assertRaises(AssertionError):
                check(raw, state["id"], {"operation": "produce"})
        changed = copy.deepcopy(state)
        changed["id"] = "session_" + str(uuid.UUID(int=2))
        with self.assertRaises(AssertionError):
            check(kimi_archive(changed, rows), state["id"], {"operation": "produce"})

    def test_kimi_text_has_zero_tools_and_a_fresh_current_turn(self):
        state, rows = kimi_fixture(text_only=True, rounds=3)
        native_text_check("kimi", kimi_archive(state, rows), state["id"])
        changed = copy.deepcopy(rows)
        changed[1]["activeToolNames"] = ["mcp__report__render"]
        with self.assertRaises(AssertionError):
            native_text_check("kimi", kimi_archive(state, changed), state["id"])

    def test_private_controller_metadata_is_not_counted_as_a_task(self):
        runtime = ISOLATED["gemini-cli"]
        self.assertFalse(is_native_task(runtime, ["--skip-trust", "--list-sessions"]))
        self.assertFalse(is_native_task(runtime, ["--version"]))
        self.assertTrue(is_native_task(runtime, ["--skip-trust", "--admin-policy", "/private/policy.toml", "--output-format", "stream-json", "--resume", "original-id"]))
        self.assertEqual(runtime["counter_workspace"], "/run/guest/run/workspace")

    def test_gemini_journal_updates_cannot_rewrite_completed_tools_or_business_history(self):
        session = "synthetic-original-session"
        timestamp = "2026-11-29T00:00:00Z"
        response = {"functionResponse": {"id": "render__current", "name": "mcp_report_render",
                     "response": {"output": "<untrusted_context>\nwritten\n</untrusted_context>"}}}
        tool = {"id": "render__current", "name": "mcp_report_render", "args": {"operation": "produce"}, "status": "success",
                "result": [response], "resultDisplay": "written"}
        user = {"id": "user-current", "timestamp": timestamp, "type": "user", "content": [{"text": "Produce the file report."}]}
        call = {"id": "assistant-call", "timestamp": timestamp, "type": "gemini", "model": "gemini-2.5-flash", "content": "", "toolCalls": [tool]}
        reply = {"id": "user-result", "timestamp": timestamp, "type": "user", "content": [response]}
        done = {"id": "assistant-final", "timestamp": timestamp, "type": "gemini", "model": "gemini-2.5-flash", "content": "done"}
        initial = {k: copy.deepcopy(v) for k, v in call.items() if k != "toolCalls"}
        scheduled = copy.deepcopy(call)
        scheduled["toolCalls"] = [{k: v for k, v in tool.items() if k not in ("result", "resultDisplay")}]
        scheduled["toolCalls"][0]["status"] = "scheduled"
        rows = [{"sessionId": session, "projectHash": "f" * 64, "startTime": timestamp, "lastUpdated": timestamp, "kind": "main"},
                user, initial, scheduled, call, reply, done, {"$set": {"lastUpdated": timestamp}},
                {"$patch": {"updates": [{"id": "assistant-call", "content": [{"functionCall": {
                    "id": tool["id"], "name": tool["name"], "args": tool["args"]}}]},
                    {"id": "assistant-final", "content": [{"text": "done"}]}]}}]
        check = native_file_check("gemini-cli")
        check(transcript(rows), session, {"operation": "produce"})
        for failure in ("tool error despite final done", "foreign session", "rewrite old question", "unknown control", "foreign patch id",
                        "erase history", "rewrite completed tool", "duplicate result", "historical completion", "result before call"):
            with self.subTest(failure=failure):
                changed = copy.deepcopy(rows)
                if failure == "tool error despite final done":
                    changed[4]["toolCalls"][0]["status"] = "error"
                elif failure == "foreign session":
                    changed.append({"$set": {"sessionId": "foreign"}})
                elif failure == "rewrite old question":
                    changed.append({"$patch": {"updates": [{"id": "user-current", "content": [{"text": "Changed original CSV"}]}]}})
                elif failure == "unknown control":
                    changed.append({"$unknown": {}})
                elif failure == "foreign patch id":
                    changed.append({"$patch": {"updates": [{"id": "foreign", "content": []}]}})
                elif failure == "erase history":
                    changed.append({"$patch": {"deletes": ["user-current"]}})
                elif failure == "rewrite completed tool":
                    extra = copy.deepcopy(call)
                    extra["toolCalls"][0]["args"] = {"operation": "audit"}
                    changed.insert(5, extra)
                elif failure == "duplicate result":
                    extra = copy.deepcopy(reply)
                    extra["id"] = "another-result"
                    changed.insert(6, extra)
                elif failure == "historical completion":
                    extra = copy.deepcopy(user)
                    extra["id"] = "unanswered-user"
                    changed.append(extra)
                elif failure == "result before call":
                    changed.remove(changed[5])
                    changed.insert(2, copy.deepcopy(reply))
                with self.assertRaises((AssertionError, KeyError, TypeError)):
                    check(transcript(changed), session, {"operation": "produce"})

    def test_fixed_gemini_native_file_and_skill_histories_bind_all_real_results(self):
        fixtures = Path(__file__).resolve().parents[2] / "internal/adapters/gemini/testdata/native-0.70.0"
        paths = [fixtures / (kind + "-" + str(index) + "-native.jsonl")
                 for kind in ("file", "skill") for index in range(3)]
        check = native_file_check("gemini-cli")
        for path in paths:
            rows = [json.loads(line) for line in path.read_text().splitlines()]
            expected = {"operation": ("produce", "revise", "audit")[int(path.name.split("-")[1])]}
            if path.name.startswith("skill-"):
                expected["policy"] = "policy-67518efd7cff46c9bb58c8fdd2e9cebb"
            with self.subTest(native=path.name):
                check(transcript(rows), rows[0]["sessionId"], expected)
        error = [json.loads(line) for line in (fixtures / "file-error-0-native.jsonl").read_text().splitlines()]
        with self.assertRaises(AssertionError):
            check(transcript(error), error[0]["sessionId"], {"operation": "produce"})

        for failure in ("foreign current response", "foreign historical response", "activation finishes after render",
                        "scheduled error disappears", "scheduled error changes", "wrong response name", "response hides business text",
                        "mixed response part", "historical result after final"):
            with self.subTest(failure=failure):
                name = "skill-0" if failure == "activation finishes after render" else "file-2" if failure in ("foreign historical response", "historical result after final") else "file-0"
                rows = [json.loads(line) for line in (fixtures / (name + "-native.jsonl")).read_text().splitlines()]
                expected = {"operation": "audit" if name == "file-2" else "produce"}
                if name.startswith("skill-"):
                    expected["policy"] = "policy-67518efd7cff46c9bb58c8fdd2e9cebb"
                if failure in ("foreign current response", "foreign historical response"):
                    position = next(index for index, row in enumerate(rows) if row.get("type") == "gemini" and row.get("content") == "done")
                    rows.insert(position, {"id": "foreign-response-row", "type": "user", "timestamp": rows[position]["timestamp"],
                                           "content": [{"functionResponse": {"id": "foreign-no-call", "name": "unapproved_tool",
                                                       "response": {"error": "Unrelated failed execution"}}}]})
                elif failure == "activation finishes after render":
                    position = next(index for index, row in enumerate(rows) if row.get("type") == "user" and any(
                        part.get("functionResponse", {}).get("name") == "activate_skill" for part in row.get("content", [])
                    ))
                    response = rows.pop(position)
                    position = next(index for index, row in enumerate(rows) if any(
                        tool["name"] == "mcp_report_render" and tool["status"] == "success" for tool in row.get("toolCalls", [])
                    ))
                    rows.insert(position + 1, response)
                elif failure in ("scheduled error disappears", "scheduled error changes"):
                    scheduled = next(row["toolCalls"][0] for row in rows if row.get("toolCalls") and row["toolCalls"][0]["status"] == "scheduled")
                    scheduled["error"] = {"message": "Original native tool error"}
                    if failure == "scheduled error changes":
                        complete = next(row["toolCalls"][0] for row in rows if row.get("toolCalls") and row["toolCalls"][0]["status"] == "success")
                        complete["error"] = {"message": "Changed native tool error"}
                else:
                    result = next(row for row in rows if row.get("type") == "user" and any(
                        "functionResponse" in part for part in row.get("content", [])
                    ))
                    if failure == "wrong response name":
                        result["content"][0]["functionResponse"]["name"] = "foreign_tool"
                    elif failure == "response hides business text":
                        result["content"].append({"text": "Unanswered business message"})
                    elif failure == "mixed response part":
                        result["content"][0]["text"] = "Unanswered business message"
                    else:
                        rows.remove(result)
                        position = next(index for index, row in enumerate(rows) if row.get("type") == "gemini" and row.get("content") == "done")
                        rows.insert(position + 1, result)
                with self.assertRaises(AssertionError):
                    check(transcript(rows), rows[0]["sessionId"], expected)

    def test_claude_actual_tool_error_cannot_hide_behind_final_done(self):
        session = "synthetic-original-session"
        rows = [
            {"type": "user", "sessionId": session, "message": {"role": "user", "content": "Produce the file report."}},
            {"type": "assistant", "sessionId": session, "message": {"role": "assistant", "stop_reason": "tool_use", "content": [
                {"type": "tool_use", "name": "mcp__report__render", "id": "toolu_current", "input": {"operation": "produce"}}]}},
            {"type": "user", "sessionId": session, "message": {"role": "user", "content": [
                {"type": "tool_result", "tool_use_id": "toolu_current", "content": [{"type": "text", "text": "written"}]}]}},
            {"type": "assistant", "sessionId": session, "message": {"role": "assistant", "stop_reason": "end_turn", "content": [{"type": "text", "text": "done"}]}},
        ]
        native_file_check("claude-code")(transcript(rows), session, {"operation": "produce"})
        opaque = {"type": "opaque-native-bookkeeping", "unknown": {"preserved": True}}
        native_file_check("claude-code")(transcript([opaque, *rows, opaque]), session, {"operation": "produce"})
        for failure in ("real tool error", "foreign session", "missing identity", "partial missing identity", "only historical render",
                        "duplicate render", "duplicate result", "result before call", "result after final", "empty call id", "blank call id", "historical call id reused"):
            with self.subTest(failure=failure):
                changed = copy.deepcopy(rows)
                if failure == "real tool error":
                    result = changed[2]["message"]["content"][0]
                    result.update(is_error=True, content="Error: actual tool failed")
                elif failure == "foreign session":
                    changed[1]["sessionId"] = "foreign"
                elif failure == "missing identity":
                    for row in changed:
                        row.pop("sessionId")
                elif failure == "partial missing identity":
                    changed[2].pop("sessionId")
                elif failure == "only historical render":
                    changed.insert(-1, copy.deepcopy(rows[0]))
                elif failure == "duplicate render":
                    changed.insert(2, copy.deepcopy(rows[1]))
                elif failure == "duplicate result":
                    changed.insert(3, copy.deepcopy(rows[2]))
                elif failure == "result before call":
                    changed[1], changed[2] = changed[2], changed[1]
                elif failure == "result after final":
                    changed[2], changed[3] = changed[3], changed[2]
                elif failure in ("empty call id", "blank call id"):
                    value = "" if failure == "empty call id" else "   "
                    changed[1]["message"]["content"][0]["id"] = value
                    changed[2]["message"]["content"][0]["tool_use_id"] = value
                else:
                    changed = copy.deepcopy(rows) + changed
                with self.assertRaises(AssertionError):
                    native_file_check("claude-code")(transcript(changed), session, {"operation": "produce"})

    def test_claude_text_requires_current_turn_completion_and_message_identity(self):
        session = "synthetic-original-session"
        rows = [{"type": "user", "sessionId": session, "message": {"role": "user", "content": "Original CSV"}},
                {"type": "assistant", "sessionId": session, "message": {"role": "assistant", "stop_reason": "end_turn",
                 "content": [{"type": "text", "text": "original answer"}]}}]
        native_text_check("claude-code", transcript(rows), session)
        for index in range(len(rows)):
            changed = copy.deepcopy(rows)
            changed[index].pop("sessionId")
            with self.subTest(missing_message_identity=index), self.assertRaises(AssertionError):
                native_text_check("claude-code", transcript(changed), session)
        unanswered = [*rows, {"type": "user", "sessionId": session, "message": {"role": "user", "content": "Current question"}}]
        with self.assertRaises(AssertionError):
            native_text_check("claude-code", transcript(unanswered), session)
        finished = [*unanswered, {"type": "assistant", "sessionId": session, "message": {"role": "assistant", "stop_reason": "end_turn",
                    "content": [{"type": "text", "text": "current answer"}]}}]
        native_text_check("claude-code", transcript(finished), session)

    def test_fixed_claude_native_file_and_skill_histories_have_current_completions(self):
        fixtures = Path(__file__).resolve().parents[2] / "internal/adapters/claudecode/testdata/native-2.1.330"
        paths = sorted(fixtures.glob("*-native.jsonl"))
        self.assertEqual(len(paths), 6)
        for path in paths:
            rows = [json.loads(line) for line in path.read_text().splitlines()]
            session = next(row["sessionId"] for row in rows if row.get("type") == "user")
            with self.subTest(native=path.name):
                native_text_check("claude-code", transcript(rows), session)

    def test_file_based_sessions_keep_native_header_identity(self):
        for agent, header in (
            ("codex", {"type": "session_meta", "payload": {"id": "native-id"}}),
            ("pi", {"type": "session", "version": 3, "id": "native-id"}),
        ):
            native_text_check(agent, archive(header), "native-id")
            with self.assertRaises(AssertionError):
                native_text_check(agent, archive(header), "different-id")
            with self.assertRaises(AssertionError):
                native_text_check(agent, archive(header, header), "native-id")

    def test_raw_opencode_export_is_not_a_tar_archive(self):
        session = "ses_synthetic"
        native = {"info": {"id": session, "directory": "/run/guest/run/workspace"}, "messages": [
            {"info": {"sessionID": session, "role": "user"}, "parts": [{"type": "text", "text": "produce"}]}, {
            "info": {"sessionID": session, "role": "assistant", "finish": "stop", "time": {"created": 1, "completed": 2}},
            "parts": [{"type": "tool", "tool": "report_render", "callID": "call_current", "state": {"status": "completed", "input": {"operation": "produce"},
                       "output": "written", "metadata": {"truncated": False}, "time": {"start": 1, "end": 2}}},
                      {"type": "text", "text": "done"}],
        }]}
        raw = json.dumps(native).encode()
        native_text_check("opencode", raw, session)
        native_file_check("opencode")(raw, session, {"operation": "produce"})
        with self.assertRaises(AssertionError):
            native_text_check("opencode", raw, "ses_other")
        for failure in ("tool error", "error before success", "duplicate render", "only historical render"):
            with self.subTest(failure=failure):
                changed = copy.deepcopy(native)
                parts = changed["messages"][-1]["parts"]
                if failure == "tool error":
                    parts[0]["state"]["status"] = "error"
                elif failure in ("error before success", "duplicate render"):
                    earlier = copy.deepcopy(parts[0])
                    earlier["callID"] = "call_earlier"
                    if failure == "error before success":
                        earlier["state"]["status"] = "error"
                    parts.insert(0, earlier)
                else:
                    changed["messages"].insert(0, {"info": {"sessionID": session, "role": "assistant"}, "parts": [parts.pop(0)]})
                with self.assertRaises(AssertionError):
                    native_file_check("opencode")(json.dumps(changed).encode(), session, {"operation": "produce"})

    def test_copilot_reuses_original_skill_context_across_reset_turn_ids(self):
        session, rows, manifest, members = copilot_fixture(skill=True, rounds=3)
        checker = native_file_check("copilot", manifest, members)
        checker(copilot_archive(session, rows), session, {"operation": "audit", "policy": "policy-unit"})
        self.assertEqual(sum(row['type'] == 'skill.invoked' for row in rows), 1)
        self.assertEqual([row['data']['turnId'] for row in rows if row['type'] == 'user.message'], ['0', '0', '0'])
        with self.assertRaises(AssertionError):
            native_file_check("copilot")(copilot_archive(session, rows), session, {"operation": "audit", "policy": "policy-unit"})

    def test_copilot_same_cwd_resume_inherits_only_valid_system_and_usage_snapshot(self):
        # Fixed1.0.117 same-path restore actually omits repeated system.message
        # and zero-cost usage_checkpoint; fresh controller paths emit both.
        session, original, _, _ = copilot_fixture(rounds=2)

        def remove(rows, target):
            rows.remove(target)
            for row in rows:
                if row['parentId'] == target['id']:
                    row['parentId'] = target['parentId']
            for index, row in enumerate(rows):
                if row['type'] == 'session.resume': row['data']['eventCount'] = index

        resumed = next(row for row in original if row['type'] == 'session.resume')
        resumed['data']['context']['cwd'] = original[0]['data']['context']['cwd']
        for kind in ('system.message', 'session.usage_checkpoint'):
            remove(original, next(row for row in reversed(original) if row['type'] == kind))
        proof = native_file_check('copilot')(copilot_archive(session, original), session, {'operation': 'revise'})
        from copilot_journal import check_stdout
        printed = [copy.deepcopy(row) for row in proof['turn']['rows'] if row['type'] in {'user.message', 'assistant.turn_start', 'assistant.turn_end', 'assistant.message', 'tool.execution_start', 'tool.execution_complete'}]
        printed.append({'type': 'result', 'sessionId': session, 'exitCode': 0})
        printed_start = next(row for row in printed if row['type'] == 'assistant.turn_start')
        printed_start['parentId'] = str(uuid.UUID(int=999))
        output = lambda rows: b''.join((json.dumps(row) + '\n').encode() for row in rows)
        check_stdout(output(printed), proof, session)
        for failure in ('first start data', 'later start parent', 'user parent', 'end parent'):
            changed = copy.deepcopy(printed)
            if failure == 'first start data': next(row for row in changed if row['type'] == 'assistant.turn_start')['data']['interactionId'] = str(uuid.UUID(int=998))
            elif failure == 'later start parent': next(row for row in reversed(changed) if row['type'] == 'assistant.turn_start')['parentId'] = str(uuid.UUID(int=998))
            elif failure == 'user parent': next(row for row in changed if row['type'] == 'user.message')['parentId'] = str(uuid.UUID(int=998))
            else: next(row for row in changed if row['type'] == 'assistant.turn_end')['parentId'] = str(uuid.UUID(int=998))
            with self.subTest(stdout_failure=failure), self.assertRaises(AssertionError):
                check_stdout(output(changed), proof, session)
        for failure in ('missing initial system', 'changed cwd', 'context changed', 'instruction update',
                        'missing retained snapshot', 'invalid retained snapshot', 'missing current usage',
                        'old watermark', 'foreign interaction', 'current tool error'):
            rows = copy.deepcopy(original)
            resume = next(row for row in rows if row['type'] == 'session.resume')
            if failure == 'missing initial system': remove(rows, next(row for row in rows if row['type'] == 'system.message'))
            elif failure == 'changed cwd': resume['data']['context']['cwd'] = '/synthetic/changed-controller'
            elif failure in ('context changed', 'instruction update'):
                update = {'type': 'session.context_changed', 'data': {'cwd': resume['data']['context']['cwd']}}
                if failure == 'instruction update':
                    update = copy.deepcopy(next(row for row in rows if row['type'] == 'instruction.update'))
                update.update(id=str(uuid.UUID(int=999)), timestamp='2026-11-29T00:00:00.000Z', parentId=resume['id'])
                rows[rows.index(resume) + 1]['parentId'] = update['id']
                rows.insert(rows.index(resume) + 1, update)
            elif failure == 'missing retained snapshot': remove(rows, next(row for row in rows if row['type'] == 'session.usage_checkpoint'))
            elif failure == 'invalid retained snapshot': next(row for row in rows if row['type'] == 'session.usage_checkpoint')['data']['modelCacheState'] = ['foreign']
            elif failure == 'missing current usage': remove(rows, next(row for row in reversed(rows) if row['type'] == 'session.usage_record'))
            elif failure == 'old watermark': rows[-1]['data']['usageAccountingWatermarks'][session] -= 1
            elif failure == 'foreign interaction': next(row for row in reversed(rows) if row['type'] == 'assistant.turn_start')['data']['interactionId'] = str(uuid.UUID(int=999))
            else: next(row for row in reversed(rows) if row['type'] == 'tool.execution_complete')['data']['success'] = False
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check('copilot')(copilot_archive(session, rows), session, {'operation': 'revise'})

    def test_copilot_binds_branch_parent_message_interaction_and_call_identity(self):
        session, original, _, _ = copilot_fixture(rounds=2)
        native_file_check("copilot")(copilot_archive(session, original), session, {"operation": "revise"})
        for failure in ('orphan usage', 'duplicate event', 'foreign user', 'foreign interaction', 'call mismatch', 'step reset inside turn', 'unknown control'):
            rows = copy.deepcopy(original)
            target = next(row for row in reversed(rows) if row['type'] == 'assistant.message' and row['data']['toolRequests'])
            if failure == 'orphan usage':
                next(row for row in reversed(rows) if row['type'] == 'session.usage_record')['parentId'] = rows[0]['id']
            elif failure == 'duplicate event':
                target['id'] = rows[0]['id']
            elif failure == 'foreign user':
                target['data']['originatingMessageId'] = str(uuid.UUID(int=999))
            elif failure == 'foreign interaction':
                target['data']['interactionId'] = str(uuid.UUID(int=999))
            elif failure == 'call mismatch':
                next(row for row in reversed(rows) if row['type'] == 'tool.execution_complete')['data']['toolCallId'] = 'foreign-call'
            elif failure == 'step reset inside turn':
                next(row for row in reversed(rows) if row['type'] == 'assistant.turn_start')['data']['turnId'] = '0'
            else:
                target['type'] = 'session.fork'
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check("copilot")(copilot_archive(session, rows), session, {"operation": "revise"})

    def test_copilot_tool_failure_cannot_be_hidden_by_done_or_cli_success(self):
        session, original, _, _ = copilot_fixture()
        for failure in ('success false', 'error value', 'isError value', 'missing tool result', 'extra assistant'):
            rows = copy.deepcopy(original)
            result = next(row for row in rows if row['type'] == 'tool.execution_complete')
            if failure == 'success false': result['data']['success'] = False
            elif failure == 'error value': result['data']['error'] = {'message': 'synthetic error'}
            elif failure == 'isError value': result['data']['result']['isError'] = True
            elif failure == 'missing tool result': rows.remove(result)
            else:
                extra = copy.deepcopy(next(row for row in reversed(rows) if row['type'] == 'assistant.message'))
                extra['id'] = str(uuid.UUID(int=999)); rows.insert(-2, extra)
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check("copilot")(copilot_archive(session, rows), session, {'operation': 'produce'})

    def test_copilot_skill_is_bound_to_actual_original_manifest_not_self_signed_hash(self):
        import hashlib
        session, original, manifest, members = copilot_fixture(skill=True)
        for failure in ('coherent body and hash', 'foreign resource', 'foreign plugin', 'bad content hash', 'extra context', 'ended turn parent', 'late context'):
            rows = copy.deepcopy(original)
            invoked = next(row for row in rows if row['type'] == 'skill.invoked')
            context = next(row for row in rows if row['type'] == 'skill.context_delivered_ref')
            if failure == 'coherent body and hash':
                invoked['data']['content'] = invoked['data']['content'].replace('immutable', 'forged')
                context['data']['contentId'] = 'sha256:' + hashlib.sha256(invoked['data']['content'].encode()).hexdigest()
            elif failure == 'foreign resource': context['data']['prefix'] = context['data']['prefix'].replace('/references/rule.json', '/../foreign.json')
            elif failure == 'foreign plugin': invoked['data']['pluginName'] = 'foreign-plugin'
            elif failure == 'bad content hash': context['data']['contentId'] = 'sha256:' + '0' * 64
            elif failure == 'ended turn parent':
                context['parentId'] = next(row['id'] for row in rows[rows.index(context) + 1:] if row['type'] == 'assistant.turn_end')
            elif failure == 'late context':
                rows.remove(context)
                ended = next(row for row in rows[rows.index(invoked) + 1:] if row['type'] == 'assistant.turn_end')
                rows.insert(rows.index(ended) + 1, context)
            else:
                extra = copy.deepcopy(context);extra['id'] = str(uuid.UUID(int=999));rows.insert(rows.index(context) + 1, extra)
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check('copilot', manifest, members)(copilot_archive(session, rows), session, {'operation': 'produce', 'policy': 'policy-unit'})

    def test_copilot_archive_and_complete_raw_events_fail_closed(self):
        session, rows, _, _ = copilot_fixture(text_only=True)
        native_text_check('copilot', copilot_archive(session, rows), session)
        for extra in ({'session-store.db': b'not imported'}, {'other/events.jsonl': b'{}\n'}):
            with self.assertRaises(AssertionError): native_text_check('copilot', copilot_archive(session, rows, extra=extra), session)
        with self.assertRaises(AssertionError):
            native_text_check('copilot', copilot_archive(session, rows, directories=('research', 'files', 'unknown-empty')), session)
        wire = b''.join((json.dumps(row) + '\n').encode() for row in rows)
        for changed in (wire[:-1], wire.replace(b'"version": 1', b'"version": 1, "version": 1', 1)):
            with self.assertRaises(AssertionError): native_text_check('copilot', copilot_archive(session, rows, wire=changed), session)
        with self.assertRaises(AssertionError): native_text_check('copilot', copilot_archive(session, rows), str(uuid.UUID(int=999)))

    def test_copilot_stdout_must_include_each_matching_current_tool_result(self):
        from copilot_journal import unpack, journal, check_stdout
        session, rows, _, _ = copilot_fixture()
        proof = journal(unpack(copilot_archive(session, rows), session)[0], session, 'file')
        types = {'user.message', 'assistant.message', 'assistant.turn_start', 'assistant.turn_end', 'tool.execution_start', 'tool.execution_complete'}
        stdout = [copy.deepcopy(row) for row in rows if row['type'] in types]
        stdout.append({'type': 'result', 'sessionId': session, 'exitCode': 0})
        encoded = lambda value: b''.join((json.dumps(row) + '\n').encode() for row in value)
        check_stdout(encoded(stdout), proof, session)
        changed = [row for row in stdout if row['type'] != 'tool.execution_complete']
        with self.assertRaises(AssertionError): check_stdout(encoded(changed), proof, session)
        changed = copy.deepcopy(stdout)
        next(row for row in changed if row['type'] == 'tool.execution_complete')['data']['result']['detailedContent'] = 'forged'
        with self.assertRaises(AssertionError): check_stdout(encoded(changed), proof, session)

    def test_copilot_counter_requires_task_prompt_and_excludes_metadata(self):
        runtime = ISOLATED['copilot']
        self.assertTrue(is_native_task(runtime, ['--no-auto-update', '--model', 'gpt-4.1', '-p', 'question']))
        self.assertTrue(is_native_task(runtime, ['--no-auto-update', '-p', '--version']))
        for args in (['--version'], ['-v'], ['--no-auto-update', '--version'], ['--no-auto-update', '--resume', 'id']):
            self.assertFalse(is_native_task(runtime, args))
        self.assertEqual(runtime['counter_workspace'], '/run/guest/run/workspace')

    def test_copilot_continuation_preserves_observed_original_raw_prefix(self):
        session, first, _, _ = copilot_fixture()
        _, next_, _, _ = copilot_fixture(rounds=2)
        checker = native_file_check('copilot')
        checker(copilot_archive(session, first), session, {'operation': 'produce'})
        checker(copilot_archive(session, next_), session, {'operation': 'revise'})
        checker(copilot_archive(session, first), session, {'operation': 'produce'})
        changed = copy.deepcopy(next_)
        old = next(row for row in changed if row['type'] == 'user.message')
        old['data']['content'] = 'coherently rewritten original user'
        old['data']['transformedContent'] = '<current_datetime>synthetic</current_datetime>\n\n' + old['data']['content']
        with self.assertRaises(AssertionError):
            checker(copilot_archive(session, changed), session, {'operation': 'revise'})


def qwen_fixture(skill=False, text=False, rounds=1):
    """Synthetic fixed-native shapes, without native built-in instructions."""
    session, cwd, model = str(uuid.UUID(int=1)), '/synthetic/controller', 'gpt-4.1'
    manifest = b'---\nname: pinned-report\ndescription: Synthetic pin.\n---\nSKILL_POLICY=policy-unit\nOriginal immutable instructions.\n'
    rows, head = [], None
    def emit(kind, **fields):
        nonlocal head
        row = dict(uuid=str(uuid.UUID(int=10 + len(rows))), parentUuid=head,
                   sessionId=session, timestamp='2026-11-30T00:00:00Z', type=kind,
                   cwd=cwd, version='0.29.0', provenance={'user': 'real_user', 'assistant': 'assistant_output', 'tool_result': 'tool_result', 'system': 'system'}[kind], **fields)
        rows.append(row);head = row['uuid']
    emit('system', subtype='session_workflow_mode', systemPayload={'enabled': False})
    for turn in range(rounds):
        operation = ('produce', 'revise', 'audit')[turn]
        question = 'operation=' + operation + ' synthetic question'
        if skill:
            question = ('Base directory for this skill: /synthetic/home/.qwen/extensions/agentmoor-pins/skills/pinned-report\n'
                        'Important: ALWAYS resolve absolute paths from this base directory when working with skills.\n\n'
                        + manifest.split(b'---\n', 2)[2].decode() + '\n\n/agentmoor-pins:pinned-report ' + question
                        + '\n\nYour invocation arguments have been written verbatim to '
                        + '<skill-args-file>.qwen/tmp/s-' + session + '/qwen-skill-args-agentmoor-pins_pinned-report.txt</skill-args-file>\n'
                        + '<skill-args>' + question + '</skill-args>\n')
        else:
            question += '\n\n'
        emit('user', message={'role': 'user', 'parts': [{'text': question}]}, promptId=session + '########' + str(turn),
             executionContext={'modelId': model, 'authType': 'openai', 'approvalMode': 'auto' if skill else 'default'})
        if not text:
            args = {'operation': operation, **({'policy': 'policy-unit'} if skill else {})}
            call = {'id': 'call-' + str(turn), 'name': 'mcp__report__render', 'args': args}
            emit('assistant', model=model, message={'role': 'model', 'parts': [{'functionCall': call}]})
            emit('tool_result', message={'role': 'user', 'parts': [{'functionResponse': {'id': call['id'], 'name': call['name'], 'response': {'output': 'written'}}}]},
                 toolCallResult={'callId': call['id'], 'status': 'success', 'resultDisplay': 'written', 'executionStatus': 'success'})
        emit('assistant', model=model, message={'role': 'model', 'parts': [{'text': 'done'}]})
    return session, rows, manifest


def qwen_archive(session, rows, wire=None, prefix='', extra=None, directories=()):
    import re
    raw = wire if wire is not None else b''.join((json.dumps(row) + '\n').encode() for row in rows)
    filename = prefix + re.sub('[^A-Za-z0-9]', '-', rows[0]['cwd']) + '/chats/' + session + '.jsonl'
    members = {filename: raw, **(extra or {})}
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode='w') as tar:
        for name in directories:
            entry = tarfile.TarInfo(name);entry.type = tarfile.DIRTYPE;tar.addfile(entry)
        for name, content in members.items():
            entry = tarfile.TarInfo(name);entry.size = len(content);tar.addfile(entry, io.BytesIO(content))
    return output.getvalue()


class QwenNativeAssets(unittest.TestCase):
    def test_original_session_three_turns_and_fixed_archive_root(self):
        from runtimes import worker_configuration
        session, rows, manifest = qwen_fixture(skill=True, rounds=3)
        native_file_check('qwen-code', manifest)(qwen_archive(session, rows), session, {'operation': 'audit', 'policy': 'policy-unit'})
        self.assertEqual(worker_configuration('qwen-code'), {'control_dir': '/run/task/controller', 'execution_policy': 'trusted-local.v1'})
        self.assertEqual(worker_configuration('copilot'), {})
        for prefix in ('projects/', 'foreign/'):
            with self.subTest(prefix=prefix), self.assertRaises(AssertionError):
                native_file_check('qwen-code', manifest)(qwen_archive(session, rows, prefix=prefix), session, {'operation': 'audit', 'policy': 'policy-unit'})

    def test_graph_identity_and_complete_terminal_fail_closed(self):
        session, original, _ = qwen_fixture(rounds=2)
        for failure in ('foreign session', 'foreign parent', 'duplicate id', 'duplicate prompt', 'changed cwd', 'unknown control', 'missing final', 'pending call', 'extra final'):
            rows = copy.deepcopy(original)
            if failure == 'foreign session': rows[-1]['sessionId'] = str(uuid.UUID(int=999))
            elif failure == 'foreign parent': rows[-1]['parentUuid'] = str(uuid.UUID(int=999))
            elif failure == 'duplicate id': rows[-1]['uuid'] = rows[0]['uuid']
            elif failure == 'duplicate prompt': [r for r in rows if r['type'] == 'user'][-1]['promptId'] = next(r for r in rows if r['type'] == 'user')['promptId']
            elif failure == 'changed cwd': rows[-1]['cwd'] = '/synthetic/foreign'
            elif failure == 'unknown control': rows[-1]['$set'] = {'message': 'forged'}
            elif failure in ('missing final', 'pending call'): rows = rows[:-1] if failure == 'missing final' else rows[:-2]
            else:
                row = copy.deepcopy(rows[-1]);row['uuid'] = str(uuid.UUID(int=999));row['parentUuid'] = rows[-1]['uuid'];rows.append(row)
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check('qwen-code')(qwen_archive(session, rows), session, {'operation': 'revise'})

    def test_native_tool_failure_and_coherent_model_output_cannot_hide_behind_done(self):
        session, original, _ = qwen_fixture()
        for failure in ('status', 'execution status', 'error', 'model output', 'coherent forged output', 'foreign call', 'foreign tool', 'wrong args'):
            rows = copy.deepcopy(original)
            receipt = next(r for r in rows if r['type'] == 'tool_result')
            response = receipt['message']['parts'][0]['functionResponse']
            if failure == 'status': receipt['toolCallResult']['status'] = 'error'
            elif failure == 'execution status': receipt['toolCallResult']['executionStatus'] = 'error'
            elif failure == 'error': receipt['toolCallResult']['error'] = 'synthetic failed'
            elif failure == 'model output': response['response']['output'] = 'forged'
            elif failure == 'coherent forged output': response['response']['output'] = receipt['toolCallResult']['resultDisplay'] = 'synthetic failed'
            elif failure == 'foreign call': response['id'] = 'foreign'
            elif failure == 'foreign tool': response['name'] = 'foreign'
            else: next(r for r in rows if r['type'] == 'assistant')['message']['parts'][0]['functionCall']['args']['operation'] = 'audit'
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check('qwen-code')(qwen_archive(session, rows), session, {'operation': 'produce'})

    def test_native_skill_current_body_args_and_private_extension_bind_to_original_pin(self):
        session, original, manifest = qwen_fixture(skill=True, rounds=2)
        for failure in ('coherent body', 'old current policy', 'foreign extension', 'wrong args footer', 'missing activation'):
            rows = copy.deepcopy(original)
            part = [r for r in rows if r['type'] == 'user'][-1]['message']['parts'][0]
            if failure == 'coherent body': part['text'] = part['text'].replace('immutable', 'forged')
            elif failure == 'old current policy': part['text'] = part['text'].replace('policy-unit', 'policy-old')
            elif failure == 'foreign extension': part['text'] = part['text'].replace('/agentmoor-pins/', '/foreign/')
            elif failure == 'wrong args footer': part['text'] = part['text'].replace('<skill-args>operation=revise', '<skill-args>operation=produce')
            else: part['text'] = 'operation=revise\n\n'
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check('qwen-code', manifest)(qwen_archive(session, rows), session, {'operation': 'revise', 'policy': 'policy-unit'})

    def test_original_raw_prefix_cannot_be_coherently_rewritten(self):
        session, first, _ = qwen_fixture()
        _, second, _ = qwen_fixture(rounds=2)
        checker = native_file_check('qwen-code')
        checker(qwen_archive(session, first), session, {'operation': 'produce'})
        checker(qwen_archive(session, second), session, {'operation': 'revise'})
        checker(qwen_archive(session, first), session, {'operation': 'produce'})
        changed = copy.deepcopy(second)
        next(r for r in changed if r['type'] == 'user')['message']['parts'][0]['text'] = 'coherently rewritten original question\n\n'
        with self.assertRaises(AssertionError): checker(qwen_archive(session, changed), session, {'operation': 'revise'})

    def test_text_rejects_tools_and_archive_duplicate_or_unbounded_members(self):
        session, rows, _ = qwen_fixture(text=True)
        native_text_check('qwen-code', qwen_archive(session, rows), session)
        for extra in ({'index.json': b'{}'}, {'foreign/chats/other.jsonl': b'{}\n'}):
            with self.assertRaises(AssertionError): native_text_check('qwen-code', qwen_archive(session, rows, extra=extra), session)
        directories = tuple('-synthetic-controller' + '/x' * n for n in range(1, 9))
        with self.assertRaises(AssertionError): native_text_check('qwen-code', qwen_archive(session, rows, directories=directories), session)
        wire = b''.join((json.dumps(row) + '\n').encode() for row in rows)
        for raw in (wire[:-1], wire.replace(b'"enabled": false', b'"enabled": false, "enabled": false'), wire.replace(b'"enabled": false', b'"enabled": 1e309')):
            with self.assertRaises(AssertionError): native_text_check('qwen-code', qwen_archive(session, rows, wire=raw), session)
        _, file_rows, _ = qwen_fixture()
        with self.assertRaises(AssertionError): native_text_check('qwen-code', qwen_archive(session, file_rows), session)

    def test_counter_has_exact_task_prefix_and_output_mode(self):
        runtime = ISOLATED['qwen-code']
        self.assertTrue(is_native_task(runtime, ['--auth-type', 'openai', '--output-format', 'stream-json', '--resume', 'selected']))
        for args in (['--version'], ['--auth-type', 'openai', '--list-sessions'], ['--output-format', 'stream-json'], ['--auth-type', 'openai', '--output-format', 'text'], ['--auth-type', 'openai', '--output-format', 'stream-json', '--version'], ['--auth-type', 'openai', '--output-format', 'stream-json', 'sessions', 'list']):
            self.assertFalse(is_native_task(runtime, args))

    def test_native_project_slug_matches_js_utf16_code_units(self):
        from qwen_journal import project_slug
        self.assertEqual(project_slug('/control/报告/😀'), '-control------')
        self.assertEqual(project_slug('/a-Z_0'), '-a-Z-0')
        session, rows, _ = qwen_fixture(text=True)
        for row in rows: row['cwd'] = '/synthetic/😀'
        # The single file must use native JS slug (two '-' for the astral rune).
        with self.assertRaises(AssertionError): native_text_check('qwen-code', qwen_archive(session, rows), session)
        raw = b''.join((json.dumps(row) + '\n').encode() for row in rows)
        output = io.BytesIO()
        with tarfile.open(fileobj=output, mode='w') as tar:
            item = tarfile.TarInfo(project_slug(rows[0]['cwd']) + '/chats/' + session + '.jsonl')
            item.size = len(raw);tar.addfile(item, io.BytesIO(raw))
        native_text_check('qwen-code', output.getvalue(), session)

    def test_stdout_current_content_and_native_receipt_are_independently_required(self):
        from qwen_journal import journal, check_stdout
        session, rows, _ = qwen_fixture()
        proof = journal(rows, session, 'file')
        common = {'session_id': session, 'parent_tool_use_id': None}
        stdout = [{**common, 'type': 'system', 'subtype': 'init', 'qwen_code_version': '0.29.0', 'model': proof['model'],
                   'cwd': proof['cwd'], 'permission_mode': 'default', 'tools': ['mcp__report__render'], 'mcp_servers': [{'name': 'report', 'status': 'connected'}]}]
        call = proof['turn']['calls'][0]
        stdout.extend([{**common, 'type': 'assistant', 'message': {'role': 'assistant', 'model': proof['model'], 'content': [
            {'type': 'tool_use', 'id': call['id'], 'name': call['name'], 'input': call['args']}]}},
            {**common, 'type': 'user', 'message': {'role': 'user', 'content': [
                {'type': 'tool_result', 'tool_use_id': call['id'], 'is_error': False, 'content': 'written'}]}},
            {**common, 'type': 'assistant', 'message': {'role': 'assistant', 'model': proof['model'], 'content': [{'type': 'text', 'text': 'done'}]}},
            {**common, 'type': 'result', 'subtype': 'success', 'is_error': False, 'permission_denials': [], 'result': 'done'}])
        for index, row in enumerate(stdout): row['uuid'] = str(uuid.UUID(int=500 + index))
        encoded = lambda values: b''.join((json.dumps(row) + '\n').encode() for row in values)
        check_stdout(encoded(stdout), proof, session)  # stdout UUIDs differ from durable UUIDs.
        for failure in ('missing receipt', 'error receipt', 'coherent result only', 'foreign session', 'duplicate uuid', 'partial stdout'):
            changed = copy.deepcopy(stdout)
            if failure == 'missing receipt': changed.pop(2)
            elif failure == 'error receipt': changed[2]['message']['content'][0]['is_error'] = True
            elif failure == 'coherent result only': changed[2]['message']['content'][0]['content'] = 'forged'
            elif failure == 'foreign session': changed[1]['session_id'] = str(uuid.UUID(int=999))
            elif failure == 'duplicate uuid': changed[-1]['uuid'] = changed[0]['uuid']
            wire = encoded(changed)
            if failure == 'partial stdout': wire = wire[:-1]
            with self.subTest(failure=failure), self.assertRaises(AssertionError): check_stdout(wire, proof, session)

    def test_native_profile_and_safe_context_metadata_remain_bounded(self):
        session, original, _ = qwen_fixture()
        for failure in ('approval mode', 'context bool', 'context huge', 'usage arithmetic', 'usage thinking'):
            rows = copy.deepcopy(original)
            assistant = next(r for r in rows if r['type'] == 'assistant')
            if failure == 'approval mode': next(r for r in rows if r['type'] == 'user')['executionContext']['approvalMode'] = 'auto'
            elif failure == 'context bool': assistant['contextWindowSize'] = True
            elif failure == 'context huge': assistant['contextWindowSize'] = 10000001
            else:
                assistant['usageMetadata'] = {'promptTokenCount': 10, 'candidatesTokenCount': 3, 'totalTokenCount': 13, 'thoughtsTokenCount': 0}
                if failure == 'usage arithmetic': assistant['usageMetadata']['totalTokenCount'] = 14
                else: assistant['usageMetadata']['thoughtsTokenCount'] = 1
            with self.subTest(failure=failure), self.assertRaises(AssertionError):
                native_file_check('qwen-code')(qwen_archive(session, rows), session, {'operation': 'produce'})
