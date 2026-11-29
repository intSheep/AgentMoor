import copy
import io
import json
from pathlib import Path
import tarfile
import unittest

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


class NativeAssets(unittest.TestCase):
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
