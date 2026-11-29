"""Maintainer-only Responses fixture for the public first-task guide.

Every answer is derived from this request's native conversation. There is no
business state, host workspace access, tool call, or real provider key.
"""
import argparse
import csv
from dataclasses import dataclass
import hashlib
import hmac
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import os
import re
import signal
import ssl
import stat
import time
import uuid
import xml.etree.ElementTree as ET


INSTRUCTION = "Total amount_cents by region. Return the totals and briefly explain your calculation."
QUESTIONS = ["Explain how you calculated east, using the original input.",
             "What are the original east and west totals together? Use the original conversation."]
MAX_REQUEST = 2 << 20


def unique_object(pairs):
    result = {}
    for name, value in pairs:
        if name in result:
            raise ValueError("duplicate member")
        result[name] = value
    return result


def native_context(text):
    if not text.startswith("<environment_context>"):
        return False
    root = ET.fromstring(text)
    if root.tag != "environment_context" or root.attrib or (root.text or "").strip():
        raise ValueError("invalid native context")
    allowed = {"cwd", "shell", "current_date", "timezone", "filesystem"}
    if any(child.tag not in allowed or (child.tail or "").strip() for child in root):
        raise ValueError("unknown native context field")
    return True


def message_text(message):
    content = message.get("content")
    if isinstance(content, str):
        return content
    if not isinstance(content, list) or not content:
        raise ValueError("missing message content")
    parts = []
    for part in content:
        if not isinstance(part, dict) or part.get("type") not in ("input_text", "output_text") or not isinstance(part.get("text"), str):
            raise ValueError("not a text message")
        parts.append(part["text"])
    return "".join(parts)


def replies(original):
    if not isinstance(original, str) or len(original) > 65536:
        raise ValueError("invalid original CSV")
    reader = csv.DictReader(io.StringIO(original))
    if reader.fieldnames != ["region", "amount_cents"]:
        raise ValueError("unexpected CSV header")
    amounts = {"east": [], "west": []}
    for index, row in enumerate(reader):
        if index >= 64 or set(row) != {"region", "amount_cents"} or row["region"] not in amounts or not isinstance(row["amount_cents"], str) or not re.fullmatch(r"-?[0-9]{1,9}", row["amount_cents"]):
            raise ValueError("invalid CSV row")
        amounts[row["region"]].append(int(row["amount_cents"]))
    if not all(amounts.values()):
        raise ValueError("CSV must contain both regions")
    totals = {name: sum(values) for name, values in amounts.items()}
    formula = " + ".join(f"({value})" if value < 0 else str(value) for value in amounts["east"])
    return [f"east={totals['east']}; west={totals['west']}. east: {formula} = {totals['east']}; west: "
            + " + ".join(f"({value})" if value < 0 else str(value) for value in amounts["west"])
            + f" = {totals['west']}.",
            f"east: {formula} = {totals['east']}.",
            f"east + west: {totals['east']} + {totals['west']} = {sum(totals.values())}."]


@dataclass(frozen=True)
class Answer:
    round: int
    text: str
    csv_sha256: str
    prior_answers: int


def answer_for(body):
    if not isinstance(body, dict) or not isinstance(body.get("input"), list) or "previous_response_id" in body:
        raise ValueError("full native history required")
    original, expected = None, None
    round_number, waiting_for_answer = 0, False
    for message in body["input"]:
        if not isinstance(message, dict) or message.get("type", "message") != "message":
            raise ValueError("only native text messages are accepted")
        role = message.get("role")
        if role in ("system", "developer"):
            continue
        text = message_text(message)
        if role == "assistant":
            if not waiting_for_answer or text != expected[round_number - 1]:
                raise ValueError("original assistant answer missing or changed")
            waiting_for_answer = False
            continue
        if role != "user":
            raise ValueError("unknown role")
        if native_context(text):
            continue
        if waiting_for_answer:
            raise ValueError("prior assistant answer missing")
        if round_number == 0:
            spec = json.loads(text, object_pairs_hook=unique_object)
            if not isinstance(spec, dict) or set(spec) != {"instruction", "input"} or spec["instruction"] != INSTRUCTION:
                raise ValueError("unknown initial task")
            original = spec["input"]
            expected = replies(original)
        elif round_number > len(QUESTIONS) or text != QUESTIONS[round_number - 1]:
            raise ValueError("unknown or out-of-order follow-up")
        round_number += 1
        waiting_for_answer = True
    if not waiting_for_answer or round_number not in (1, 2, 3):
        raise ValueError("missing current task message")
    return Answer(round_number, expected[round_number - 1], hashlib.sha256(original.encode()).hexdigest(), round_number - 1)


