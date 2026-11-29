"""Offline evidence-validator and public assembly checks; never starts Docker."""
import copy
import io
import json
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import threading
import unittest
from unittest import mock

from first_task_model import INSTRUCTION, QUESTIONS
from first_task_smoke import EXPECTED, ROOT, FirstTaskSmoke, run_client_logged, run_logged, sha, verify_history, verify_network


SESSION = "22650cbf-1069-4f75-88b3-dd189d0d3b6e"
REQUESTS = {"spec": {"instruction": INSTRUCTION, "input": "region,amount_cents\neast,105\nwest,31\neast,-7\n"},
            "turns": [{"message": text} for text in QUESTIONS]}


def native_rows(index):
    rows = [{"type": "session_meta", "payload": {"id": SESSION}}]
    users = [json.dumps(REQUESTS["spec"])] + QUESTIONS
    for turn in range(index + 1):
        for role, text in (("user", users[turn]), ("assistant", EXPECTED[turn])):
            rows.append({"type": "response_item", "payload": {"type": "message", "role": role,
                        "content": [{"type": "input_text" if role == "user" else "output_text", "text": text}]}})
    return rows


def session_archive(rows):
    data = "\n".join(json.dumps(row) for row in rows).encode()
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w") as archive:
        member = tarfile.TarInfo("2026/11/29/rollout-synthetic.jsonl")
        member.size = len(data)
        archive.addfile(member, io.BytesIO(data))
    return output.getvalue()


