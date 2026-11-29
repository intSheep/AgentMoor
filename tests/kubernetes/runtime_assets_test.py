import copy
import io
import json
from pathlib import Path
import tarfile
import unittest

from runtimes import native_text_check, native_file_check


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
