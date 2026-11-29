"""Local HTTP fixture checks only; no native CLI, Worker, or Kubernetes."""
import ast
import http.client
import json
from pathlib import Path
import selectors
import socket
import subprocess
import sys
import threading
import unittest

from first_task_model import INSTRUCTION, QUESTIONS, MAX_REQUEST, make_server


CSV = "region,amount_cents\neast,105\nwest,31\neast,-7\n"
EXPECTED = ["east=98; west=31. east: 105 + (-7) = 98; west: 31 = 31.",
            "east: 105 + (-7) = 98.", "east + west: 98 + 31 = 129."]
KEY = "synthetic-first-task-upstream-key"
CONTEXT = "<environment_context><cwd>/no/host/workspace/is/read</cwd><shell>bash</shell></environment_context>"


def message(role, text):
    return {"type": "message", "role": role,
            "content": [{"type": "output_text" if role == "assistant" else "input_text", "text": text}]}


def body(history=None):
    if history is None:
        history = [message("user", CONTEXT), message("user", json.dumps({"instruction": INSTRUCTION, "input": CSV}))]
    return {"model": "synthetic-first-task", "stream": True, "input": history, "tools": []}


class FirstTaskModelTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = make_server(("127.0.0.1", 0), KEY)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join(timeout=2)

    def request(self, value, token=KEY, path="/v1/responses", raw=None, headers=None):
        connection = http.client.HTTPConnection("127.0.0.1", self.server.server_port, timeout=5)
        try:
            data = json.dumps(value).encode() if raw is None else raw
            request_headers = {"Authorization": "Bearer " + token, "Content-Type": "application/json"}
            request_headers.update(headers or {})
            connection.request("POST", path, data, request_headers)
            response = connection.getresponse()
            return response.status, response.read()
        finally:
            connection.close()

    def answer(self, value):
        status, raw = self.request(value)
        self.assertEqual(status, 200, raw)
        events = [json.loads(line[6:]) for line in raw.decode().splitlines() if line.startswith("data: ")]
        self.assertEqual([event["type"] for event in events], ["response.created", "response.output_item.added",
                         "response.output_text.delta", "response.output_item.done", "response.completed"])
        self.assertEqual([event["sequence_number"] for event in events], list(range(5)))
        completed = events[-1]["response"]
        self.assertEqual(completed["status"], "completed")
        self.assertEqual(len(completed["output"]), 1)
        self.assertEqual(completed["output"][0]["type"], "message")
        answer = completed["output"][0]["content"][0]["text"]
        self.assertEqual(events[2]["delta"], answer)
        return answer

    def test_fixture_matches_exact_public_client_questions(self):
        source = Path(__file__).resolve().parents[2] / "examples/first-task/client.py"
        function = next(node for node in ast.parse(source.read_text()).body if isinstance(node, ast.FunctionDef) and node.name == "run")
        values = {node.targets[0].id: ast.literal_eval(node.value) for node in function.body
                  if isinstance(node, ast.Assign) and isinstance(node.targets[0], ast.Name) and node.targets[0].id in ("spec", "questions")}
        self.assertEqual(values["spec"]["instruction"], INSTRUCTION)
        self.assertEqual(values["spec"]["input"], CSV)
        self.assertEqual(values["questions"], QUESTIONS)

    def test_three_rounds_require_each_restored_native_answer(self):
        value = body()
        for index in range(3):
            answer = self.answer(value)
            self.assertEqual(answer, EXPECTED[index])
            value["input"].append(message("assistant", answer))
            if index < 2:
                value["input"].append(message("user", CONTEXT))
                value["input"].append(message("user", QUESTIONS[index]))

    def test_delayed_native_stream_sends_headers_and_created_before_wait(self):
        # Match the real fixture's 8s observation window and the production
        # gateway's unchanged 5s response-header deadline.
        server = make_server(("127.0.0.1", 0), KEY, response_delay=8)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        connection = http.client.HTTPConnection("127.0.0.1", server.server_port, timeout=5)
        try:
            connection.request("POST", "/v1/responses", json.dumps(body()),
                               {"Authorization": "Bearer " + KEY, "Content-Type": "application/json"})
            transport = connection.sock
            response = connection.getresponse()
            self.assertEqual(response.status, 200)
            self.assertEqual(response.readline(), b"event: response.created\n")
            first = response.readline()
            self.assertEqual(json.loads(first[6:])["type"], "response.created")
            transport.settimeout(10)
            rest = response.read()
            events = [json.loads(line[6:]) for line in rest.decode().splitlines() if line.startswith("data: ")]
            self.assertEqual(events[-1]["type"], "response.completed")
            self.assertEqual(events[-1]["response"]["output"][0]["content"][0]["text"], EXPECTED[0])
        finally:
            connection.close()
            server.shutdown()
            server.server_close()
            thread.join(timeout=2)

    def test_fixture_process_exits_cleanly_on_kubernetes_sigterm(self):
        program = """from first_task_model import make_server,serve_until_stopped
with make_server(('127.0.0.1',0),'synthetic-signal-test-key') as server:
 server.service_actions=lambda: print(server.server_port,flush=True)
 serve_until_stopped(server)
"""
        child = subprocess.Popen([sys.executable, "-c", program], cwd=Path(__file__).parent,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(child.stdout, selectors.EVENT_READ)
                self.assertTrue(selector.select(timeout=5), "fixture did not start")
                port = int(child.stdout.readline())
            with socket.create_connection(("127.0.0.1", port), timeout=1):
                pass
            child.terminate()
            _, error = child.communicate(timeout=3)
            self.assertEqual(child.returncode, 0, error)
            self.assertNotIn("Traceback", error)
            with self.assertRaises(ConnectionRefusedError):
                socket.create_connection(("127.0.0.1", port), timeout=1)
        finally:
            if child.poll() is None:
                child.kill()
            child.communicate(timeout=3)

    def test_rejects_missing_history_unknown_question_and_repeated_totals(self):
        original = body()["input"]
        cases = [
            [message("user", QUESTIONS[0])],
            original + [message("user", QUESTIONS[0])],
            original + [message("assistant", EXPECTED[0]), message("user", QUESTIONS[1])],
            original + [message("assistant", EXPECTED[0]), message("user", "Repeat the totals from the original CSV.")],
            original + [message("assistant", EXPECTED[0]), message("user", QUESTIONS[0]),
                        message("assistant", EXPECTED[0]), message("user", QUESTIONS[1])],
            [message("user", json.dumps({"instruction": "Group region,amount_cents CSV by region and sum integer cents. Return JSON.", "input": CSV}))],
            original + [message("assistant", EXPECTED[0])],
        ]
        for history in cases:
            with self.subTest(history=history):
                self.assertEqual(self.request(body(history))[0], 400)

    def test_current_wire_csv_is_recomputed_without_cross_request_state(self):
        changed = body()
        changed["input"][1] = message("user", json.dumps({"instruction": INSTRUCTION, "input": CSV.replace("east,105", "east,106")}))
        first = self.answer(changed)
        self.assertEqual(first, "east=99; west=31. east: 106 + (-7) = 99; west: 31 = 31.")
        changed["input"] += [message("assistant", first), message("user", QUESTIONS[0])]
        self.assertEqual(self.answer(changed), "east: 106 + (-7) = 99.")
        self.assertEqual(self.answer(body()), EXPECTED[0])
        changed["input"][2] = message("assistant", EXPECTED[0])
        self.assertEqual(self.request(changed)[0], 400)

    def test_original_csv_cannot_come_from_nonuser_context_or_a_tool(self):
        original = body()["input"][1]["content"][0]["text"]
        for role in ("assistant", "system", "developer"):
            with self.subTest(role=role):
                self.assertEqual(self.request(body([message(role, original), message("user", QUESTIONS[0])]))[0], 400)
        value = body()
        value["input"].append({"type": "function_call_output", "call_id": "fake", "output": original})
        self.assertEqual(self.request(value)[0], 400)

    def test_rejects_unknown_native_context_and_invalid_csv(self):
        value = body()
        value["input"][0] = message("user", "<environment_context><question>pretend task</question></environment_context>")
        self.assertEqual(self.request(value)[0], 400)
        for csv in ("region,amount_cents\neast,not-an-integer\nwest,31\n", "region,amount_cents\neast,1\n", CSV + "other,1\n"):
            value = body([message("user", json.dumps({"instruction": INSTRUCTION, "input": csv}))])
            self.assertEqual(self.request(value)[0], 400)

    def test_http_auth_path_bounds_and_complete_native_wire(self):
        self.assertEqual(self.request(body(), token="wrong-key")[0], 401)
        self.assertEqual(self.request(body(), path="/v1/chat/completions")[0], 404)
        for field, wrong in (("stream", False), ("model", "another-model"), ("previous_response_id", "resp_hidden")):
            value = dict(body(), **{field: wrong})
            self.assertEqual(self.request(value)[0], 400)
        self.assertEqual(self.request({}, raw=b'{"model":"a","model":"b"}')[0], 400)
        self.assertEqual(self.request(body(), headers={"Content-Encoding": "gzip"})[0], 400)
        self.assertEqual(self.request(body(), headers={"Content-Length": str(MAX_REQUEST + 1)})[0], 413)


if __name__ == "__main__":
    unittest.main()