class FirstTaskSmokeTests(unittest.TestCase):
    def test_original_build_exit_survives_secondary_log_read_or_hash_error(self):
        for operation in ("read", "hash"):
            with tempfile.TemporaryDirectory() as directory:
                path, metadata = Path(directory) / "build.log", {}
                patch = mock.patch.object(Path, "read_bytes", side_effect=OSError("secondary read failure")) if operation == "read" else mock.patch("first_task_smoke.sha", side_effect=OSError("secondary hash failure"))
                with patch, self.assertRaises(subprocess.CalledProcessError) as caught:
                    run_logged([sys.executable, "-c", "print('original output'); raise SystemExit(7)"], path, metadata, 10)
                self.assertEqual(caught.exception.returncode, 7)
                self.assertEqual(metadata["command_exit_code"], 7)
                self.assertTrue(metadata["log_preservation_errors"])
                self.assertIn(b"original output", path.read_bytes())

    def test_client_timeout_preserves_real_and_launcher_partial_output(self):
        for launcher_partial in (False, True):
            with tempfile.TemporaryDirectory() as directory:
                artifacts, metadata = Path(directory), {}
                if launcher_partial:
                    primary = subprocess.TimeoutExpired(["client"], 3, output=b"partial stdout", stderr=b"partial stderr")
                    with mock.patch("first_task_smoke.subprocess.run", side_effect=primary), self.assertRaises(subprocess.TimeoutExpired) as caught:
                        run_client_logged(["client"], artifacts, metadata, 3)
                    self.assertIs(caught.exception, primary)
                else:
                    with self.assertRaises(subprocess.TimeoutExpired):
                        run_client_logged([sys.executable, "-c", "import sys,time; print('partial stdout',flush=True); print('partial stderr',file=sys.stderr,flush=True); time.sleep(5)"], artifacts, metadata, .3)
                self.assertIn("partial stdout", (artifacts / "client-stdout.txt").read_text())
                self.assertIn("partial stderr", (artifacts / "client-stderr.txt").read_text())
                self.assertIn("partial stdout", metadata["stdout"])
                self.assertIn("partial stderr", metadata["stderr"])
                self.assertIsNone(metadata["exit_code"])
                self.assertIn("timeout_seconds", metadata)

    def test_failed_build_keeps_original_stdout_stderr_after_scratch_removal(self):
        with tempfile.TemporaryDirectory() as directory:
            parent = Path(directory)
            log = parent / "permanent-build.log"
            metadata = {}
            with tempfile.TemporaryDirectory(dir=parent) as scratch:
                with self.assertRaises(subprocess.CalledProcessError):
                    run_logged([sys.executable, "-c", "import sys; print('original stdout'); print('original stderr', file=sys.stderr); sys.exit(7)"], log, metadata, 10)
            self.assertFalse(Path(scratch).exists())
            raw = log.read_bytes()
            self.assertIn(b"original stdout", raw)
            self.assertIn(b"original stderr", raw)
            self.assertEqual(metadata["log_sha256"], sha(raw))
            self.assertEqual(metadata["log_size"], len(raw))

    def test_help_and_public_assembly_without_infrastructure_tools(self):
        environment = {"PATH": "/no-infrastructure-tools", "PYTHONDONTWRITEBYTECODE": "1"}
        for flag in ("--help", "--check"):
            result = subprocess.run([sys.executable, str(ROOT / "tests/kubernetes/first_task_smoke.py"), flag],
                                    env=environment, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            if flag == "--check":
                self.assertIn("no Docker/Kubernetes/native execution", result.stdout)

    def test_native_tar_preserves_original_identity_csv_and_all_rounds(self):
        for index in range(3):
            result = verify_history(session_archive(native_rows(index)), SESSION, REQUESTS, index)
            self.assertEqual(result["business_user_messages"], index + 1)
            self.assertEqual(result["assistant_answers"], index + 1)
        for kind in ("wrong-session", "changed-csv", "repeated-totals", "missing-original"):
            rows = native_rows(2)
            if kind == "wrong-session":
                rows[0]["payload"]["id"] = "another-session"
            elif kind == "changed-csv":
                rows[1]["payload"]["content"][0]["text"] = json.dumps({**REQUESTS["spec"], "input": "different CSV"})
            elif kind == "repeated-totals":
                rows[4]["payload"]["content"][0]["text"] = EXPECTED[0]
            else:
                del rows[1]
            with self.subTest(kind=kind), self.assertRaises(RuntimeError):
                verify_history(session_archive(rows), SESSION, REQUESTS, 2)

    def test_network_requires_real_timeouts_live_controls_and_native_process(self):
        value = {"network": [{"name": "gateway", "reachable": True, "tls_verified": True}] +
                 [{"name": name, "reachable": False, "timeout": True} for name in ("api", "kubernetes", "model")],
                 "native": [{"pid": 123, "process_limit": ["64", "64"], "forbidden_environment_names": []}]}
        verify_network(value)
        value["public_ca"] = {"sha256": "1" * 64}
        verify_network(value, expected_ca="1" * 64)
        with self.assertRaises(RuntimeError):
            verify_network(value, expected_ca="2" * 64)
        for change in ("refused", "missing-row", "duplicate-row", "no-native", "credential-env", "wrong-limit"):
            broken = copy.deepcopy(value)
            if change == "refused":
                broken["network"][1]["timeout"] = False
            elif change == "missing-row":
                broken["network"].pop()
            elif change == "duplicate-row":
                broken["network"].append(broken["network"][0])
            elif change == "no-native":
                broken["native"] = []
            elif change == "credential-env":
                broken["native"][0]["forbidden_environment_names"] = ["AGENTMOOR_TOKEN"]
            else:
                broken["native"][0]["process_limit"] = ["unlimited", "unlimited"]
            with self.subTest(change=change), self.assertRaises(RuntimeError):
                verify_network(broken)
        trusted = copy.deepcopy(value)
        for row in trusted["network"]:
            row.update(reachable=True, tls_verified=True)
        verify_network(trusted, trusted=True)
        trusted["network"][1]["reachable"] = False
        with self.assertRaises(RuntimeError):
            verify_network(trusted, trusted=True)

    def test_actual_violation_cannot_be_hidden_by_later_successful_samples(self):
        image = "docker.io/library/agentmoor-first-task@sha256:" + "1" * 64
        pod = {"metadata": {"uid": "first"}, "spec": {"containers": [{"image": image}], "volumes": []},
               "status": {"containerStatuses": [{"imageID": image}]}}
        targets = [{"name": name, "ip": "10.96.0.25", "port": port} for name, port in
                   (("gateway", 7443), ("api", 7401), ("kubernetes", 443), ("model", 8443))]
        probe = {"network": [{**target, "reachable": target["name"] == "gateway", "timeout": target["name"] != "gateway", "tls_verified": target["name"] == "gateway"} for target in targets],
                 "public_ca": {"sha256": "1" * 64},
                 "native": [{"pid": 123, "process_limit": ["64", "64"], "forbidden_environment_names": []}]}

        def fresh():
            smoke = object.__new__(FirstTaskSmoke)
            smoke.pinned, smoke.targets = image, targets
            smoke.expected_ca, smoke.result = "1" * 64, {}
            smoke.observed, smoke.seen, smoke.fatal = {}, {}, []
            smoke.stop, smoke.lock = threading.Event(), threading.Lock()
            return smoke

        for violation in ("reachable-api", "wrong-image", "changed-target"):
            smoke = fresh()
            current_pod, current_probe = copy.deepcopy(pod), copy.deepcopy(probe)
            if violation == "reachable-api":
                current_probe["network"][1].update(reachable=True, timeout=False)
            elif violation == "wrong-image":
                current_pod["status"]["containerStatuses"][0]["imageID"] = "other-image"
            else:
                current_probe["network"][1]["port"] = 9999
            with self.subTest(violation=violation):
                self.assertFalse(smoke.record_observation(current_pod, {"pod_uid": "first"}, current_probe))
                self.assertTrue(smoke.fatal)
                self.assertFalse(smoke.record_observation(pod, {"pod_uid": "first"}, probe))
                # Even three later apparently good records cannot erase the
                # earlier demonstrated boundary violation.
                smoke.observed = {name: {} for name in ("first", "second", "third")}
                smoke.seen = dict(smoke.observed)
                with self.assertRaises(RuntimeError):
                    smoke.require_observations()
        smoke = fresh()
        self.assertTrue(smoke.record_observation(pod, {"pod_uid": "first"}, probe))

    def test_trusted_startup_retains_refusal_then_requires_full_positive_matrix(self):
        with tempfile.TemporaryDirectory() as directory:
            smoke, good = self.trusted_startup(directory)
            refused = copy.deepcopy(good)
            for row in refused["network"][:2]:
                row.update(reachable=False, tls_verified=False, phase="connect", error_type="ConnectionRefusedError")
            measurements = iter((refused, good))

            def measure(attempt, deadline):
                entry = {"attempt": attempt, "measurement": next(measurements)}
                smoke.result["network_startup_attempts"].append(entry)
                return entry

            with mock.patch.object(smoke, "measure_trusted_network", side_effect=measure), mock.patch("first_task_smoke.time.sleep"):
                smoke.wait_trusted_network()
            self.assertEqual(len(smoke.result["network_startup_attempts"]), 2)
            self.assertIn("validation_error", smoke.result["network_startup_attempts"][0])
            self.assertEqual(json.loads((smoke.artifacts / "network-control-001.json").read_text())["measurement"], refused)
            self.assertEqual(smoke.result["network_control"], good)

    def test_trusted_startup_never_retries_ca_tls_target_or_expired_deadline(self):
        for violation in ("ca", "tls", "tls-timeout", "tls-reset", "sni", "expired"):
            with tempfile.TemporaryDirectory() as directory, self.subTest(violation=violation):
                smoke, value = self.trusted_startup(directory)
                if violation == "ca":
                    value["public_ca"]["sha256"] = "2" * 64
                elif violation == "sni":
                    value["network"][0]["tls_name"] = "another.example"
                else:
                    value["network"][0].update(reachable=False, tls_verified=False,
                        phase="connect" if violation == "expired" else "tls",
                        error_type={"tls": "SSLCertVerificationError", "tls-timeout": "TimeoutError", "tls-reset": "ConnectionResetError", "expired": "ConnectionRefusedError"}[violation])

                def measure(attempt, deadline):
                    entry = {"attempt": attempt, "measurement": value}
                    smoke.result["network_startup_attempts"].append(entry)
                    return entry

                clock = mock.patch("first_task_smoke.time.monotonic", side_effect=[0, 61]) if violation == "expired" else mock.patch("first_task_smoke.time.monotonic", return_value=0)
                with mock.patch.object(smoke, "measure_trusted_network", side_effect=measure) as measured, mock.patch("first_task_smoke.time.sleep") as slept, clock, self.assertRaises(RuntimeError):
                    smoke.wait_trusted_network()
                self.assertEqual(measured.call_count, 1)
                slept.assert_not_called()
                self.assertNotIn("network_control", smoke.result)

    def test_trusted_snapshot_failure_keeps_attempt_and_original_error(self):
        with tempfile.TemporaryDirectory() as directory:
            smoke, _ = self.trusted_startup(directory)
            smoke.result["network_startup_attempts"] = []
            primary = subprocess.CalledProcessError(7, ["kubectl"])
            with mock.patch.object(smoke, "kube", side_effect=primary), self.assertRaises(subprocess.CalledProcessError) as caught:
                smoke.measure_trusted_network(1, float("inf"))
            self.assertIs(caught.exception, primary)
            entry = json.loads((smoke.artifacts / "network-control-001.json").read_text())
            self.assertEqual(entry["error_type"], "CalledProcessError")
            self.assertEqual(len(smoke.result["network_startup_attempts"]), 1)

    def test_network_validation_failure_survives_secondary_artifact_error(self):
        with tempfile.TemporaryDirectory() as directory:
            smoke, value = self.trusted_startup(directory)
            entry = {"measurement": value}
            primary = RuntimeError("actual gateway TLS failed")
            with mock.patch.object(smoke, "measure_trusted_network", return_value=entry), mock.patch("first_task_smoke.verify_network", side_effect=primary), mock.patch.object(Path, "write_text", side_effect=OSError("artifact failed")), self.assertRaises(RuntimeError) as caught:
                smoke.wait_trusted_network()
            self.assertIs(caught.exception, primary)
            self.assertEqual(entry["log_preservation_errors"], ["artifact failed"])
            self.assertNotIn("network_control", smoke.result)

    @staticmethod
    def trusted_startup(directory):
        smoke = object.__new__(FirstTaskSmoke)
        smoke.artifacts, smoke.result, smoke.expected_ca = Path(directory), {}, "1" * 64
        smoke.stage = mock.Mock()
        smoke.targets = [{"name": name, "ip": "10.96.0.25", "port": port,
                          **({"tls_name": "test.example"} if name != "kubernetes" else {})}
                         for name, port in (("gateway", 7443), ("api", 7401), ("kubernetes", 443), ("model", 8443))]
        value = {"public_ca": {"sha256": smoke.expected_ca}, "network":
                 [{**target, "reachable": True, "tls_verified": target["name"] != "kubernetes"} for target in smoke.targets]}
        return smoke, value


if __name__ == "__main__":
    unittest.main()