def shared_key(path):
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NONBLOCK), "rb") as source:
        if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
            raise ValueError("fixture key must be a regular file")
        raw = source.read(4097)
    data = raw.strip()
    if not data or len(raw) > 4096 or any(value < 33 or value > 126 for value in data):
        raise ValueError("invalid fixture key")
    return data.decode("ascii")


class FirstTaskModel(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def reject(self, status):
        data = b"first-task synthetic model rejected request\n"
        self.send_response(status)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.reject(404)

    def do_POST(self):
        if self.path != "/v1/responses":
            return self.reject(404)
        authorization = self.headers.get_all("Authorization", [])
        if len(authorization) != 1 or not hmac.compare_digest(authorization[0].encode(), ("Bearer " + self.server.upstream_key).encode()):
            return self.reject(401)
        lengths = self.headers.get_all("Content-Length", [])
        if len(lengths) != 1 or self.headers.get("Transfer-Encoding") or self.headers.get("Content-Encoding"):
            return self.reject(400)
        try:
            size = int(lengths[0])
            if not 0 < size <= MAX_REQUEST:
                return self.reject(413)
            raw = self.rfile.read(size)
            body = json.loads(raw, object_pairs_hook=unique_object)
            if len(raw) != size or not isinstance(body, dict) or body.get("stream") is not True or body.get("model") != self.server.model:
                raise ValueError("wrong fixture envelope")
            answer = answer_for(body)
        except (ValueError, TypeError, AttributeError, ET.ParseError):
            return self.reject(400)
        print("FIRST_TASK_MODEL " + json.dumps({"round": answer.round, "csv_sha256": answer.csv_sha256,
              "answer_sha256": hashlib.sha256(answer.text.encode()).hexdigest(),
              "prior_answers_verified": answer.prior_answers}), flush=True)
        ident = uuid.uuid4().hex
        item = {"id": "msg_" + ident, "type": "message", "role": "assistant", "status": "completed",
                "content": [{"type": "output_text", "text": answer.text, "annotations": []}]}
        response = {"id": "resp_" + ident, "object": "response", "created_at": 1, "status": "completed",
                    "model": self.server.model, "output": [item],
                    "usage": {"input_tokens": 100, "output_tokens": 50, "total_tokens": 150}}
        events = [("response.created", {"response": {**response, "status": "in_progress", "output": []}}),
                  ("response.output_item.added", {"output_index": 0, "item": {**item, "status": "in_progress", "content": []}}),
                  ("response.output_text.delta", {"output_index": 0, "content_index": 0, "item_id": item["id"], "delta": answer.text}),
                  ("response.output_item.done", {"output_index": 0, "item": item}),
                  ("response.completed", {"response": response})]
        chunks = [("event: " + name + "\ndata: " + json.dumps({"type": name, "sequence_number": index, **value}) + "\n\n").encode()
                  for index, (name, value) in enumerate(events)]
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(sum(map(len, chunks))))
        self.end_headers()
        self.wfile.write(chunks[0])
        self.wfile.flush()
        # Keep the real native process alive for trusted CRI/Sentry observers
        # after promptly sending headers and a valid native SSE created event.
        # Delaying headers would exceed the unchanged gateway's five-second
        # header deadline instead of modelling an active response stream.
        time.sleep(self.server.response_delay)
        self.wfile.write(b"".join(chunks[1:]))


def make_server(address, key, model="synthetic-first-task", response_delay=0):
    if not isinstance(key, str) or not key or not 0 <= response_delay <= 10:
        raise ValueError("invalid fixture server configuration")
    server = ThreadingHTTPServer(address, FirstTaskModel)
    server.daemon_threads = True
    server.upstream_key, server.model, server.response_delay = key, model, response_delay
    return server


def serve_until_stopped(server):
    # The trusted fixture runs as container PID 1. Give Kubernetes SIGTERM an
    # explicit handler so deletion closes the listener without waiting for the
    # container's grace period and subsequent SIGKILL.
    def stop(*_):
        raise SystemExit(0)
    signal.signal(signal.SIGTERM, stop)
    server.serve_forever()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=8443)
    parser.add_argument("--key-file", required=True)
    parser.add_argument("--tls-cert", required=True)
    parser.add_argument("--tls-key", required=True)
    parser.add_argument("--model", default="synthetic-first-task")
    parser.add_argument("--response-delay", type=float, default=0)
    options = parser.parse_args()
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.minimum_version = ssl.TLSVersion.TLSv1_2
    context.set_alpn_protocols(["http/1.1"])
    context.load_cert_chain(options.tls_cert, options.tls_key)
    with make_server((options.host, options.port), shared_key(options.key_file), options.model, options.response_delay) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        serve_until_stopped(server)


if __name__ == "__main__":
    main()
