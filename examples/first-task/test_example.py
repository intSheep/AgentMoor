import hashlib
import importlib.util
from pathlib import Path
import unittest
import urllib.parse


def module(name):
    spec = importlib.util.spec_from_file_location(name, Path(__file__).with_name(name + ".py"))
    value = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(value)
    return value


client = module("client")
configure = module("configure")


class FirstTaskTests(unittest.TestCase):
    def test_endpoint_and_redirect_boundary(self):
        for endpoint in ("http://example.com", "https://user:secret@example.com", "https://example.com/other", "https://example.com?token=x", "file:///tmp/x"):
            with self.subTest(endpoint=endpoint), self.assertRaises(client.ClientError):
                client.Client(endpoint, "credential")
        with self.assertRaises(client.ClientError):
            client.NoRedirect().redirect_request(None, None, 302, "", {}, "https://elsewhere.example")

    def test_revision_path_and_hash_boundary(self):
        value = client.Client("http://127.0.0.1:7401", "credential")
        data = b"answer\n"
        calls = []

        def request(method, path, **kwargs):
            calls.append(path)
            return data

        value.request = request
        turn = "1834d624-ef87-4c8f-940a-c9ae18c95e39"
        key = "turns/" + turn + "/out/reply.txt"
        path = "/v1/content?" + urllib.parse.urlencode({"id": key, "kind": "artifact", "version": 1})
        ref = {"kind": "artifact", "id": key, "version": 1, "sha256": hashlib.sha256(data).hexdigest(), "content_path": path}
        self.assertEqual(value.download({"assets": [ref]}, turn), (ref, data))
        for field, wrong in (("content_path", "https://elsewhere.example/content"), ("content_path", "/v1/content?kind=artifact&id=head"), ("version", True), ("sha256", "0" * 64)):
            broken = dict(ref, **{field: wrong})
            with self.subTest(field=field), self.assertRaises(client.ClientError):
                value.download({"assets": [broken]}, turn)
        with self.assertRaises(client.ClientError):
            value.download({"assets": [ref, ref]}, turn)
        self.assertTrue(all(path == calls[0] for path in calls))

    def test_failed_task_is_not_polled_as_checkpoint(self):
        value = client.Client("http://127.0.0.1:7401", "credential")
        for state in ("failed", "interrupted", "cancelled", "unknown"):
            value.json = lambda method, path: {"state": state}
            with self.subTest(state=state), self.assertRaises(client.ClientError):
                value.wait("/v1/tasks/report-job", 1, 0.001)

    def test_render_keeps_one_data_only_worker_template(self):
        image = "registry.example/agentmoor@sha256:" + "1" * 64
        files = configure.render(image, "fixed-model", "https://model.example/v1/responses", "10.96.0.25")
        pod = files["initial-job.json"]["spec"]["template"]["spec"]
        self.assertEqual(pod, files["turns.json"][0]["pod_spec"])
        self.assertFalse(pod["automountServiceAccountToken"])
        self.assertEqual(files["worker.json"]["scope"], files["turns.json"][0]["scope"])
        self.assertEqual(files["worker.json"]["scope"], files["sandbox.json"]["profiles"][0]["execution"]["scope"])
        for field in ("runtime_cli", "sessions", "native_sessions", "artifact_session"):
            self.assertNotIn(field, files["worker.json"])
        self.assertNotIn("agentmoor-model", str(pod))
        self.assertNotIn("agentmoor-signing", str(pod))
        items = files["platform.json"]["items"]
        binding = next(item for item in items if item["kind"] == "RoleBinding")
        deployment = next(item for item in items if item["kind"] == "Deployment")
        self.assertEqual(binding["subjects"][0]["name"], deployment["spec"]["template"]["spec"]["serviceAccountName"])
        self.assertEqual(files["sandbox.json"]["profiles"][0]["execution"]["image"], image)

    def test_render_rejects_unpinned_image_or_non_tls_model(self):
        image = "registry.example/agentmoor@sha256:" + "1" * 64
        for bad_image, upstream in (("registry.example/agentmoor:latest", "https://model.example/v1/responses"),
                                    (image, "http://model.example/v1/responses"),
                                    (image, "https://secret@model.example/v1/responses"),
                                    (image, "https://model.example/v1/chat/completions")):
            with self.subTest(image=bad_image, upstream=upstream), self.assertRaises(ValueError):
                configure.render(bad_image, "fixed-model", upstream, "10.96.0.25")


if __name__ == "__main__":
    unittest.main()
