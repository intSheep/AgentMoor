#!/usr/bin/env python3
"""Submit one text task, download it, then continue twice through public HTTP."""

import argparse
import hashlib
import ipaddress
import json
import math
from pathlib import Path
import re
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid


MAX_JSON = 1 << 20
MAX_ARTIFACT = 8 << 20
COMPONENT = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}\Z")


class ClientError(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, fp, code, message, headers, newurl):
        raise ClientError("HTTP redirect refused")


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ClientError("duplicate JSON member")
        result[key] = value
    return result


class Client:
    def __init__(self, endpoint, token, ca=None):
        url = urllib.parse.urlsplit(endpoint)
        try:
            loopback = ipaddress.ip_address(url.hostname or "").is_loopback
        except ValueError:
            loopback = url.hostname == "localhost"
        if (not url.hostname or url.username is not None or url.password is not None
                or url.path not in ("", "/") or url.query or url.fragment
                or (url.scheme != "https" and not (url.scheme == "http" and loopback))):
            raise ClientError("use an HTTPS endpoint without a path; HTTP is only for loopback tests")
        if not token or any(character.isspace() for character in token):
            raise ClientError("missing or malformed submit credential")
        self.endpoint = endpoint.rstrip("/")
        self.token = token
        context = ssl.create_default_context(cafile=ca)
        self.http = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), NoRedirect(),
            urllib.request.HTTPSHandler(context=context))

    def request(self, method, path, value=None, limit=MAX_JSON):
        if not path.startswith("/") or path.startswith("//"):
            raise ClientError("invalid API path")
        data = None if value is None else json.dumps(value).encode()
        request = urllib.request.Request(self.endpoint + path, data=data, method=method,
                                         headers={"Authorization": "Bearer " + self.token,
                                                  "Content-Type": "application/json"})
        try:
            with self.http.open(request, timeout=30) as response:
                data = response.read(limit + 1)
        except urllib.error.HTTPError as error:
            # Do not log credentials, server bodies, or attempt to interpret all
            # 409s as a retryable checkpoint response.
            status = error.code
            error.close()
            raise ClientError(f"{method} {path.split('?')[0]}: HTTP {status}") from None
        if len(data) > limit:
            raise ClientError("response exceeds example download limit")
        return data

    def json(self, method, path, value=None):
        try:
            value = json.loads(self.request(method, path, value), object_pairs_hook=unique_object)
        except (ValueError, UnicodeError):
            raise ClientError("invalid JSON response") from None
        if not isinstance(value, dict):
            raise ClientError("expected a JSON object")
        return value

    def wait(self, route, timeout, interval):
        deadline = time.monotonic() + timeout
        while True:
            record = self.json("GET", route)
            state = record.get("state")
            if state == "succeeded":
                return record
            if state in ("failed", "cancelled", "interrupted"):
                raise ClientError(f"task ended as {state}; inspect its record and operator logs")
            if state not in ("queued", "running", "cancelling"):
                raise ClientError("unknown task state")
            if time.monotonic() >= deadline:
                raise ClientError("poll deadline reached; the server task was not automatically cancelled")
            time.sleep(min(interval, max(0, deadline - time.monotonic())))

    def download(self, record, turn):
        artifact_id = ("turns/" + turn + "/" if turn else "") + "out/reply.txt"
        refs = [ref for ref in record.get("assets", [])
                if ref.get("kind") == "artifact" and ref.get("id") == artifact_id]
        if len(refs) != 1:
            raise ClientError("missing or duplicate reply artifact")
        ref = refs[0]
        version, digest = ref.get("version"), ref.get("sha256")
        if type(version) is not int or version <= 0 or not isinstance(digest, str) or not re.fullmatch(r"[a-f0-9]{64}", digest):
            raise ClientError("invalid artifact revision")
        path = "/v1/content?" + urllib.parse.urlencode(
            {"id": artifact_id, "kind": "artifact", "version": version})
        if ref.get("content_path") != path:
            raise ClientError("artifact content path does not match its fixed revision")
        data = self.request("GET", path, limit=MAX_ARTIFACT)
        if hashlib.sha256(data).hexdigest() != digest:
            raise ClientError("artifact SHA-256 mismatch")
        return ref, data


