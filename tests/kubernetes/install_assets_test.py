"""Data-only publication and real loopback TLS tests; no installed code runs."""
from contextlib import contextmanager, redirect_stderr
import ctypes
import errno
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import os
from pathlib import Path
import shutil
import ssl
import subprocess
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest import mock
import urllib.error

import install_assets as assets


class InstallerPublication(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="agentmoor-installer-data-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()

    def binary(self, scratch, data=b"synthetic-binary\n"):
        path = scratch / "binary"
        with path.open("xb") as out:
            assets.copy_exact(io.BytesIO(data), out, size=len(data), max_bytes=1024)
        return path

    def bundle(self, scratch, data=b"synthetic-resource\n"):
        path = scratch / "bundle"
        path.mkdir(mode=0o755)
        path.chmod(0o755)
        (path / "resource").write_bytes(data)
        return path

    def test_complete_file_bundle_and_fixed_entrypoint(self):
        binary, bundle, entry = (self.root / name for name in ("binary", "bundle", "entry"))
        with assets.stage_directory(binary) as scratch:
            self.assertEqual(scratch.stat().st_mode & 0o777, 0o700)
            self.assertEqual(scratch.stat().st_dev, self.root.stat().st_dev)
            assets.publish_file_noreplace(self.binary(scratch), binary)
            self.assertEqual(binary.read_bytes(), b"synthetic-binary\n")
        self.assertFalse(scratch.exists())
        self.assertEqual(binary.stat().st_mode & 0o777, 0o755)
        with assets.stage_directory(bundle) as scratch:
            assets.publish_directory_noreplace(self.bundle(scratch), bundle)
        self.assertFalse(scratch.exists())
        self.assertEqual((bundle / "resource").read_bytes(), b"synthetic-resource\n")
        self.assertEqual(bundle.stat().st_mode & 0o777, 0o755)
        assets.publish_symlink_noreplace(entry, str(binary))
        self.assertEqual(os.readlink(entry), str(binary))
        with self.assertRaises(FileExistsError):
            assets.publish_symlink_noreplace(entry, str(bundle))
        self.assertEqual(os.readlink(entry), str(binary))

    def test_existing_targets_are_never_replaced(self):
        for kind in ("file", "empty-directory", "directory", "dangling-link"):
            for publish in ("file", "directory"):
                with self.subTest(kind=kind, publish=publish):
                    target = self.root / (kind + "-" + publish)
                    if kind == "file":
                        target.write_bytes(b"old-private-canary")
                        target.chmod(0o600)
                    elif kind == "dangling-link":
                        target.symlink_to("missing-canary")
                    else:
                        target.mkdir(mode=0o700)
                        if kind == "directory":
                            (target / "canary").write_bytes(b"old-private-canary")
                    before = target.lstat()
                    with assets.stage_directory(target) as scratch:
                        staged = self.binary(scratch) if publish == "file" else self.bundle(scratch)
                        function = (assets.publish_file_noreplace if publish == "file"
                                    else assets.publish_directory_noreplace)
                        with self.assertRaises(FileExistsError):
                            function(staged, target)
                    after = target.lstat()
                    self.assertEqual((before.st_ino, before.st_mode), (after.st_ino, after.st_mode))
                    if kind == "file":
                        self.assertEqual(target.read_bytes(), b"old-private-canary")
                    elif kind == "directory":
                        self.assertEqual((target / "canary").read_bytes(), b"old-private-canary")
                    elif kind == "dangling-link":
                        self.assertEqual(os.readlink(target), "missing-canary")

    def test_copy_failures_leave_old_target_and_clean_only_owned_stage(self):
        target = self.root / "old"
        target.write_bytes(b"old-canary")
        target.chmod(0o600)
        for raw, size in ((b"short", 8), (b"too-long", 2)):
            with self.subTest(raw=raw):
                with self.assertRaises(ValueError):
                    with assets.stage_directory(target) as scratch:
                        with (scratch / "binary").open("xb") as out:
                            assets.copy_exact(io.BytesIO(raw), out, size=size, max_bytes=100)
                self.assertFalse(scratch.exists())
                self.assertEqual(target.read_bytes(), b"old-canary")
                self.assertEqual(target.stat().st_mode & 0o777, 0o600)
        with self.assertRaises(OSError):
            with assets.stage_directory(target) as scratch:
                out = mock.Mock()
                out.write.return_value = 1
                assets.copy_exact(io.BytesIO(b"payload"), out, size=7, max_bytes=100)
        self.assertFalse(scratch.exists())
        empty = io.BytesIO()
        assets.copy_exact(io.BytesIO(), empty, size=0, max_bytes=1)
        self.assertEqual(empty.getvalue(), b"")

    def test_publish_failures_do_not_expose_partial_targets(self):
        original_open = os.open
        failed = False
        def fail_once(path, *args, **kwargs):
            nonlocal failed
            if str(path).startswith(".agentmoor-install-") and not failed:
                failed = True
                raise PermissionError("synthetic initial stage open failure")
            return original_open(path, *args, **kwargs)
        with mock.patch.object(assets.os, "open", side_effect=fail_once):
            with self.assertRaises(PermissionError):
                with assets.stage_directory(self.root / "initial-open"):
                    self.fail("stage unexpectedly opened")
        self.assertEqual(list(self.root.glob(".agentmoor-install-*")), [])
        for operation in ("fchmod", "fsync", "link"):
            target = self.root / operation
            with assets.stage_directory(target) as scratch:
                staged = self.binary(scratch)
                with mock.patch.object(assets.os, operation, side_effect=OSError("synthetic failure")):
                    with self.assertRaises(OSError):
                        assets.publish_file_noreplace(staged, target)
                self.assertFalse(target.exists())
            self.assertFalse(scratch.exists())
        target = self.root / "directory"
        with assets.stage_directory(target) as scratch:
            with mock.patch.object(assets, "_rename_directory", side_effect=OSError(errno.EOPNOTSUPP, "unsupported")):
                with self.assertRaises(OSError) as rejected:
                    assets.publish_directory_noreplace(self.bundle(scratch), target)
            self.assertEqual(rejected.exception.errno, errno.EOPNOTSUPP)
            self.assertFalse(target.exists())

    def test_unavailable_atomic_directory_primitive_never_falls_back(self):
        target = self.root / "bundle"
        with assets.stage_directory(target) as scratch:
            staged = self.bundle(scratch)
            for platform, library in (("unsupported", SimpleNamespace()), ("linux", SimpleNamespace()),
                                      ("darwin", SimpleNamespace())):
                with self.subTest(platform=platform):
                    with mock.patch.object(assets.sys, "platform", platform), \
                            mock.patch.object(assets.ctypes, "CDLL", return_value=library), \
                            mock.patch.object(assets.os, "rename") as rename, \
                            mock.patch.object(assets.os, "replace") as replace:
                        with self.assertRaises(OSError):
                            assets.publish_directory_noreplace(staged, target)
                        rename.assert_not_called()
                        replace.assert_not_called()
                    self.assertTrue(staged.is_dir())
                    self.assertFalse(target.exists())
            def unavailable(*_):
                ctypes.set_errno(errno.ENOSYS)
                return -1
            function = mock.Mock(side_effect=unavailable)
            library = SimpleNamespace(renameat2=function)
            with mock.patch.object(assets.sys, "platform", "linux"), \
                    mock.patch.object(assets.ctypes, "CDLL", return_value=library):
                with self.assertRaises(OSError) as rejected:
                    assets.publish_directory_noreplace(staged, target)
                self.assertEqual(rejected.exception.errno, errno.ENOSYS)
            self.assertFalse(target.exists())

    def test_parent_components_and_stage_sources_do_not_follow_symlinks(self):
        real = self.root / "real"
        real.mkdir()
        alias = self.root / "alias"
        alias.symlink_to(real, target_is_directory=True)
        for destination in (alias / "binary", alias / "nested" / "binary"):
            with self.subTest(destination=destination):
                with self.assertRaises(OSError):
                    with assets.stage_directory(destination):
                        self.fail("symlink parent was followed")
        target = real / "binary"
        outside = self.root / "outside"
        outside.write_bytes(b"outside-canary")
        with assets.stage_directory(target) as scratch:
            with self.assertRaises(ValueError):
                assets.publish_file_noreplace(outside, target)
            link = scratch / "link"
            link.symlink_to(outside)
            with self.assertRaises(OSError):
                assets.publish_file_noreplace(link, target)
            fifo = scratch / "fifo"
            os.mkfifo(fifo)
            with self.assertRaises(ValueError):
                assets.publish_file_noreplace(fifo, target)
            with self.assertRaises(OSError):
                assets.publish_file_noreplace(self.binary(scratch), alias / "binary")
        self.assertEqual(outside.read_bytes(), b"outside-canary")
        self.assertFalse(target.exists())
        with self.assertRaises(ValueError):
            with assets.stage_directory(Path("relative")):
                self.fail("relative destination accepted")

    def test_competing_publishers_have_one_complete_winner(self):
        for kind in ("file", "directory"):
            with self.subTest(kind=kind):
                target = self.root / kind
                barrier = threading.Barrier(2)
                results, unexpected = [], []
                def publish(number):
                    try:
                        with assets.stage_directory(target) as scratch:
                            data = ("complete-publisher-" + str(number)).encode()
                            staged = self.binary(scratch, data) if kind == "file" else self.bundle(scratch, data)
                            barrier.wait(timeout=3)
                            function = (assets.publish_file_noreplace if kind == "file"
                                        else assets.publish_directory_noreplace)
                            try:
                                function(staged, target)
                                results.append(("winner", data))
                            except FileExistsError:
                                results.append(("collision", data))
                    except BaseException as error:
                        unexpected.append(error)
                threads = [threading.Thread(target=publish, args=(number,)) for number in (1, 2)]
                for thread in threads:
                    thread.start()
                for thread in threads:
                    thread.join(timeout=5)
                    self.assertFalse(thread.is_alive())
                self.assertEqual(unexpected, [])
                self.assertEqual(sorted(outcome for outcome, _ in results), ["collision", "winner"])
                winner = next(data for outcome, data in results if outcome == "winner")
                self.assertEqual((target if kind == "file" else target / "resource").read_bytes(), winner)
                self.assertEqual(list(self.root.glob(".agentmoor-install-*")), [])

    def test_cleanup_does_not_replace_original_exception_or_delete_replacement(self):
        target = self.root / "target"
        original = RuntimeError("original installation failure")
        moved = self.root / "moved-stage"
        with self.assertRaises(RuntimeError) as rejected:
            with assets.stage_directory(target) as scratch:
                scratch.rename(moved)
                scratch.mkdir(mode=0o700)
                (scratch / "canary").write_bytes(b"not-the-owned-stage")
                raise original
        self.assertIs(rejected.exception, original)
        self.assertEqual((scratch / "canary").read_bytes(), b"not-the-owned-stage")
        self.assertTrue(any("cleanup failed" in note for note in original.__notes__))
        self.assertTrue(moved.is_dir())


class InstallerDownloadTLS(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        openssl = shutil.which("openssl")
        if openssl is None:
            raise unittest.SkipTest("OpenSSL is needed for real loopback TLS fixtures")
        cls.temp = tempfile.TemporaryDirectory(prefix="agentmoor-installer-tls-")
        cls.root = Path(cls.temp.name).resolve()
        def run(*arguments):
            subprocess.run([openssl, *arguments], check=True, stdout=subprocess.DEVNULL,
                           stderr=subprocess.PIPE, timeout=15)
        for name in ("root", "wrong"):
            run("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-sha256",
                "-subj", "/CN=synthetic-installer-" + name,
                "-addext", "basicConstraints=critical,CA:TRUE",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign",
                "-addext", "subjectKeyIdentifier=hash",
                "-keyout", str(cls.root / (name + ".key")), "-out", str(cls.root / (name + ".crt")))
        run("req", "-new", "-newkey", "rsa:2048", "-nodes", "-sha256", "-subj", "/CN=localhost",
            "-keyout", str(cls.root / "leaf.key"), "-out", str(cls.root / "leaf.csr"))
        extensions = cls.root / "leaf.ext"
        extensions.write_text("basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\n"
                              "extendedKeyUsage=serverAuth\nsubjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid,issuer\n"
                              "subjectAltName=DNS:localhost\n")
        run("x509", "-req", "-days", "1", "-sha256", "-in", str(cls.root / "leaf.csr"),
            "-CA", str(cls.root / "root.crt"), "-CAkey", str(cls.root / "root.key"),
            "-CAcreateserial", "-extfile", str(extensions), "-out", str(cls.root / "leaf.crt"))
        run("verify", "-x509_strict", "-purpose", "sslserver", "-CAfile", str(cls.root / "root.crt"),
            str(cls.root / "leaf.crt"))

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    @contextmanager
    def fixture(self):
        payload, calls, plain_calls = b"synthetic-pinned-archive\n", [], []
        class Plain(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass
            def do_GET(self):
                plain_calls.append(self.path)
                self.send_response(200)
                self.end_headers()
        plain = ThreadingHTTPServer(("127.0.0.1", 0), Plain)
        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass
            def do_GET(self):
                calls.append(self.path)
                if self.path == "/downgrade":
                    self.send_response(302)
                    self.send_header("Location", "http://127.0.0.1:" + str(plain.server_port) + "/leak")
                    self.end_headers()
                    return
                if self.path == "/redirect":
                    self.send_response(302)
                    self.send_header("Location", "/bytes?private-redirect-query=not-for-receipt")
                    self.end_headers()
                    return
                self.send_response(200)
                if self.path not in ("/no-length", "/oversize"):
                    self.send_header("Content-Length", str(len(payload) + (5 if self.path == "/truncated" else 0)))
                if self.path == "/duplicate-length":
                    self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload + (b"extra" if self.path == "/oversize" else b""))
        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(self.root / "leaf.crt", self.root / "leaf.key")
        server.socket = context.wrap_socket(server.socket, server_side=True)
        threads = [threading.Thread(target=lambda item=item: item.serve_forever(poll_interval=0.01), daemon=True)
                   for item in (server, plain)]
        try:
            for thread in threads:
                thread.start()
            yield SimpleNamespace(payload=payload, calls=calls, plain_calls=plain_calls,
                                  url="https://localhost:" + str(server.server_port), port=server.server_port)
        finally:
            for item in (server, plain):
                item.shutdown()
                item.server_close()
            for thread in threads:
                thread.join(timeout=3)
                self.assertFalse(thread.is_alive())

    def download(self, url, payload, *, algorithm="sha256", bound=None, digest=None):
        return assets.download_verified(url, algorithm=algorithm,
                                        digest=digest or hashlib.new(algorithm, payload).digest(),
                                        max_bytes=len(payload) if bound is None else bound, label="synthetic-1.0")

    def trust(self, name="root"):
        return mock.patch.dict(os.environ, {"SSL_CERT_FILE": str(self.root / (name + ".crt")),
                                             "SSL_CERT_DIR": str(self.root / "no-system-ca-directory"),
                                             "no_proxy": "localhost,127.0.0.1", "NO_PROXY": "localhost,127.0.0.1"})

    def test_real_tls_verified_seekable_bytes_and_public_receipt(self):
        for algorithm in ("sha256", "sha512"):
            with self.subTest(algorithm=algorithm), self.fixture() as fixture, self.trust(), \
                    redirect_stderr(io.StringIO()) as progress:
                with self.download(fixture.url + "/redirect", fixture.payload, algorithm=algorithm) as (stream, receipt):
                    self.assertEqual(stream.read(), fixture.payload)
                    stream.seek(0)
                    self.assertEqual(stream.read(), fixture.payload)
                    self.assertEqual(receipt["bytes"], len(fixture.payload))
                    self.assertEqual(receipt["phase"], "verified")
                    self.assertEqual(receipt["actual_digest"], receipt["expected_digest"])
                self.assertTrue(stream.closed)
                self.assertEqual(fixture.calls, ["/redirect", "/bytes?private-redirect-query=not-for-receipt"])
                self.assertEqual(fixture.plain_calls, [])
                records = [json.loads(line) for line in progress.getvalue().splitlines()]
                self.assertEqual(len(records), 2)
                self.assertEqual(records[-1], receipt)
                self.assertNotIn("private-redirect-query", progress.getvalue())

    def test_wrong_ca_and_wrong_hostname_never_reach_http_handler(self):
        with self.fixture() as fixture, redirect_stderr(io.StringIO()):
            for ca, url in (("wrong", fixture.url), ("root", "https://127.0.0.1:" + str(fixture.port))):
                with self.subTest(ca=ca), self.trust(ca):
                    with self.assertRaises(urllib.error.URLError) as rejected:
                        with self.download(url + "/bytes", fixture.payload):
                            self.fail("invalid TLS connection yielded bytes")
                    self.assertIsInstance(rejected.exception.reason, ssl.SSLCertVerificationError)
                    self.assertEqual(fixture.calls, [])

    def test_http_start_and_https_downgrade_are_rejected(self):
        with self.fixture() as fixture, self.trust(), redirect_stderr(io.StringIO()):
            for url in ("http://127.0.0.1:1/archive", fixture.url + "/downgrade"):
                with self.subTest(url=url), self.assertRaises(ValueError):
                    with self.download(url, fixture.payload):
                        self.fail("HTTP source yielded bytes")
            self.assertEqual(fixture.calls, ["/downgrade"])
            self.assertEqual(fixture.plain_calls, [])

    def test_digest_truncation_and_both_byte_bounds_fail_before_yield(self):
        with self.fixture() as fixture, self.trust(), redirect_stderr(io.StringIO()):
            for path, options in (("/bytes", {"digest": b"\0" * 32}),
                                  ("/bytes", {"bound": len(fixture.payload) - 1}),
                                  ("/oversize", {}), ("/truncated", {}), ("/duplicate-length", {})):
                with self.subTest(path=path, options=options), self.assertRaises((ValueError, OSError)):
                    with self.download(fixture.url + path, fixture.payload, **options):
                        self.fail("invalid archive yielded bytes")
            with self.download(fixture.url + "/no-length", fixture.payload) as (stream, receipt):
                self.assertEqual(stream.read(), fixture.payload)
                self.assertEqual(receipt["bytes"], len(fixture.payload))

    def test_small_real_tls_failures_emit_exact_safe_terminal_receipts(self):
        with self.fixture() as fixture, self.trust():
            self.assertLess(len(fixture.payload), assets._PROGRESS_BYTES)
            cases = (("/truncated", {"bound": len(fixture.payload) + 5}, "download", len(fixture.payload)),
                     ("/bytes", {"digest": b"\0" * 32}, "verify", len(fixture.payload)),
                     ("/oversize", {}, "download", len(fixture.payload) + 1),
                     ("/bytes", {"bound": len(fixture.payload) - 1}, "download", 0))
            for path, options, stage, received in cases:
                with self.subTest(path=path, stage=stage), redirect_stderr(io.StringIO()) as progress:
                    with self.assertRaises(ValueError) as rejected:
                        with self.download(fixture.url + path, fixture.payload, **options):
                            self.fail("invalid download yielded bytes")
                    records = [json.loads(line) for line in progress.getvalue().splitlines()]
                    failed = records[-1]
                    self.assertEqual(failed["phase"], "failed")
                    self.assertEqual(failed["stage"], stage)
                    self.assertEqual(failed["bytes"], received)
                    self.assertEqual(failed["error_type"], type(rejected.exception).__name__)
                    self.assertEqual(failed["label"], "synthetic-1.0")
                    self.assertEqual(failed["url"], fixture.url + path)
                    self.assertEqual(failed["algorithm"], "sha256")
                    self.assertEqual(failed["expected_digest"], options.get("digest", hashlib.sha256(fixture.payload).digest()).hex())
                    keys = {"label", "url", "algorithm", "expected_digest", "bytes", "phase", "stage", "error_type"}
                    if stage == "verify":
                        keys.add("actual_digest")
                        self.assertEqual(failed["actual_digest"], hashlib.sha256(fixture.payload).hexdigest())
                    self.assertEqual(set(failed), keys)
                    self.assertEqual(sum(row["phase"] == "failed" for row in records), 1)
                    self.assertFalse(any(row["phase"] == "verified" for row in records))
                    self.assertNotIn(fixture.payload.decode().strip(), progress.getvalue())

    def test_failed_receipt_preserves_network_error_and_does_not_cover_caller(self):
        original = urllib.error.URLError("private remote message ?secret=not-for-receipt")
        opener = mock.Mock()
        opener.open.side_effect = original
        records = []
        def broken_terminal_log(row):
            records.append(dict(row))
            if row["phase"] == "failed":
                raise OSError("synthetic terminal log failure")
        with mock.patch.object(assets.urllib.request, "build_opener", return_value=opener), \
                mock.patch.object(assets, "_progress", side_effect=broken_terminal_log):
            with self.assertRaises(urllib.error.URLError) as rejected:
                with self.download("https://example.invalid/fixed?private-query=not-for-receipt", b"data"):
                    self.fail("network error yielded bytes")
            self.assertIs(rejected.exception, original)
        failed = records[-1]
        self.assertEqual((failed["phase"], failed["stage"], failed["bytes"], failed["error_type"]),
                         ("failed", "download", 0, "URLError"))
        self.assertEqual(failed["url"], "https://example.invalid/fixed")
        self.assertNotIn("private", json.dumps(records))
        self.assertNotIn("not-for-receipt", json.dumps(records))
        caller_error = RuntimeError("caller-publish-private-message")
        with self.fixture() as fixture, self.trust(), redirect_stderr(io.StringIO()) as progress:
            with self.assertRaises(RuntimeError) as rejected:
                with self.download(fixture.url + "/bytes", fixture.payload) as (stream, _receipt):
                    raise caller_error
            self.assertIs(rejected.exception, caller_error)
            self.assertTrue(stream.closed)
            records = [json.loads(line) for line in progress.getvalue().splitlines()]
            self.assertEqual(records[-1]["phase"], "verified")
            self.assertFalse(any(row["phase"] == "failed" for row in records))
            self.assertNotIn("caller-publish-private-message", progress.getvalue())

    def test_invalid_download_contract_does_not_open_network(self):
        valid = dict(algorithm="sha256", digest=b"\0" * 32, max_bytes=10, label="fixed")
        for field, value in (("algorithm", "md5"), ("digest", "0" * 64), ("digest", b"short"),
                             ("max_bytes", True), ("max_bytes", 0), ("max_bytes", (1 << 30) + 1),
                             ("label", "private/path")):
            with self.subTest(field=field, value=value):
                with mock.patch.object(assets.urllib.request, "build_opener") as network:
                    with self.assertRaises(ValueError):
                        with assets.download_verified("https://example.invalid/archive", **dict(valid, **{field: value})):
                            self.fail("invalid parameters yielded bytes")
                    network.assert_not_called()

    def test_progress_write_failure_preserves_original_download_error(self):
        with self.fixture() as fixture, self.trust():
            with mock.patch.object(assets, "_progress", wraps=assets._progress), \
                    mock.patch.object(assets.sys, "stderr") as broken:
                broken.write.side_effect = OSError("synthetic closed log")
                with self.assertRaisesRegex(ValueError, "checksum mismatch"):
                    with self.download(fixture.url + "/bytes", fixture.payload, digest=b"\0" * 32):
                        self.fail("bad digest yielded bytes")


class InstallerDownloadProgress(unittest.TestCase):
    def replay(self, payload, clock):
        response = mock.MagicMock()
        response.__enter__.return_value = response
        response.status = 200
        response.geturl.return_value = "https://example.invalid/fixed"
        response.headers.get_all.return_value = [str(len(payload))]
        response.read1.side_effect = [bytes([byte]) for byte in payload] + [b""]
        response.read.side_effect = AssertionError("available-data read1 must be used")
        opener = mock.Mock()
        opener.open.return_value = response
        records = []
        with mock.patch.object(assets.urllib.request, "build_opener", return_value=opener), \
                mock.patch.object(assets.time, "monotonic", side_effect=clock), \
                mock.patch.object(assets, "_progress", side_effect=lambda row: records.append(dict(row))):
            with assets.download_verified("https://example.invalid/fixed", algorithm="sha256",
                                          digest=hashlib.sha256(payload).digest(), max_bytes=len(payload),
                                          label="synthetic-slow-stream") as (stream, receipt):
                self.assertEqual(stream.read(), payload)
                self.assertEqual(receipt["bytes"], len(payload))
                self.assertEqual(receipt["actual_digest"], hashlib.sha256(payload).hexdigest())
        response.read.assert_not_called()
        self.assertEqual(response.read1.call_count, len(payload) + 1)
        self.assertEqual(records[-1]["phase"], "verified")
        return records

    def test_slow_small_chunks_update_by_time_while_fast_chunks_do_not_spam(self):
        records = self.replay(b"abcdef", [0, 1, 4, 5, 9, 10, 14])
        self.assertEqual([(row["phase"], row["bytes"]) for row in records],
                         [("download", 0), ("download", 3), ("download", 5), ("verified", 6)])
        records = self.replay(b"abcdef", [0] * 7)
        self.assertEqual([(row["phase"], row["bytes"]) for row in records],
                         [("download", 0), ("verified", 6)])

    def test_progress_event_cap_does_not_stop_reading_or_hide_final_verification(self):
        records = self.replay(b"x" * 200, [number * 5 for number in range(201)])
        # 64 intermediate progress updates plus begin and final verified receipt.
        self.assertEqual(len(records), 66)
        self.assertEqual([row["bytes"] for row in records[1:-1]], list(range(1, 65)))
        self.assertEqual((records[-1]["phase"], records[-1]["bytes"]), ("verified", 200))


if __name__ == "__main__":
    unittest.main()
