import copy
import io
import json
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


class NativeAssets(unittest.TestCase):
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
