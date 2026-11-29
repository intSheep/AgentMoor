"""Independent public-client recovery over real loopback TLS; data only.

The server publishes synthetic bytes in memory. unique_accepts counts logical
HTTP task/UUID acceptance, never a real Worker, Agent, model or sandbox run.
No downloaded archive or customer project is executed by these tests.
"""
import copy
from contextlib import contextmanager
import fcntl
import hashlib
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import os
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import unittest
import urllib.parse
import uuid


ROOT = Path(__file__).resolve().parents[1]
CLIENTS = {
    "text": ROOT / "examples/first-task/client.py",
    "code": ROOT / "examples/code-task/client.py",
}


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def encoded(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def data_tar(files):
    """Only inert bytes; the clients may unpack fixed slots, never execute."""
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w", format=tarfile.USTAR_FORMAT) as archive:
        for name, raw in sorted(files.items()):
            entry = tarfile.TarInfo(name)
            entry.size, entry.mode, entry.mtime = len(raw), 0o600, 0
            archive.addfile(entry, io.BytesIO(raw))
    return output.getvalue()


class SyntheticAPI:
    def __init__(self, kind):
        self.kind = kind
        self.task = "report-job" if kind == "text" else "code-job"
        self.scope = {"tenant": "synthetic", "project": kind,
                      "runtime": self.task, "adapter": "codex"}
        self.session = str(uuid.uuid4())
        self.submit_token = "synthetic-submit-" + uuid.uuid4().hex
        self.upload_token = "synthetic-upload-" + uuid.uuid4().hex
        self.lock = threading.RLock()
        self.calls, self.puts, self.records, self.checkpoints = [], {}, {}, {}
        self.blobs, self.uploads = {}, {}
        self.unique_accepts = 0
        self.latest = None
        self.drop_round = None
        self.drop_before_round = None
        self.drop_upload = None
        self.dropped = False
        self.terminal = "succeeded"
        self.deny_task_get = None
        self.redirect = None
        self.redirect_hits = 0
        self.mutate_record = None
        self.mutate_checkpoint = None
        self.corrupt_download = False
        self.errors = []

    def ref(self, kind, key, raw):
        path = "/v1/content?" + urllib.parse.urlencode(
            {"id": key, "kind": kind, "version": 1})
        self.blobs[path] = raw
        return {"kind": kind, "id": key, "version": 1,
                "sha256": digest(raw), "content_path": path}

    def accepted(self, route, body, raw):
        if route in self.records:
            if self.puts[route] != raw:
                return 409, None, False
            return 200, self.records[route], False
        turn = route.rsplit("/", 1)[-1] if "/turns/" in route else ""
        parent = copy.deepcopy(self.latest)
        if turn:
            if (body.get("session_id") != self.session
                    or body.get("expected_parent") != parent):
                return 409, None, False
            spec = {"instruction": body["message"], "input": "",
                    "output": "delivery.tar" if self.kind == "code" else "reply.txt"}
            if self.kind == "code":
                spec["mode"] = "code-turn.v1"
        else:
            if self.kind == "code" and not any(
                    row.get("ref") == body.get("initial_workspace")
                    for row in self.uploads.values() if row["committed"]):
                return 400, None, False
            spec = copy.deepcopy(body)
        index = self.unique_accepts
        self.unique_accepts += 1
        self.puts[route] = raw
        prefix = "turns/" + turn + "/" if turn else ""
        reply = ("synthetic answer " + str(index + 1) + "\n").encode()
        if self.kind == "text":
            artifact = self.ref("artifact", prefix + "out/reply.txt", reply)
        else:
            delivery = data_tar({"changes.patch": b"synthetic patch data, not applied\n",
                                 "tests.json": encoded({"scope": "synthetic HTTP data only"}),
                                 "tests.stdout": reply, "tests.stderr": b""})
            artifact = self.ref("artifact", prefix + "out/delivery.tar", delivery)
        workspace = self.ref("workspace", prefix + "root", data_tar(
            {"src/inert.txt": ("synthetic workspace " + str(index)).encode()}))
        session = self.ref("session", prefix + self.session, data_tar(
            {"inert-history.txt": ("synthetic persisted data " + str(index)).encode()}))
        cp = {"session_id": self.session, "session": session, "workspace": workspace}
        record = {"id": self.task, "state": self.terminal, "spec": spec}
        if turn:
            record.update(turn_id=turn, parent=parent)
        if self.terminal == "succeeded":
            record["assets"] = [artifact, workspace, session]
            self.latest = cp
            self.checkpoints[route] = cp
        else:
            record["error"] = "synthetic terminal result; no execution"
        self.records[route] = record
        return 200, record, self.drop_round == index and not self.dropped


class DataServer(ThreadingHTTPServer):
    daemon_threads = True

    def handle_error(self, request, client_address):
        self.api.errors.append("unexpected HTTP handler exception")


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def drop_response(self):
        self.server.api.dropped = True
        self.close_connection = True
        self.connection.shutdown(socket.SHUT_RDWR)
        self.connection.close()

    def send(self, status, value=None, raw=None, headers=None):
        payload = encoded(value) if raw is None else raw
        self.send_response(status)
        self.send_header("Content-Type", "application/json" if raw is None else "application/octet-stream")
        self.send_header("Content-Length", str(len(payload)))
        self.send_header("Connection", "close")
        for key, content in (headers or {}).items():
            self.send_header(key, content)
        self.end_headers()
        self.wfile.write(payload)
        self.close_connection = True

    def dispatch(self):
        api = self.server.api
        size = int(self.headers.get("Content-Length", "0"))
        if not 0 <= size <= 64 << 20:
            return self.send(400, {})
        raw = self.rfile.read(size)
        with api.lock:
            api.calls.append((self.command, self.path, raw))
            auth = self.headers.get_all("Authorization")
            if auth not in (["Bearer " + api.submit_token], ["Bearer " + api.upload_token]):
                return self.send(401, {})
            if self.path == "/v1/redirect-target":
                api.redirect_hits += 1
                return self.send(200, {"scope": api.scope, "read": True, "submit": True,
                                       "write": False, "execute": False, "expires": int(time.time()) + 3600})
            if api.redirect == "context" and self.path == "/v1/context":
                return self.send(302, {}, headers={"Location": self.server.endpoint + "/v1/redirect-target"})
            if self.command == "GET" and self.path == "/v1/context":
                return self.send(200, {"scope": api.scope, "read": True, "submit": True,
                                       "write": auth == ["Bearer " + api.upload_token],
                                       "execute": False, "expires": int(time.time()) + 3600})
            if self.command == "POST" and self.path == "/v1/changes":
                if auth != ["Bearer " + api.upload_token]:
                    return self.send(403, {})
                value = json.loads(raw)
                if not all(value.get(key) for key in ("name", "origin", "format", "sha256")):
                    return self.send(400, {})
                op = digest(raw)
                api.uploads.setdefault(op, {"metadata": value, "content": None, "committed": False})
                row = api.uploads[op]
                ticket = {"id": op, "upload": not row["committed"]}
                if row["committed"]:
                    ticket["version"] = 1
                if api.drop_upload == "begin" and not api.dropped:
                    return self.drop_response()
                return self.send(200, ticket)
            if self.path.startswith("/v1/changes/"):
                if auth != ["Bearer " + api.upload_token]:
                    return self.send(403, {})
                parts = self.path.split("/")
                if len(parts) != 5:
                    return self.send(404, {})
                op, operation = parts[3], parts[4]
                row = api.uploads[op]
                if self.command == "PUT" and operation == "content":
                    if digest(raw) != row["metadata"]["sha256"]:
                        return self.send(400, {})
                    row["content"] = raw
                    if api.drop_upload == "content" and not api.dropped:
                        return self.drop_response()
                    return self.send(200, {})
                if self.command == "POST" and operation == "commit":
                    if row["content"] is None:
                        return self.send(409, {})
                    row["committed"] = True
                    metadata = {k: v for k, v in row["metadata"].items() if k != "base_version"}
                    ref = api.ref("workspace", metadata["id"], row["content"])
                    row["ref"] = ref
                    if api.drop_upload == "commit" and not api.dropped:
                        return self.drop_response()
                    return self.send(200, {"id": op, "upload": False, "version": 1})
            route = "/v1/tasks/" + api.task
            if self.command == "GET" and self.path == route + "/checkpoint":
                if api.latest is None:
                    return self.send(409, {"error": "no successful checkpoint"})
                value = copy.deepcopy(api.latest)
                if api.mutate_checkpoint:
                    api.mutate_checkpoint(value)
                return self.send(200, value)
            if self.path == route or self.path.startswith(route + "/turns/"):
                if self.command == "PUT":
                    if api.drop_before_round == api.unique_accepts and not api.dropped:
                        return self.drop_response()
                    status, record, drop = api.accepted(self.path, json.loads(raw), raw)
                    if drop:
                        return self.drop_response()
                    value = copy.deepcopy(record)
                    if value is not None and api.mutate_record:
                        api.mutate_record(value)
                    return self.send(status, value)
                if self.command == "GET":
                    if api.deny_task_get:
                        return self.send(api.deny_task_get, {})
                    record = api.records.get(self.path)
                    if record is None:
                        return self.send(404, {})
                    value = copy.deepcopy(record)
                    if api.mutate_record:
                        api.mutate_record(value)
                    return self.send(200, value)
            if self.command == "GET" and self.path.startswith("/v1/content?"):
                payload = api.blobs.get(self.path)
                if payload is None:
                    return self.send(404, {})
                if api.redirect == "content":
                    return self.send(302, {}, headers={"Location": self.server.endpoint + "/v1/redirect-target"})
                if api.corrupt_download:
                    payload += b"altered"
                return self.send(200, raw=payload)
            self.send(404, {})

    do_GET = dispatch
    do_PUT = dispatch
    do_POST = dispatch


class ClientResumeTLS(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        openssl = shutil.which("openssl")
        if openssl is None:
            raise unittest.SkipTest("OpenSSL is needed for the real strict TLS fixture")
        cls.cert_temp = tempfile.TemporaryDirectory(prefix="agentmoor-client-resume-ca-")
        cls.cert_root = Path(cls.cert_temp.name).resolve()

        def run(*args):
            subprocess.run([openssl, *args], check=True, stdout=subprocess.DEVNULL,
                           stderr=subprocess.PIPE, timeout=15)

        for name in ("root", "wrong"):
            run("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-sha256",
                "-subj", "/CN=synthetic-client-" + name,
                "-addext", "basicConstraints=critical,CA:TRUE",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign",
                "-addext", "subjectKeyIdentifier=hash",
                "-keyout", str(cls.cert_root / (name + ".key")),
                "-out", str(cls.cert_root / (name + ".crt")))
        run("req", "-new", "-newkey", "rsa:2048", "-nodes", "-sha256",
            "-subj", "/CN=localhost", "-keyout", str(cls.cert_root / "leaf.key"),
            "-out", str(cls.cert_root / "leaf.csr"))
        extension = cls.cert_root / "leaf.ext"
        extension.write_text("basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\n"
                             "extendedKeyUsage=serverAuth\nsubjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid,issuer\n"
                             "subjectAltName=DNS:localhost,IP:127.0.0.1\n")
        run("x509", "-req", "-days", "1", "-sha256", "-in", str(cls.cert_root / "leaf.csr"),
            "-CA", str(cls.cert_root / "root.crt"), "-CAkey", str(cls.cert_root / "root.key"),
            "-CAcreateserial", "-extfile", str(extension), "-out", str(cls.cert_root / "leaf.crt"))
        run("verify", "-x509_strict", "-purpose", "sslserver", "-CAfile",
            str(cls.cert_root / "root.crt"), str(cls.cert_root / "leaf.crt"))

    @classmethod
    def tearDownClass(cls):
        cls.cert_temp.cleanup()

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="agentmoor-client-resume-")
        self.addCleanup(self.temp.cleanup)
        # Preserve the operating system's ordinary /var or /tmp spelling. The
        # client must handle these system aliases while rejecting user links.
        self.directory = Path(self.temp.name)

    @contextmanager
    def fixture(self, kind):
        api = SyntheticAPI(kind)
        server = DataServer(("127.0.0.1", 0), Handler)
        server.api = api
        server.endpoint = "https://127.0.0.1:" + str(server.server_port)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(self.cert_root / "leaf.crt", self.cert_root / "leaf.key")
        server.socket = context.wrap_socket(server.socket, server_side=True)
        thread = threading.Thread(target=lambda: server.serve_forever(poll_interval=0.01), daemon=True)
        thread.start()
        try:
            yield api, server.endpoint
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=3)
            self.assertFalse(thread.is_alive())
            self.assertEqual(api.errors, [])

    def invoke(self, kind, api, endpoint, output, *, resume=False, crash=None, extra=(), ca=None,
               client_path=None):
        token = self.directory / "submit.token"
        upload = self.directory / "upload.token"
        token.write_text(api.submit_token)
        upload.write_text(api.upload_token)
        args = ["--resume", str(output)] if resume else ["--endpoint", endpoint,
                                                         "--task", api.task, "--output-dir", str(output)]
        args += ["--token-file", str(token), "--ca", str(ca or self.cert_root / "root.crt"),
                 "--timeout", "5", "--interval", "0.01"]
        if kind == "code" and not resume:
            source = self.directory / "source.tar"
            source.write_bytes(data_tar({"src/inert.txt": b"synthetic source data only\n"}))
            args += ["--upload-token-file", str(upload), "--source-tar", str(source),
                     "--instruction", "Synthetic code request, do not execute project data.",
                     "--follow-up", "Synthetic follow-up one.", "--follow-up", "Synthetic follow-up two."]
        args += list(extra)
        executable = client_path or CLIENTS[kind]
        if crash is not None:
            driver = self.directory / "crash-driver.py"
            driver.write_text("import os,importlib.util,sys\n"
                              "spec=importlib.util.spec_from_file_location('client_under_test'," + repr(str(executable)) + ")\n"
                              "client=importlib.util.module_from_spec(spec);spec.loader.exec_module(client)\n"
                              "def crash(relative):\n    if str(relative)==" + repr(crash) + ": os._exit(73)\n"
                              "client._state._after_publish=crash\nsys.argv=[" + repr(str(executable)) + "]+sys.argv[1:]\n"
                              "raise SystemExit(client.main())\n")
            executable = driver
        result = subprocess.run([sys.executable, str(executable), *args], cwd=ROOT,
                                env={"PYTHONDONTWRITEBYTECODE": "1", "PATH": os.defpath},
                                capture_output=True, timeout=20)
        self.assertNotIn(api.submit_token.encode(), result.stdout + result.stderr)
        self.assertNotIn(api.upload_token.encode(), result.stdout + result.stderr)
        return result

    def complete(self, kind, api, endpoint, output):
        result = self.invoke(kind, api, endpoint, output, resume=True)
        self.assertEqual(result.returncode, 0, result.stderr.decode(errors="replace"))
        self.assertEqual(api.unique_accepts, 3, "fixture logical accepts, not real Worker executions")
        self.assertEqual(len(api.puts), 3)
        journal = json.loads((output / "run.json").read_bytes())
        self.assertEqual(set(journal["receipts"]), {"0", "1", "2"})
        self.assertEqual(set(journal["requests"]), {"0", "1", "2"})
        for request in journal["requests"].values():
            self.assertEqual(request["method"], "PUT")
            self.assertEqual(request["body"].encode(), api.puts[request["path"]])
            self.assertEqual(digest(request["body"].encode()), request["sha256"])
        for route, raw in api.puts.items():
            accepted = [body for method, path, body in api.calls if method == "PUT" and path == route]
            self.assertTrue(accepted)
            self.assertTrue(all(body == raw for body in accepted))
            if "/turns/" in route:
                value = json.loads(raw)
                self.assertEqual(value["session_id"], api.session)
                self.assertEqual(value["expected_parent"], api.records[route]["parent"])
        for file in output.rglob("*"):
            if file.is_file():
                self.assertNotIn(api.submit_token.encode(), file.read_bytes())
                self.assertNotIn(api.upload_token.encode(), file.read_bytes())

    def test_fixture_root_leaf_strict_tls_and_wrong_ca(self):
        with self.fixture("text") as (api, endpoint):
            parsed = urllib.parse.urlsplit(endpoint)
            context = ssl.create_default_context(cafile=self.cert_root / "root.crt")
            context.verify_flags |= ssl.VERIFY_X509_STRICT
            connection = http.client.HTTPSConnection(parsed.hostname, parsed.port, context=context, timeout=3)
            try:
                connection.request("GET", "/v1/context", headers={"Authorization": "Bearer " + api.submit_token})
                response = connection.getresponse()
                self.assertEqual(response.status, 200)
                self.assertEqual(json.loads(response.read())["scope"], api.scope)
            finally:
                connection.close()
            before = len(api.calls)
            wrong = http.client.HTTPSConnection(parsed.hostname, parsed.port,
                                                context=ssl.create_default_context(cafile=self.cert_root / "wrong.crt"),
                                                timeout=3)
            try:
                with self.assertRaises(ssl.SSLError):
                    wrong.request("GET", "/v1/context", headers={"Authorization": "Bearer " + api.submit_token})
            finally:
                wrong.close()
            self.assertEqual(len(api.calls), before)

    def test_accepted_put_lost_response_resumes_original_requests(self):
        for kind in CLIENTS:
            for dropped_round in (0, 1, 2):
                with self.subTest(kind=kind, dropped_round=dropped_round), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-lost-" + str(dropped_round))
                    api.drop_round = dropped_round
                    first = self.invoke(kind, api, endpoint, output)
                    self.assertNotEqual(first.returncode, 0)
                    self.assertEqual(api.unique_accepts, dropped_round + 1,
                                     first.stderr.decode(errors="replace"))
                    old_puts = dict(api.puts)
                    self.complete(kind, api, endpoint, output)
                    self.assertEqual({route: api.puts[route] for route in old_puts}, old_puts)
                    self.assertEqual(sum(method == "PUT" and path in api.puts for method, path, _ in api.calls), 3)
                    before = len(api.calls)
                    again = self.invoke(kind, api, endpoint, output, resume=True)
                    self.assertEqual(again.returncode, 0, again.stderr.decode(errors="replace"))
                    self.assertFalse(any(method in ("PUT", "POST") for method, _, _ in api.calls[before:]))

    def test_download_published_before_receipt_is_reused_unchanged(self):
        cases = [("text", "01-reply.txt")]
        cases += [("code", "round-0/" + name) for name in
                  ("delivery.tar", "tests.json", "workspace.tar", "session.tar")]
        for index, (kind, target) in enumerate(cases):
            with self.subTest(kind=kind, target=target), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-publish-" + str(index))
                first = self.invoke(kind, api, endpoint, output, crash=target)
                self.assertEqual(first.returncode, 73, first.stderr.decode(errors="replace"))
                existing = output / target
                self.assertTrue(existing.is_file())
                before = existing.read_bytes(), existing.stat().st_mtime_ns
                self.assertNotIn("0", json.loads((output / "run.json").read_bytes())["receipts"])
                self.complete(kind, api, endpoint, output)
                self.assertEqual((existing.read_bytes(), existing.stat().st_mtime_ns), before)

    def test_frozen_terminal_records_resume_when_server_records_are_404(self):
        for kind in CLIENTS:
            for complete_receipt in (True, False):
                with self.subTest(kind=kind, complete_receipt=complete_receipt), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-terminal-cache-" + str(complete_receipt))
                    target = "03-reply.txt" if kind == "text" else "round-2/delivery.tar"
                    first = self.invoke(kind, api, endpoint, output,
                                        crash=None if complete_receipt else target)
                    self.assertEqual(first.returncode, 0 if complete_receipt else 73,
                                     first.stderr.decode(errors="replace"))
                    journal = json.loads((output / "run.json").read_bytes())
                    self.assertEqual(set(journal["records"]), {"0", "1", "2"})
                    self.assertEqual(len(journal["receipts"]), 3 if complete_receipt else 2)
                    self.assertEqual(api.unique_accepts, 3, "logical accepts, not Worker executions")
                    existing = {name: (digest((output / name).read_bytes()),
                                       (output / name).stat().st_mtime_ns)
                                for name in journal["files"] if (output / name).is_file()}
                    original_puts = dict(api.puts)
                    api.deny_task_get = 404
                    start = len(api.calls)
                    result = self.invoke(kind, api, endpoint, output, resume=True)
                    self.assertEqual(result.returncode, 0, result.stderr.decode(errors="replace"))
                    self.assertFalse(any(method in ("PUT", "POST")
                                         for method, _, _ in api.calls[start:]))
                    self.assertEqual(api.puts, original_puts)
                    self.assertEqual(api.unique_accepts, 3)
                    restored = json.loads((output / "run.json").read_bytes())
                    self.assertEqual(restored["records"], journal["records"])
                    self.assertEqual(set(restored["receipts"]), {"0", "1", "2"})
                    self.assertEqual({name: (digest((output / name).read_bytes()),
                                            (output / name).stat().st_mtime_ns)
                                      for name in existing}, existing)
                    if kind == "code" and not complete_receipt:
                        # The frozen original Refs still authorize downloads;
                        # the server's task-record lookup is unavailable.
                        for kind_ref in ("workspace", "session"):
                            ref, = [v for v in restored["records"]["2"]["assets"]
                                    if v["kind"] == kind_ref]
                            self.assertTrue(any(method == "GET" and path == ref["content_path"]
                                                for method, path, _ in api.calls[start:]))

    def test_unaccepted_request_404_replays_only_frozen_body(self):
        for kind in CLIENTS:
            for failed_round in (0, 1, 2):
                with self.subTest(kind=kind, failed_round=failed_round), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-unaccepted-" + str(failed_round))
                    api.drop_before_round = failed_round
                    first = self.invoke(kind, api, endpoint, output)
                    self.assertNotEqual(first.returncode, 0)
                    self.assertEqual(api.unique_accepts, failed_round, first.stderr.decode(errors="replace"))
                    saved = json.loads((output / "run.json").read_bytes())["requests"][str(failed_round)]
                    self.complete(kind, api, endpoint, output)
                    attempts = [body for method, path, body in api.calls
                                if method == "PUT" and path == saved["path"]]
                    self.assertEqual(attempts, [saved["body"].encode()] * 2)

    def test_unaccepted_turn_refuses_changed_full_parent(self):
        # This tests the client's read-before-replay check. The real atomic
        # Catalog race is covered by the separate platform acceptance tests.
        for kind in CLIENTS:
            for changed in ("workspace-version", "session-sha", "session-id"):
                with self.subTest(kind=kind, changed=changed), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-changed-parent-" + changed)
                    api.drop_before_round = 1
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                    self.assertEqual(api.unique_accepts, 1)
                    puts = [(path, body) for method, path, body in api.calls if method == "PUT"]
                    if changed == "workspace-version":
                        api.latest["workspace"]["version"] += 1
                        api.latest["workspace"]["content_path"] = "/v1/content?" + urllib.parse.urlencode(
                            {"id": api.latest["workspace"]["id"], "kind": "workspace", "version": 2})
                    elif changed == "session-sha":
                        api.latest["session"]["sha256"] = "0" * 64
                    else:
                        api.latest["session_id"] = str(uuid.uuid4())
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output, resume=True).returncode, 0)
                    self.assertEqual([(path, body) for method, path, body in api.calls if method == "PUT"], puts)
                    self.assertEqual(api.unique_accepts, 1)

    def test_code_upload_lost_ack_uses_frozen_source_and_operation(self):
        for operation in ("begin", "content", "commit"):
            with self.subTest(operation=operation), self.fixture("code") as (api, endpoint):
                output = self.directory / ("code-upload-" + operation)
                api.drop_upload = operation
                first = self.invoke("code", api, endpoint, output)
                self.assertNotEqual(first.returncode, 0)
                self.assertEqual(api.unique_accepts, 0)
                self.assertEqual(len(api.uploads), 1)
                initial_metadata = copy.deepcopy(next(iter(api.uploads.values()))["metadata"])
                (self.directory / "source.tar").unlink()
                resumed = self.invoke("code", api, endpoint, output, resume=True,
                                      extra=("--upload-token-file", str(self.directory / "upload.token")))
                self.assertEqual(resumed.returncode, 0, resumed.stderr.decode(errors="replace"))
                self.assertEqual(len(api.uploads), 1)
                row = next(iter(api.uploads.values()))
                self.assertEqual(row["metadata"], initial_metadata)
                self.assertEqual(digest(row["content"]), initial_metadata["sha256"])
                self.complete("code", api, endpoint, output)

    def test_http_errors_and_redirects_are_not_missing_requests(self):
        for kind in CLIENTS:
            for status in (401, 403, 409):
                with self.subTest(kind=kind, status=status), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-status-" + str(status))
                    api.drop_round = 0
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                    accepted = dict(api.puts)
                    api.deny_task_get = status
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output, resume=True).returncode, 0)
                    self.assertEqual(api.puts, accepted)
                    self.assertEqual(api.unique_accepts, 1)
            for target in ("context", "content"):
                with self.subTest(kind=kind, redirect=target), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-redirect-" + target)
                    api.redirect = target
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                    self.assertEqual(api.redirect_hits, 0)

    def test_wrong_ca_stops_before_http(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                result = self.invoke(kind, api, endpoint, self.directory / (kind + "-ca"),
                                     ca=self.cert_root / "wrong.crt")
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(api.calls, [])
                self.assertEqual(api.unique_accepts, 0)

    def test_failed_and_cancelled_do_not_reissue_or_continue(self):
        for kind in CLIENTS:
            for state in ("failed", "cancelled", "interrupted"):
                with self.subTest(kind=kind, state=state), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-terminal-" + state)
                    api.terminal = state
                    first = self.invoke(kind, api, endpoint, output)
                    self.assertNotEqual(first.returncode, 0)
                    initial = dict(api.puts)
                    resumed = self.invoke(kind, api, endpoint, output, resume=True)
                    self.assertNotEqual(resumed.returncode, 0)
                    if kind == "code":
                        for result in (first, resumed):
                            summary = json.loads(result.stdout.splitlines()[-1])
                            self.assertEqual(summary["state"], state)
                            self.assertEqual(summary["diagnostics"], "unavailable")
                    self.assertEqual(api.puts, initial)
                    self.assertEqual(api.unique_accepts, 1)

    def test_explicit_resume_endpoint_task_and_business_changes_refused(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-explicit")
                api.drop_round = 0
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                original = dict(api.puts)
                variants = [("--endpoint", endpoint.replace("127.0.0.1", "localhost")),
                            ("--task", "different-task")]
                if kind == "code":
                    variants += [("--instruction", "Different request."),
                                 ("--input", "Changed source question."),
                                 ("--follow-up", "Different follow-up.")]
                for args in variants:
                    with self.subTest(args=args):
                        result = self.invoke(kind, api, endpoint, output, resume=True, extra=args)
                        self.assertNotEqual(result.returncode, 0)
                        self.assertEqual(api.puts, original)
                self.complete(kind, api, endpoint, output)

    def test_matching_explicit_resume_parameters_and_private_modes(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-matching")
                api.drop_round = 0
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                args = ["--endpoint", endpoint, "--task", api.task]
                if kind == "code":
                    args += ["--instruction", "Synthetic code request, do not execute project data.",
                             "--input", "", "--follow-up", "Synthetic follow-up one.",
                             "--follow-up", "Synthetic follow-up two.",
                             "--source-tar", str(self.directory / "source.tar")]
                resumed = self.invoke(kind, api, endpoint, output, resume=True, extra=args)
                self.assertEqual(resumed.returncode, 0, resumed.stderr.decode(errors="replace"))
                self.complete(kind, api, endpoint, output)
                self.assertEqual(output.stat().st_mode & 0o777, 0o700)
                for file in output.rglob("*"):
                    if file.is_file():
                        self.assertEqual(file.stat().st_mode & 0o777, 0o600, file.name)

    def test_resume_output_mutual_exclusion_and_changed_source_refused(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-exclusive")
                api.drop_round = 0
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                before = list(api.calls)
                result = self.invoke(kind, api, endpoint, output, resume=True,
                                     extra=("--output-dir", str(self.directory / "another-output")))
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(api.calls, before)
                if kind == "code":
                    source = self.directory / "changed-source.tar"
                    source.write_bytes(data_tar({"src/inert.txt": b"different synthetic data\n"}))
                    result = self.invoke(kind, api, endpoint, output, resume=True,
                                         extra=("--source-tar", str(source)))
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(api.calls, before)
                self.complete(kind, api, endpoint, output)

    def test_second_local_client_cannot_use_locked_journal(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-locked")
                api.drop_round = 0
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                before = list(api.calls)
                with (output / ".lock").open("rb") as lock:
                    fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
                    result = self.invoke(kind, api, endpoint, output, resume=True)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(api.calls, before)
                self.complete(kind, api, endpoint, output)

    def test_system_tmp_alias_positive_but_user_parent_symlink_refused(self):
        # Default TemporaryDirectory in the other tests retains macOS /var.
        # Exercise its other standard alias separately, without resolving it.
        for kind in CLIENTS:
            with self.subTest(kind=kind), tempfile.TemporaryDirectory(
                    prefix="agentmoor-client-system-tmp-", dir="/tmp") as directory, self.fixture(kind) as (api, endpoint):
                output = Path(directory) / "output"
                first = self.invoke(kind, api, endpoint, output)
                self.assertEqual(first.returncode, 0, first.stderr.decode(errors="replace"))
                self.complete(kind, api, endpoint, output)
                parent_alias = self.directory / (kind + "-user-parent-link")
                parent_alias.symlink_to(directory, target_is_directory=True)
                before = list(api.calls)
                result = self.invoke(kind, api, endpoint, parent_alias / "output", resume=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(api.calls, before)

    def test_flat_client_and_shared_helper_copy_have_no_tests_dependency(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                site = self.directory / (kind + "-flat")
                site.mkdir()
                client = site / ("code_http_client.py" if kind == "code" else "client.py")
                shutil.copyfile(CLIENTS[kind], client)
                shutil.copyfile(ROOT / "examples/client_state.py", site / "client_state.py")
                output = self.directory / (kind + "-flat-output")
                first = self.invoke(kind, api, endpoint, output, client_path=client)
                self.assertEqual(first.returncode, 0, first.stderr.decode(errors="replace"))
                again = self.invoke(kind, api, endpoint, output, resume=True, client_path=client)
                self.assertEqual(again.returncode, 0, again.stderr.decode(errors="replace"))
                self.assertEqual(api.unique_accepts, 3)

    def test_resume_context_scope_cannot_change(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-scope")
                api.drop_round = 0
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                original = dict(api.puts)
                api.scope = {**api.scope, "project": "another-project"}
                self.assertNotEqual(self.invoke(kind, api, endpoint, output, resume=True).returncode, 0)
                self.assertEqual(api.puts, original)

    def test_new_credential_same_scope_resumes_without_saving_old_secret(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                output = self.directory / (kind + "-renewed-token")
                api.drop_round = 1
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                old = api.submit_token
                api.submit_token = "synthetic-renewed-" + uuid.uuid4().hex
                self.complete(kind, api, endpoint, output)
                for file in output.rglob("*"):
                    if file.is_file():
                        self.assertNotIn(old.encode(), file.read_bytes())

    def test_fixed_ref_and_download_hash_changes_refused(self):
        def ref_change(field, value):
            def mutate(record):
                record["assets"][0][field] = value
            return mutate

        variants = [("version", ref_change("version", True)),
                    ("path", ref_change("content_path", "/v1/content?id=other&kind=artifact&version=1")),
                    ("identity", ref_change("id", "out/other.txt")),
                    ("digest", ref_change("sha256", "0" * 64))]
        for kind in CLIENTS:
            for label, mutation in variants:
                with self.subTest(kind=kind, ref=label), self.fixture(kind) as (api, endpoint):
                    api.mutate_record = mutation
                    output = self.directory / (kind + "-ref-" + label)
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                    self.assertEqual(api.unique_accepts, 1)
            with self.subTest(kind=kind, corrupt="body"), self.fixture(kind) as (api, endpoint):
                api.corrupt_download = True
                output = self.directory / (kind + "-body-hash")
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                self.assertEqual(api.unique_accepts, 1)

    def test_accepted_record_identity_spec_and_parent_are_checked(self):
        for kind in CLIENTS:
            for failure in ("task-id", "spec", "turn-id", "same-session-parent-version"):
                with self.subTest(kind=kind, failure=failure), self.fixture(kind) as (api, endpoint):
                    def mutate(record):
                        if failure == "task-id":
                            record["id"] = "other-task"
                        elif failure == "spec":
                            record["spec"]["instruction"] += " changed"
                        elif record.get("turn_id"):
                            if failure == "turn-id":
                                record["turn_id"] = str(uuid.UUID(int=99))
                            else:
                                record["parent"]["workspace"]["version"] += 1
                    api.mutate_record = mutate
                    output = self.directory / (kind + "-identity-" + failure)
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                    self.assertLessEqual(api.unique_accepts, 2)

    def test_existing_download_conflict_or_symlink_is_never_overwritten(self):
        for kind in CLIENTS:
            for symlink in (False, True):
                with self.subTest(kind=kind, symlink=symlink), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-conflict-" + str(symlink))
                    target = "01-reply.txt" if kind == "text" else "round-0/delivery.tar"
                    self.assertEqual(self.invoke(kind, api, endpoint, output, crash=target).returncode, 73)
                    file = output / target
                    if symlink:
                        outside = self.directory / (kind + "-outside")
                        outside.write_bytes(b"do not read or overwrite this unrelated file\n")
                        before = outside.read_bytes(), outside.stat().st_mtime_ns
                        file.unlink()
                        file.symlink_to(outside)
                    else:
                        file.write_bytes(b"a different completed download\n")
                        before = file.read_bytes(), file.stat().st_mtime_ns
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output, resume=True).returncode, 0)
                    checked = outside if symlink else file
                    self.assertEqual((checked.read_bytes(), checked.stat().st_mtime_ns), before)
                    self.assertEqual(api.unique_accepts, 1)

    def test_journal_and_intent_mutations_refused_before_new_put(self):
        for kind in CLIENTS:
            for mutation in ("endpoint", "task", "scope", "spec", "uuid", "duplicate-uuid", "message",
                             "bad-json", "duplicate-key", "nonfinite", "missing-journal", "symlink-journal"):
                with self.subTest(kind=kind, mutation=mutation), self.fixture(kind) as (api, endpoint):
                    output = self.directory / (kind + "-journal-" + mutation)
                    api.drop_round = 1
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                    original = dict(api.puts)
                    intent_path, run_path = output / "intent.json", output / "run.json"
                    if mutation in ("bad-json", "duplicate-key", "nonfinite"):
                        run_path.write_bytes({"bad-json": b"{broken", "duplicate-key": b'{"schema":1,"schema":2}',
                                              "nonfinite": b'{"schema":NaN}'}[mutation])
                    elif mutation == "missing-journal":
                        run_path.unlink()
                    elif mutation == "symlink-journal":
                        outside = self.directory / (kind + "-external-run.json")
                        outside.write_bytes(run_path.read_bytes())
                        run_path.unlink()
                        run_path.symlink_to(outside)
                    else:
                        intent = json.loads(intent_path.read_bytes())
                        if mutation == "endpoint":
                            intent["endpoint"] = endpoint.replace("127.0.0.1", "localhost")
                        elif mutation == "task":
                            intent["task"] = "other-task"
                        elif mutation == "scope":
                            intent["scope"]["tenant"] = "other-tenant"
                        elif mutation == "spec":
                            intent["spec"]["instruction"] += " changed"
                        elif mutation == "uuid":
                            intent["turns"][0]["id"] = str(uuid.uuid4())
                        elif mutation == "duplicate-uuid":
                            intent["turns"][1]["id"] = intent["turns"][0]["id"]
                        else:
                            intent["turns"][0]["message"] += " changed"
                        intent_path.write_bytes(encoded(intent))
                    self.assertNotEqual(self.invoke(kind, api, endpoint, output, resume=True).returncode, 0)
                    self.assertEqual(api.puts, original)
                    self.assertEqual(api.unique_accepts, 2)

    def test_legacy_directory_and_symlink_root_are_not_imported(self):
        for kind in CLIENTS:
            with self.subTest(kind=kind), self.fixture(kind) as (api, endpoint):
                legacy = self.directory / (kind + "-legacy")
                legacy.mkdir(mode=0o700)
                (legacy / "requests.json").write_text('{"task":"old-directory"}\n')
                self.assertNotEqual(self.invoke(kind, api, endpoint, legacy, resume=True).returncode, 0)
                self.assertEqual(api.unique_accepts, 0)
                output = self.directory / (kind + "-real-root")
                api.drop_round = 0
                self.assertNotEqual(self.invoke(kind, api, endpoint, output).returncode, 0)
                alias = self.directory / (kind + "-symlink-root")
                alias.symlink_to(output, target_is_directory=True)
                self.assertNotEqual(self.invoke(kind, api, endpoint, alias, resume=True).returncode, 0)
                self.assertEqual(api.unique_accepts, 1)


if __name__ == "__main__":
    unittest.main(verbosity=2)
