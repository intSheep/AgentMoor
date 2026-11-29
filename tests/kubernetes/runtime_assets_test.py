import copy
import io
import json
from pathlib import Path
import tarfile
import unittest
import uuid

from runtimes import native_text_check, native_file_check, is_native_task, ISOLATED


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