def run(args):
    if not COMPONENT.fullmatch(args.task):
        raise ClientError("invalid task ID")
    if not all(math.isfinite(value) and value > 0 for value in (args.timeout, args.interval)):
        raise ClientError("timeout and interval must be positive")
    token = Path(args.token_file).read_text().strip()
    client = Client(args.endpoint, token, args.ca)
    output = Path(args.output_dir)
    output.mkdir(mode=0o700)  # A fresh directory also protects earlier receipts.
    route = "/v1/tasks/" + args.task
    spec = {"mode": "text-turn.v1", "instruction": "Total amount_cents by region. Return the totals and briefly explain your calculation.",
            "input": "region,amount_cents\neast,105\nwest,31\neast,-7\n", "output": "reply.txt"}
    questions = ["Explain how you calculated east, using the original input.",
                 "What are the original east and west totals together? Use the original conversation."]
    turns = [{"id": str(uuid.uuid4()), "message": question} for question in questions]
    # Keep exact requests and IDs before sending; a transport error must not
    # silently allocate another turn or change an immutable task's spec.
    (output / "requests.json").write_text(json.dumps({"task": args.task, "spec": spec, "turns": turns}, indent=2) + "\n")
    client.json("PUT", route, spec)
    receipts, session = [], None
    for index, turn in enumerate([None] + turns):
        turn_id = "" if turn is None else turn["id"]
        turn_route = route if turn is None else route + "/turns/" + turn_id
        if turn is not None:
            client.json("PUT", turn_route, {"session_id": session, "message": turn["message"]})
        record = client.wait(turn_route, args.timeout, args.interval)
        checkpoint = client.json("GET", route + "/checkpoint")
        current = checkpoint.get("session_id")
        if not isinstance(current, str) or not current or (session is not None and current != session):
            raise ClientError("native session ID missing or changed")
        if turn is not None and record.get("parent", {}).get("session_id") != session:
            raise ClientError("follow-up parent session does not match")
        for kind in ("session", "workspace"):
            expected_id = ("turns/" + turn_id + "/" if turn_id else "") + (current if kind == "session" else "root")
            ref = checkpoint.get(kind)
            if not isinstance(ref, dict) or ref.get("kind") != kind or ref.get("id") != expected_id or ref not in record.get("assets", []):
                raise ClientError("checkpoint does not match this successful round")
        session = current
        ref, data = client.download(record, turn_id)
        name = f"{index + 1:02d}-reply.txt"
        (output / name).write_bytes(data)
        receipts.append({"turn_id": turn_id, "session_id": session, "artifact": ref,
                         "checkpoint": checkpoint, "file": name})
        (output / "receipts.json").write_text(json.dumps(receipts, indent=2) + "\n")
        print(f"round {index + 1}: succeeded; {name}; session {session}", flush=True)
    print("Downloaded three checksum-verified replies. Check their answers before using them.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--endpoint", required=True)
    parser.add_argument("--token-file", required=True)
    parser.add_argument("--ca", help="public platform CA PEM; default is system trust")
    parser.add_argument("--task", default="report-job")
    parser.add_argument("--output-dir", required=True, help="must not exist")
    parser.add_argument("--timeout", type=float, default=900, help="seconds per round")
    parser.add_argument("--interval", type=float, default=1, help="seconds between polls")
    args = parser.parse_args()
    try:
        run(args)
    except (ClientError, OSError, urllib.error.URLError) as error:
        # URLError can contain a URL from a lower layer. The endpoint has been
        # validated, but keep transport failures generic anyway.
        message = "transport failed; inspect saved request IDs before retrying" if isinstance(error, urllib.error.URLError) else str(error)
        print("first-task: " + message, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
