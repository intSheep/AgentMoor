"""Verify the actual fixture certificate chain before creating any cluster."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import ssl
import subprocess
import tempfile
import threading
from types import SimpleNamespace
import unittest
import urllib.error
import urllib.request

from sandbox_provider_smoke import ProviderSmoke


class ProviderTLS(unittest.TestCase):
    def test_strict_client_accepts_leaf_chain_and_rejects_untrusted_root(self):
        with tempfile.TemporaryDirectory() as directory:
            def run(*args):
                self.assertEqual(args[0], "openssl")
                return subprocess.check_output([str(arg) for arg in args], stderr=subprocess.DEVNULL, text=True, timeout=30)

            smoke = ProviderSmoke(SimpleNamespace(directory=Path(directory), cluster="local-tls-only", run=run))
            smoke.prepare_tls()
            calls = []

            class Handler(BaseHTTPRequestHandler):
                def log_message(self, *_):
                    pass

                def do_GET(self):
                    calls.append(self.path)
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b"verified server leaf")

            server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.minimum_version = ssl.TLSVersion.TLSv1_2
            context.load_cert_chain(smoke.cert, smoke.key)
            server.socket = context.wrap_socket(server.socket, server_side=True)
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                url = "https://127.0.0.1:" + str(server.server_port)
                trusted = ssl.create_default_context(cafile=str(smoke.ca))
                trusted.verify_flags |= ssl.VERIFY_X509_STRICT
                with urllib.request.urlopen(url, context=trusted, timeout=5) as response:
                    self.assertEqual(response.read(), b"verified server leaf")
                with self.assertRaises(urllib.error.URLError) as rejected:
                    urllib.request.urlopen(url, context=ssl.create_default_context(), timeout=5)
                self.assertIsInstance(rejected.exception.reason, ssl.SSLCertVerificationError)
                self.assertEqual(calls, ["/"])
            finally:
                server.shutdown()
                server.server_close()
                thread.join(timeout=5)
                self.assertFalse(thread.is_alive())


if __name__ == "__main__":
    unittest.main()
