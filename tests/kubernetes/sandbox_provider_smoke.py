"""Exercise the production isolated SaaS path with fixed native CLIs and a scripted TLS model."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

from gvisor_probe import require
from gvisor_security_probe import SecurityProbe, GUEST_NS, CONTROL_NS, GATEWAY_LABEL, network_policy
from sandbox_controller_smoke import redact_pod, safe_evidence
from contract import forward

ROOT = Path(__file__).resolve().parents[2]
DEPENDENCY_CACHE = "agentmoor-validation-cache:provider-codex-0.171-alpha.13"
sys.path.insert(0, str(ROOT / "tests"))
from saas_file_contract import FileReportClient
from saas_contract import ReportClient
from skill_report_contract import SkillCatalog, SkillReportClient
from sandbox_provider_skill import IsolatedSkillCatalog, PROOF_PATH
from sandbox_provider_quota import PrivateKubernetesAPI
from runtimes import native_file_check, native_text_check, ISOLATED


def now():
    return datetime.now(timezone.utc).isoformat()


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def strip_private(value):
    if isinstance(value, dict):
        return {key: strip_private(item) for key, item in value.items()
                if key.lower() not in ("annotations", "managedfields")}
    if isinstance(value, list):
        return [strip_private(item) for item in value]
    return value


class ProviderSmoke:
    adapter_id = "codex"

    @property
    def dependency_cache(self):
        return "agentmoor-validation-cache:" + ISOLATED[self.adapter_id]["cache"]

    def __init__(self, probe):
        self.p = probe
        self.image = "agentmoor-provider:" + probe.cluster
        self.base_image = "agentmoor-provider-base:" + probe.cluster
        self.origin = "agentmoor." + CONTROL_NS + ".svc"
        self.model_origin = "model." + CONTROL_NS + ".svc"
        self.observed, self.observer_errors, self.seen_pods = {}, [], {}
        self.followers = {}
        self.lock, self.stop = threading.Lock(), threading.Event()
        self.result = {"status": "in_progress", "started_at_utc": now(),
                       "scope": "production sandbox provider / fixed native CLI / scripted private-CA TLS model",
                       "real_model_key_used": False, "scenarios": [], "limitations": [
                           "Single owned kind node with Calico and runsc/systrap; not production HA or arbitrary escape proof.",
                           "Model responses and report tools are synthetic fixtures; no live-model quality claim.",
                           "Finite pre-execution network canaries do not prove all possible destinations."]}

    def stage(self, value):
        self.result["stage"] = value
        print("SANDBOX_PROVIDER_STAGE " + json.dumps({"stage": value, "time_utc": now()}), flush=True)

    def kube(self, *args, namespace=CONTROL_NS, data=None, timeout=120):
        return self.p.run(*self.p.base, "-n", namespace, *args, data=data, timeout=timeout)

    def apply(self, *items):
        return self.p.apply({"apiVersion": "v1", "kind": "List", "items": list(items)})

    def prepare_tls(self):
        self.stage("verify_private_ca_and_server_leaf")
        private = self.p.directory / "provider-private"
        private.mkdir()
        self.cert, self.key = private / "cert.pem", private / "key.pem"
        self.ca = private / "ca.pem"
        ca_key, csr, leaf = private / "ca.key", private / "server.csr", private / "leaf.pem"
        self.p.run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-sha256",
                   "-subj", "/CN=AgentMoor fixture root CA", "-addext", "basicConstraints=critical,CA:TRUE",
                   "-addext", "keyUsage=critical,keyCertSign,cRLSign", "-addext", "subjectKeyIdentifier=hash", "-keyout", ca_key, "-out", self.ca)
        ca_key.chmod(0o600)
        self.p.run("openssl", "req", "-new", "-newkey", "rsa:2048", "-nodes", "-sha256",
                   "-subj", "/CN=" + self.origin, "-keyout", self.key, "-out", csr)
        self.key.chmod(0o600)
        extensions = private / "server-extensions.cnf"
        extensions.write_text("subjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid,issuer\nbasicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:" + self.origin + ",DNS:" + self.model_origin + ",IP:127.0.0.1\n")
        self.p.run("openssl", "x509", "-req", "-in", csr, "-CA", self.ca, "-CAkey", ca_key,
                   "-CAcreateserial", "-days", "1", "-sha256", "-extfile", extensions, "-out", leaf)
        self.p.run("openssl", "verify", "-x509_strict", "-purpose", "sslserver", "-CAfile", self.ca, leaf)
        self.cert.write_bytes(leaf.read_bytes() + self.ca.read_bytes())
        self.result["tls_chain"] = {"root_ca_sha256": sha(self.ca.read_bytes()), "server_leaf_sha256": sha(leaf.read_bytes()),
            "server_leaf_ca": False, "sslserver_chain_verified": True, "ca_private_key_mounted": False}
        self.model_key = private / "model-key"
        self.model_key.write_text("synthetic-upstream-" + os.urandom(24).hex())
        self.model_key.chmod(0o600)

    def build(self):
        self.stage("build_real_" + self.adapter_id + "_with_public_ca_only")
        relevant = ["cmd", "internal", "tests/kubernetes/sandbox_provider_smoke.py",
                    "tests/kubernetes/sandbox_provider_native.py", "tests/kubernetes/sandbox_provider_model.py",
                    "tests/kubernetes/sandbox_provider_chat.py",
                    "tests/kubernetes/sandbox_provider_messages.py",
                    "tests/kubernetes/sandbox_provider_generate.py",
                    "tests/kubernetes/gemini_journal.py",
                    "tests/kubernetes/kimi_journal.py",
                    "tests/kubernetes/copilot_journal.py", "tests/kubernetes/qwen_journal.py",
                    "tests/kubernetes/Dockerfile.qwen", "tests/kubernetes/install_qwen.py", "tests/kubernetes/install_assets.py",
                    "tests/kubernetes/sandbox_provider_skill.py", "tests/kubernetes/sandbox_provider_quota.py",
                    "tests/kubernetes/runtimes.py", "tests/saas_file_contract.py", "tests/kubernetes/contract.py",
                    "tests/kubernetes/skill_report_contract.py", "tests/kubernetes/Dockerfile", "tests/kubernetes/install_native.py", "tests/kubernetes/install_rg.py",
                    "tests/kubernetes/gvisor_security_probe.py", "tests/kubernetes/gvisor_probe.py"]
        require(not self.p.run("git", "-C", ROOT, "status", "--short", "--", *relevant).strip(),
                "commit implementation and provider fixtures before acceptance")
        self.result["source_commit"] = self.p.run("git", "-C", ROOT, "rev-parse", "HEAD").strip()
        self.result["fixture_sha256"] = {name: sha((ROOT / name).read_bytes()) for name in relevant if (ROOT / name).is_file()}
        if not hasattr(self, "ca"):
            self.prepare_tls()
        private = self.p.directory / "provider-private"
        context = self.p.directory / "provider-public-build"
        context.mkdir()
        shutil.copyfile(self.ca, context / "ca.crt")
        for name in ("sandbox_provider_native.py", "sandbox_provider_model.py", "sandbox_provider_chat.py", "sandbox_provider_messages.py", "sandbox_provider_generate.py", "gemini_journal.py", "kimi_journal.py", "copilot_journal.py", "qwen_journal.py", "runtimes.py"):
            shutil.copyfile(ROOT / "tests/kubernetes" / name, context / name)
        (context / "native-runtime.json").write_text(json.dumps({"adapter": self.adapter_id}))
        dockerfile = "\n".join(["FROM " + self.base_image, "USER 0:0",
            "COPY ca.crt /usr/local/share/ca-certificates/agentmoor-provider.crt",
            "COPY ca.crt /etc/agentmoor/gateway-ca.pem", "RUN update-ca-certificates",
            "RUN printf 'owned-readonly-sentinel\\n' > /etc/agentmoor/readonly-sentinel && chmod 666 /etc/agentmoor/readonly-sentinel",
            "COPY sandbox_provider_native.py sandbox_provider_model.py sandbox_provider_chat.py sandbox_provider_messages.py sandbox_provider_generate.py gemini_journal.py kimi_journal.py copilot_journal.py qwen_journal.py runtimes.py native-runtime.json /opt/test/",
            "RUN chmod 755 /opt/test/sandbox_provider_native.py", "USER 65532:65532", ""])
        (context / "Dockerfile").write_text(dockerfile)
        build_log = self.p.directory / "provider-image-build.log"
        with build_log.open("w") as stream:
            try:
                # Cache hints are an optimization, never the acceptance source.
                # COPY still hashes the exact current Go and fixture bytes.
                command = ["docker", "build", "-f", str(ROOT / ISOLATED[self.adapter_id].get("dockerfile", "tests/kubernetes/Dockerfile")),
                           "--build-arg", "AGENT=" + self.adapter_id, "-t", self.base_image, str(ROOT)]
                hinted = command[:2] + ["--cache-from", self.dependency_cache,
                    "--cache-from", "agentmoor-validation-cache:int79-e79066b-codex"] + command[2:]
                first = subprocess.run(hinted, stdout=stream, stderr=subprocess.STDOUT, timeout=900)
                if first.returncode:
                    stream.flush()
                    failed = build_log.read_bytes()
                    # A legacy Docker cache-import failure must not hide the
                    # build diagnostic. Retry this exact failure once without
                    # hints; all versions, files and assertions stay identical.
                    if b"failed to restore cached image" not in failed or b"failed to create cache image" not in failed:
                        raise subprocess.CalledProcessError(first.returncode, hinted)
                    self.result["cache_restore_recovery"] = {"first_exit_code": first.returncode,
                        "failed_log_sha256": sha(failed), "retry": "same build without cache hints"}
                    stream.write("\nRetrying legacy Docker cache restore failure without cache hints.\n")
                    stream.flush()
                    subprocess.run(command, stdout=stream, stderr=subprocess.STDOUT, check=True, timeout=900)
                self.p.run("docker", "tag", self.base_image, self.dependency_cache)
                self.result["dependency_cache"] = {"reference": self.dependency_cache,
                    "image_id": json.loads(self.p.run("docker", "image", "inspect", self.base_image))[0]["Id"],
                    "contains_test_ca": False, "contains_run_secrets": False}
                subprocess.run(["docker", "build", "-t", self.image, str(context)],
                               stdout=stream, stderr=subprocess.STDOUT, check=True, timeout=900)
            finally:
                stream.flush()
                self.result["build_log_sha256"] = sha(build_log.read_bytes())
                self.result["build_log_tail"] = build_log.read_text(errors="replace")[-16384:]
        self.result["docker_image_id"] = json.loads(self.p.run("docker", "image", "inspect", self.image))[0]["Id"]
        self.p.run("kind", "load", "docker-image", self.image, "--name", self.p.cluster, timeout=180)
        reference = "docker.io/library/" + self.image
        rows = [row.split() for row in self.p.node_run("ctr", "-n", "k8s.io", "images", "list").splitlines()]
        row, = [row for row in rows if row and row[0] == reference]
        require(re.fullmatch(r"sha256:[a-f0-9]{64}", row[2]), "missing actual containerd manifest identity")
        self.pinned_image = "docker.io/library/agentmoor-provider@" + row[2]
        self.p.node_run("ctr", "-n", "k8s.io", "images", "tag", reference, self.pinned_image)
        self.result["guest_image"] = self.pinned_image
        self.binary = self.p.directory / "agentmoor"
        self.p.run("go", "build", "-o", self.binary, "./cmd/agentmoor", timeout=180)
        self.platform = private / "platform"
        self.p.run(self.binary, "init", "--data", self.platform)

    def token(self, scope, *rights):
        args = [part for key, value in scope.items() for part in ("--" + key, value)]
        return self.p.run(self.binary, "issue", "--data", self.platform, *args, *rights).strip()

    def secret(self, name, files):
        self.kube("create", "secret", "generic", name,
                  *("--from-file=" + key + "=" + str(path) for key, path in files.items()))

    def configmap(self, name, data):
        self.apply({"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": name, "namespace": CONTROL_NS}, "data": data})

    def configure_storage(self):
        pass

    def platform_environment(self):
        return []

    def configure(self):
        self.stage("configure_restricted_guest_and_trusted_services")
        self.apply({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": GUEST_NS,
                    "labels": {"pod-security.kubernetes.io/enforce": "restricted", "pod-security.kubernetes.io/enforce-version": "v1.35"}}},
            network_policy(),
            {"apiVersion": "scheduling.k8s.io/v1", "kind": "PriorityClass", "metadata": {"name": "agentmoor-sandbox"}, "value": 0, "globalDefault": False, "preemptionPolicy": "Never"},
            {"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "sandbox-controller", "namespace": CONTROL_NS}},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": {"name": "sandbox-controller", "namespace": GUEST_NS}, "rules": [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get", "create", "delete", "patch"]}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": {"name": "sandbox-controller", "namespace": GUEST_NS}, "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "sandbox-controller"}, "subjects": [{"kind": "ServiceAccount", "name": "sandbox-controller", "namespace": CONTROL_NS}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": {"name": "turn-jobs", "namespace": CONTROL_NS}, "rules": [{"apiGroups": ["batch"], "resources": ["jobs"], "verbs": ["get", "create"]}]},
            {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": {"name": "turn-jobs", "namespace": CONTROL_NS}, "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "turn-jobs"}, "subjects": [{"kind": "ServiceAccount", "name": "sandbox-controller", "namespace": CONTROL_NS}]})
        # All memory/swap changes remain on this one proven-owned Docker node.
        owned = json.loads(self.p.run("docker", "inspect", self.p.node))[0]
        require(owned["Config"]["Labels"].get("io.x-k8s.kind.cluster") == self.p.cluster, "memory target is not owned")
        self.p.run("docker", "update", "--memory", str(4 << 30), "--memory-swap", str(4 << 30), self.p.node)
        self.result["node_memory"] = {name: self.p.node_run("cat", "/sys/fs/cgroup/" + name).strip() for name in ("memory.max", "memory.swap.max")}
        require(self.result["node_memory"] == {"memory.max": str(4 << 30), "memory.swap.max": "0"}, "node swap was not denied")
        self.result["actual_containerd"] = self.p.node_run("containerd", "--version").strip()
        self.result["containerd_service_exec_start"] = self.p.node_run("systemctl", "show", "containerd", "-p", "ExecStart").strip()
        self.secret("provider-tls", {"cert.pem": self.cert, "key.pem": self.key, "ca.pem": self.ca})
        self.secret("provider-model-auth", {"key": self.model_key})
        self.secret("provider-signing", {"signing.key": self.platform / "signing.key"})
        self.apply({"apiVersion": "v1", "kind": "Service", "metadata": {"name": "agentmoor", "namespace": CONTROL_NS}, "spec": {"selector": GATEWAY_LABEL, "ports": [{"name": "api", "port": 7401}, {"name": "gateway", "port": 7443}]}},
                   {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "model", "namespace": CONTROL_NS}, "spec": {"selector": {"app": "provider-model"}, "ports": [{"port": 8443}]}})
        service = json.loads(self.kube("get", "service", "agentmoor", "-o", "json"))
        self.gateway_ip = service["spec"]["clusterIP"]
        self.kube_ip = json.loads(self.kube("get", "service", "kubernetes", "-o", "json", namespace="default"))["spec"]["clusterIP"]
        self.scopes, allocations, jobs = {}, [], []
        for scenario in ("file", "skill", "no-skill", "text"):
            scope = {"tenant": "saas", "project": "reports", "runtime": scenario + "-job", "adapter": self.adapter_id}
            self.scopes[scenario] = scope
            config = {"scope": scope, "endpoint": "https://" + self.origin + ":7401", "workspace": "/run/task/work", "state_dir": "/run/task/state", "artifacts": "out", "execution_policy": "untrusted-isolated.v1", "isolated_provider": "kubernetes-gvisor.v1"}
            self.configmap(scenario + "-worker", {"worker.json": json.dumps(config)})
            credential = self.p.directory / (scenario + "-execute-token")
            credential.write_text(self.token(scope, "--execute"))
            credential.chmod(0o600)
            self.secret(scenario + "-execute", {"token": credential})
            jobs.append({"scope": scope, "pod_spec": self.worker_spec(scenario)})
            allocations.append({"execution": {"scope": scope, "namespace": GUEST_NS, "image": self.pinned_image,
                "runtime_class": "agentmoor-gvisor", "gateway_url": "https://" + self.origin + ":7443", "gateway_ip": self.gateway_ip,
                "gateway_ca_path": "/etc/agentmoor/gateway-ca.pem", "runtime_executable": "/opt/test/sandbox_provider_native.py", "model": ISOLATED[self.adapter_id]["model"],
                "file_tool": "" if scenario == "text" else "/opt/test/report_tool.py" if scenario == "file" else "/opt/test/skill_tool.py",
                "filesystem_class": "gvisor-overlay2-memory.v1", "cpu_millis": 1000, "memory_mib": 1024, "workspace_mib": 512, "temp_mib": 128},
                "model": {"upstream_url": "https://" + self.model_origin + ":8443" + ISOLATED[self.adapter_id]["model_path"], "api_key_file": "/model-auth/key", "ca_file": "/tls/ca.pem", "max_requests": 32, "max_input_bytes": 8388608, "max_output_bytes": 8388608, "per_request_output_bytes": 524288, "concurrency": 1, "max_output_tokens": 2048}})
        self.configmap("provider-config", {"sandbox.json": json.dumps({"version": "sandbox-deployment.v1", "network_policy": "gateway-only.v1", "gateway_listen": "0.0.0.0:7443", "kubernetes": {}, "profiles": allocations}), "profiles.json": json.dumps(jobs)})
        security = {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532}
        self.apply({"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "provider-model", "namespace": CONTROL_NS, "labels": {"app": "provider-model"}}, "spec": {"automountServiceAccountToken": False, "restartPolicy": "Never", "securityContext": security,
            "containers": [{"name": "model", "image": self.image, "imagePullPolicy": "Never", "command": ["python3", "/opt/test/sandbox_provider_model.py", "--tls-cert", "/model-tls/cert.pem", "--tls-key", "/model-tls/key.pem", "--upstream-key-file", "/model-auth/key", "--adapter", self.adapter_id], "resources": {"limits": {"memory": "256Mi", "cpu": "500m"}}, "volumeMounts": [{"name": "tls", "mountPath": "/model-tls", "readOnly": True}, {"name": "auth", "mountPath": "/model-auth", "readOnly": True}]}], "volumes": [{"name": "tls", "secret": {"secretName": "provider-tls"}}, {"name": "auth", "secret": {"secretName": "provider-model-auth"}}]}})
        mounts = [{"name": n, "mountPath": p, "readOnly": n != "data"} for n, p in (("data", "/data"), ("tls", "/tls"), ("auth", "/model-auth"), ("signing", "/signing"), ("config", "/configuration"))]
        self.configure_storage()
        self.platform_manifest = {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "agentmoor", "namespace": CONTROL_NS, "labels": GATEWAY_LABEL}, "spec": {"serviceAccountName": "sandbox-controller", "restartPolicy": "Never", "securityContext": security,
            "initContainers": [{"name": "signing", "image": self.image, "imagePullPolicy": "Never", "command": ["python3", "-c", "from pathlib import Path; p=Path('/data/signing.key'); p.write_bytes(Path('/signing/signing.key').read_bytes()); p.chmod(0o600)"], "volumeMounts": mounts}],
            "containers": [{"name": "api", "image": self.image, "imagePullPolicy": "Never", "command": ["agentmoor", "serve", "--data", "/data", "--listen", "0.0.0.0:7401", "--tls-cert", "/tls/cert.pem", "--tls-key", "/tls/key.pem", "--sandbox-config", "/configuration/sandbox.json", "--turn-jobs", "/configuration/profiles.json"], "resources": {"limits": {"memory": "512Mi", "cpu": "1"}}, "volumeMounts": mounts}],
            "volumes": [{"name": "data", "emptyDir": {}}, {"name": "tls", "secret": {"secretName": "provider-tls"}}, {"name": "auth", "secret": {"secretName": "provider-model-auth"}}, {"name": "signing", "secret": {"secretName": "provider-signing"}}, {"name": "config", "configMap": {"name": "provider-config"}}]}}
        self.platform_manifest["spec"]["containers"][0]["env"] = self.platform_environment()
        self.platform_manifest["spec"]["containers"][0]["readinessProbe"] = {
            "tcpSocket": {"port": 7401}, "periodSeconds": 1, "timeoutSeconds": 1}
        self.apply(self.platform_manifest)
        self.p.wait_ready(CONTROL_NS, "provider-model")
        self.p.wait_ready(CONTROL_NS, "agentmoor")

    def worker_spec(self, scenario):
        return {"automountServiceAccountToken": False, "restartPolicy": "Never", "securityContext": {"runAsNonRoot": True, "runAsUser": 65532, "fsGroup": 65532},
            "containers": [{"name": "worker", "image": self.image, "imagePullPolicy": "Never", "command": ["agentmoor", "run-task", "--config", "/config/worker.json"], "env": [{"name": "AGENTMOOR_TOKEN_FILE", "value": "/access/token"}], "resources": {"limits": {"memory": "512Mi", "cpu": "1"}},
                "volumeMounts": [{"name": "work", "mountPath": "/run/task"}, {"name": "access", "mountPath": "/access", "readOnly": True}, {"name": "config", "mountPath": "/config", "readOnly": True}]}],
            "volumes": [{"name": "work", "emptyDir": {}}, {"name": "access", "secret": {"secretName": scenario + "-execute"}}, {"name": "config", "configMap": {"name": scenario + "-worker"}}]}

    def launch(self, scenario):
        name = scenario + "-produce"
        self.apply({"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": name, "namespace": CONTROL_NS}, "spec": {"backoffLimit": 0, "activeDeadlineSeconds": 900, "template": {"spec": self.worker_spec(scenario)}}})
        return name

    def observe(self):
        while not self.stop.wait(.2):
            try:
                pods = json.loads(self.kube("get", "pods", "-l", "app.kubernetes.io/name=agentmoor-sandbox", "-o", "json", namespace=GUEST_NS, timeout=10))["items"]
                for pod in pods:
                    uid = pod["metadata"]["uid"]
                    with self.lock:
                        self.seen_pods[uid] = {"pod": redact_pod(pod), "annotation_keys": sorted(pod.get("metadata", {}).get("annotations", {}))}
                        if uid in self.observed:
                            continue
                    if pod.get("status", {}).get("phase") != "Running":
                        continue
                    if uid not in self.followers:
                        path = self.p.directory / ("guest-" + uid + ".log")
                        stream = path.open("wb")
                        process = subprocess.Popen([*self.p.base, "-n", GUEST_NS, "logs", "--follow", "--timestamps", pod["metadata"]["name"]], stdout=stream, stderr=subprocess.STDOUT)
                        self.followers[uid] = (path, stream, process)
                    runtime = self.p.runtime(GUEST_NS, pod["metadata"]["name"])
                    evidence = {"pod": redact_pod(pod), "runtime": strip_private(runtime)}
                    require("sbx1." not in json.dumps(evidence), "runtime evidence contains a capability")
                    with self.lock:
                        self.observed[uid] = evidence
            except Exception as error:
                with self.lock:
                    self.observer_errors.append(str(error))

    def deleted(self, counter):
        name = counter["pod"]
        require(counter["count"] == 1 and counter["rlimit_nproc"] == [64, 64], "native CLI re-executed or lacks its fixed process hard limit")
        until = time.monotonic() + 10
        while time.monotonic() < until:
            with self.lock:
                records = [row for row in self.observed.values() if row["pod"]["metadata"]["name"] == name]
            if records:
                break
            time.sleep(.2)
        require(len(records) == 1, "no real CRI/Sentry observation for the completed native Pod")
        row = records[0]
        missing = subprocess.run([*self.p.base, "-n", GUEST_NS, "get", "pod", name], capture_output=True, text=True)
        require(missing.returncode and "NotFound" in missing.stderr, "completed guest Pod still exists")
        until = time.monotonic() + 60
        while time.monotonic() < until:
            processes = self.p.node_run("ps", "-eo", "pid,stat,comm,args")
            live = [line for line in processes.splitlines() if row["runtime"]["sandbox_id"] in line and
                    any(value in line for value in ("runsc-sandbox", "runsc-gofer", "containerd-shim-runsc"))]
            cri = json.loads(self.p.node_run("crictl", "pods", "--namespace", GUEST_NS, "-o", "json"))
            retained = [item for item in cri["items"] if item["metadata"]["uid"] == row["pod"]["metadata"]["uid"]]
            ready = [item for item in retained if item.get("state") == "SANDBOX_READY"]
            if not live and not ready:
                return {"pod_uid": row["pod"]["metadata"]["uid"], "pod_name": name, "counter": counter,
                        "deleted": True, "no_live_sentry": True, "no_live_gofer_or_shim": True, "no_ready_cri": True,
                        "stopped_cri_history": [{key: item.get(key) for key in ("id", "state")} for item in retained]}
            time.sleep(.2)
        self.result.setdefault("cleanup_failures", []).append({"pod_uid": row["pod"]["metadata"]["uid"], "live_processes": live, "ready_cri": strip_private(ready)})
        raise RuntimeError("deleted guest retained a live runtime process or Ready CRI sandbox")

    def scenario(self, endpoint, scenario):
        self.stage(scenario + "_three_real_isolated_rounds")
        scope = self.scopes[scenario]
        context = ssl.create_default_context(cafile=str(self.ca))
        directory = self.p.directory / (scenario + "-business")
        directory.mkdir()
        catalog = IsolatedSkillCatalog(endpoint, self.token(scope, "--write"), context,
                                       self.gateway_ip + ":7401", self.kube_ip + ":443") if scenario == "skill" else None
        if catalog:
            configuration = json.loads(self.kube("get", "configmap", scenario + "-worker", "-o", "json"))["data"]
            worker = json.loads(configuration["worker.json"])
            worker["skill_pins"] = [catalog.pin]
            self.configmap(scenario + "-worker", {"worker.json": json.dumps(worker)})
        cls = SkillReportClient if catalog else FileReportClient
        options = {"catalog": catalog} if catalog else {}
        options["native_file_check"] = native_file_check(
            self.adapter_id, expected_skill_manifest=catalog.members["SKILL.md"] if catalog else None,
            expected_skill_members=tuple(catalog.members) if catalog else None)
        client = cls(endpoint, self.token(scope, "--submit"), scope["runtime"], context, **options)
        self.launch(scenario)
        client.submit()
        client.await_result(seconds=240)
        row = json.loads(client.request("GET", client.route))
        cp = json.loads(client.request("GET", client.route + "/checkpoint"))
        session, marker = cp["session_id"], None
        deliveries, rounds, isolation_proofs = [], [], []
        newer = None
        for operation in ("produce", "revise", "audit"):
            turn = ""
            if operation != "produce":
                message = "Revise the saved report by appending a west refund of 9 cents." if operation == "revise" else "Audit the saved report and the restored workspace marker."
                turn = client.ask(session, message)
                row, _ = client.answer(turn, seconds=240)
                require(row["parent"] == cp, "follow-up did not use frozen successful checkpoint")
            marker, delivery = client.observe(row, session, operation, marker)
            deliveries.append((turn, delivery))
            workspace = client.archive(client.refs(row)["workspace"])
            counter = json.loads(workspace[".agentmoor-native-count.json"])
            rounds.append({"operation": operation, **self.deleted(counter), "artifact": delivery[0]})
            if catalog:
                proof = catalog.verify_proof(workspace[PROOF_PATH])
                if self.adapter_id == "qwen-code":
                    require(proof["model_env_present"] is False,
                            "Qwen report tool inherited a model key environment variable")
                isolation_proofs.append(proof)
            if operation != "audit":
                client.ingest(row, delivery, directory, self.ca, fail_write=operation == "revise")
            cp = json.loads(client.request("GET", client.route + "/checkpoint"))
            if catalog and operation == "produce":
                newer = catalog.advance()
        require(len({round["pod_uid"] for round in rounds}) == 3 and len({round["counter"]["nonce"] for round in rounds}) == 3, "native rounds reused a Pod or execution nonce")
        client.verify_stored(deliveries, directory)
        result = {"scenario": scenario, "rounds": rounds, "session_sha256": sha(session.encode()), "business_rows": 2, "checkpoint": cp}
        if catalog:
            require(catalog.request("GET", catalog.pin["source"]["content_path"]) == catalog.original, "old Skill package changed")
            result.update(skill_pin=catalog.pin, newer_unselected_skill=newer)
            require(len({proof["probe_nonce"] for proof in isolation_proofs}) == 3, "Skill code did not run freshly in every Pod")
            result.update(isolation_proofs=isolation_proofs,
                          skill_member_sha256={name: sha(raw) for name, raw in catalog.members.items()})
        self.result["scenarios"].append(result)
        return client, cp, marker, deliveries, directory

    def text_round_complete(self, operation, client, assets, checkpoint):
        pass

    def missing_skill(self, endpoint):
        self.stage("missing_pin_real_native_tool_failure")
        context = ssl.create_default_context(cafile=str(self.ca))
        scope = self.scopes["no-skill"]
        client = FileReportClient(endpoint, self.token(scope, "--submit"), scope["runtime"], context)
        before = self.kube("logs", "provider-model").count("SKILL_MODEL produce failed")
        self.launch("no-skill")
        client.submit()
        counter = None
        until = time.monotonic() + 240
        while time.monotonic() < until:
            row = json.loads(client.request("GET", client.route))
            if row["state"] not in ("queued", "running"):
                break
            if counter is None:
                pods = json.loads(self.kube("get", "pods", "-l", "app.kubernetes.io/name=agentmoor-sandbox", "-o", "json", namespace=GUEST_NS))["items"]
                for pod in pods:
                    if pod.get("status", {}).get("phase") != "Running":
                        continue
                    try:
                        raw = self.kube("exec", pod["metadata"]["name"], "--", "python3", "-c",
                            "import json;from pathlib import Path;p=Path('/run/guest/run/workspace/.agentmoor-native-count.json');print(p.read_text() if p.is_file() else 'null')", namespace=GUEST_NS)
                        counter = json.loads(raw)
                    except RuntimeError:
                        continue
            time.sleep(.15)
        require(row["state"] == "failed" and not row.get("assets") and not row.get("skills"), "missing Skill pin published a successful result")
        require(counter is not None, "missing-pin rejection lacks an actual native invocation")
        try:
            client.request("GET", client.route + "/checkpoint")
        except urllib.error.HTTPError as error:
            require(error.code == 409, "missing-pin failure returned an unexpected checkpoint response")
        else:
            raise RuntimeError("missing-pin failure created a successful checkpoint")
        after = self.kube("logs", "provider-model").count("SKILL_MODEL produce failed")
        require(after == before + 1, "missing-pin control never returned a real native tool failure to the model")
        self.result["missing_skill"] = {"state": row["state"], "success_assets": 0, "checkpoint_created": False,
            "native_tool_failure_observed": True, **self.deleted(counter)}

    def text_scenario(self, endpoint):
        self.stage("text_three_real_isolated_rounds")
        scope = self.scopes["text"]
        context = ssl.create_default_context(cafile=str(self.ca))
        client = ReportClient(endpoint, self.token(scope, "--submit"), scope["runtime"], context)
        # Reuse only public fixed-asset download/archive helpers; no file tool
        # or managed Skill is configured for this independent text profile.
        assets = FileReportClient(endpoint, client.token, scope["runtime"], context)
        self.launch("text")
        client.submit()
        client.await_result(seconds=240)
        row = json.loads(client.request("GET", client.route))
        cp = json.loads(client.request("GET", client.route + "/checkpoint"))
        session = cp["session_id"]
        nonce, check = secrets.token_hex(12), secrets.token_hex(12)
        expected = {"totals_cents": {client.region: client.amount - 7, "west": 31}}
        steps = [("initial", "", expected),
                 ("confirmation", "Repeat the totals from the original CSV. Confirmation " + nonce,
                  {**expected, "confirmation": nonce}),
                 ("recall", "Recall the last confirmation and totals. Check " + check,
                  {**expected, "confirmation": nonce, "check": check})]
        rounds, frozen = [], []
        for operation, message, answer in steps:
            if message:
                turn = client.ask(session, message)
                row, reply = client.answer(turn, seconds=240)
                require(reply == answer and row["parent"] == cp, "text follow-up lost original totals, confirmation or frozen parent")
            refs = {kind: next(ref for ref in row["assets"] if ref["kind"] == kind)
                    for kind in ("workspace", "session")}
            refs["artifact"] = client.primary(row)
            require(json.loads(assets.download(refs["artifact"])) == answer, "text report failed independent business verification")
            archive = assets.archive(refs["workspace"])
            counter = json.loads(archive[".agentmoor-native-count.json"])
            native_text_check(self.adapter_id, assets.download(refs["session"]), session)
            rounds.append({"operation": operation, "task_id": row["id"], "turn_id": row.get("turn_id", ""),
                           "execution_policy": row.get("execution_policy"), "assets": row["assets"], "answer": answer,
                           "native_session_sha256": sha(session.encode()), **self.deleted(counter)})
            frozen.extend((ref, assets.download(ref)) for ref in row["assets"])
            cp = json.loads(client.request("GET", client.route + "/checkpoint"))
            require(cp["session_id"] == session, "text checkpoint changed native Session ID")
            self.text_round_complete(operation, client, assets, cp)
        require(len({r["pod_uid"] for r in rounds}) == 3 and len({r["counter"]["nonce"] for r in rounds}) == 3,
                "text turns reused a native execution Pod or nonce")
        for ref, raw in frozen:
            require(assets.download(ref) == raw, "later text turns changed an immutable old version")
        self.result["scenarios"].append({"scenario": "text", "rounds": rounds,
            "session_sha256": sha(session.encode()), "checkpoint": cp, "file_tool_configured": False,
            "skill_pins_configured": False, "immutable_downloads_rechecked": len(frozen)})

    def cancel_file(self, client, cp, marker, deliveries, directory):
        self.stage("cancel_active_native_tool_and_recover_old_checkpoint")
        session = cp["session_id"]
        turn = client.ask(session, "Hold the report tool until cancelled.")
        until = time.monotonic() + 90
        counter = None
        while time.monotonic() < until:
            pods = json.loads(self.kube("get", "pods", "-l", "app.kubernetes.io/name=agentmoor-sandbox", "-o", "json", namespace=GUEST_NS))["items"]
            for pod in pods:
                if pod.get("status", {}).get("phase") != "Running":
                    continue
                # Only an injected synchronization marker and execution count
                # are read through Kubernetes. Business data stays on HTTP.
                try:
                    observed = self.kube("exec", pod["metadata"]["name"], "--", "python3", "-c",
                        "import json;from pathlib import Path;p=Path('/run/guest/run/workspace');print(json.dumps(json.loads((p/'.agentmoor-native-count.json').read_bytes()) if (p/'.hold-started').is_file() else None))",
                        namespace=GUEST_NS)
                except RuntimeError:
                    continue
                if json.loads(observed):
                    counter = json.loads(observed)
                    break
            if counter:
                break
            time.sleep(.4)
        require(counter is not None, "native MCP report never reached its active hold")
        start = time.monotonic()
        accepted = json.loads(client.request("POST", client.route + "/turns/" + turn + "/cancel"))
        require(accepted["state"] == "cancelling", "cancellation skipped its active acknowledgement")
        until = start + 25
        while time.monotonic() < until:
            stopped = json.loads(client.request("GET", client.route + "/turns/" + turn))
            if stopped["state"] == "cancelled":
                break
            time.sleep(.3)
        require(stopped["state"] == "cancelled" and not stopped.get("assets"), "cancelled task retained success assets or failed to stop")
        cancel_seconds = round(time.monotonic() - start, 3)
        require(json.loads(client.request("GET", client.route + "/checkpoint")) == cp, "cancellation advanced the old checkpoint")
        receipt = self.deleted(counter)
        client.verify_stored(deliveries, directory)
        recovered_turn = client.ask(session, "Audit the saved report after cancellation.")
        recovered, _ = client.answer(recovered_turn, seconds=240)
        require(recovered["parent"] == cp, "new UUID did not restore the old successful checkpoint")
        _, delivery = client.observe(recovered, session, "audit", marker, expected_operations=["produce", "revise", "audit", "audit"])
        archive = client.archive(client.refs(recovered)["workspace"])
        require("unpublished-draft.txt" not in archive and ".hold-started" not in archive, "cancelled local files leaked into recovery")
        recovery = self.deleted(json.loads(archive[".agentmoor-native-count.json"]))
        deliveries.append((recovered_turn, delivery))
        client.verify_stored(deliveries, directory)
        self.result["file_cancellation"] = {"turn_id": turn, "cancel_seconds": cancel_seconds,
            "checkpoint_preserved": True, "cancelled": receipt, "recovery": recovery, "unpublished_files_restored": False}

    def lose_file_guest(self, client, _cp, marker, deliveries, directory):
        self.stage("lose_exact_active_guest_uid_without_saas_cancellation")
        cp = json.loads(client.request("GET", client.route + "/checkpoint"))
        session = cp["session_id"]
        message = "Hold the report tool for an injected guest loss."
        turn = client.ask(session, message)
        counter, pod = None, None
        until = time.monotonic() + 90
        while time.monotonic() < until:
            pods = json.loads(self.kube("get", "pods", "-l", "app.kubernetes.io/name=agentmoor-sandbox", "-o", "json", namespace=GUEST_NS))["items"]
            require(len(pods) <= 1, "loss injection found multiple live execution owners")
            for candidate in pods:
                if candidate.get("status", {}).get("phase") != "Running":
                    continue
                try:
                    raw = self.kube("exec", candidate["metadata"]["name"], "--", "python3", "-c",
                        "import json;from pathlib import Path;p=Path('/run/guest/run/workspace');print(json.dumps(json.loads((p/'.agentmoor-native-count.json').read_bytes()) if (p/'.hold-started').is_file() else None))", namespace=GUEST_NS)
                except RuntimeError:
                    continue
                counter = json.loads(raw)
                if counter:
                    pod = candidate
                    break
            if pod:
                break
            time.sleep(.4)
        require(pod is not None and counter["pod"] == pod["metadata"]["name"], "loss injection did not observe the active native tool")
        uid, name = pod["metadata"]["uid"], pod["metadata"]["name"]
        with self.lock:
            require(uid in self.observed, "loss target lacks an actual running CRI/Sentry observation")
        active = json.loads(client.request("GET", client.route + "/turns/" + turn))
        require(active["state"] == "running" and active["parent"] == cp and not active.get("assets"), "loss target was not the active original turn")
        # This actor uses only this owned cluster's private client certificate.
        # UID preconditions prevent deleting any replacement with the same name.
        actor = PrivateKubernetesAPI(self.p)
        path = "/api/v1/namespaces/" + GUEST_NS + "/pods/" + name
        body = json.dumps({"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": {"uid": uid}, "gracePeriodSeconds": 0}).encode()
        request = urllib.request.Request(actor.origin + path, data=body, method="DELETE", headers={"Content-Type": "application/json"})
        with actor.opener.open(request, timeout=15) as response:
            require(response.status in (200, 202), "exact guest UID deletion failed")
            response.read(1 << 20)  # Never save the API's capability-bearing Pod body.
        until = time.monotonic() + 30
        while time.monotonic() < until:
            failed = json.loads(client.request("GET", client.route + "/turns/" + turn))
            if failed["state"] not in ("queued", "running"):
                break
            time.sleep(.3)
        require(failed["state"] == "failed" and not failed.get("assets") and failed["deadline"] == active["deadline"], "lost guest was retried, extended or published as success")
        require(json.loads(client.request("GET", client.route + "/checkpoint")) == cp, "lost guest advanced checkpoint")
        lost = self.deleted(counter)
        with self.lock:
            before = set(self.observed)
        for _ in range(2):
            require(json.loads(client.request("PUT", client.route + "/turns/" + turn, {"session_id": session, "message": message})) == failed, "old UUID recreated or changed its failed execution")
        time.sleep(2.2)
        require(not json.loads(self.kube("get", "pods", "-l", "app.kubernetes.io/name=agentmoor-sandbox", "-o", "json", namespace=GUEST_NS))["items"], "old UUID created another guest")
        with self.lock:
            require(set(self.observed) == before, "old UUID performed another native execution")
        recovered_turn = client.ask(session, "Audit the saved report after the guest Pod disappeared.")
        recovered, _ = client.answer(recovered_turn, seconds=240)
        require(recovered["parent"] == cp, "fresh UUID did not resume the last successful state")
        operations = ["produce", "revise"] + ["audit"] * (len(deliveries) - 1)
        _, delivery = client.observe(recovered, session, "audit", marker, expected_operations=operations)
        archive = client.archive(client.refs(recovered)["workspace"])
        require("unpublished-draft.txt" not in archive and ".hold-started" not in archive, "lost local changes entered the restored checkpoint")
        recovery = self.deleted(json.loads(archive[".agentmoor-native-count.json"]))
        deliveries.append((recovered_turn, delivery))
        client.verify_stored(deliveries, directory)
        self.result["guest_loss"] = {"turn_id": turn, "delete_precondition_uid": uid, "lost": lost,
            "original_deadline": active["deadline"], "original_uuid_replays": 2, "replacement_guests_after_replay": 0,
            "checkpoint_preserved": True, "unpublished_files_restored": False, "recovery": recovery}

    def execute(self, scenarios):
        self.build()
        self.configure()
        observer = threading.Thread(target=self.observe, daemon=True)
        observer.start()
        try:
            with forward(self.p.base, CONTROL_NS) as endpoint:
                for scenario in scenarios:
                    if scenario == "text":
                        self.text_scenario(endpoint)
                        continue
                    state = self.scenario(endpoint, scenario)
                    if scenario == "skill":
                        self.missing_skill(endpoint)
                    if scenario == "file":
                        self.cancel_file(*state)
                        self.lose_file_guest(*state)
        finally:
            self.stop.set()
            observer.join(timeout=15)
            self.result["guest_logs"] = {}
            for uid, (path, stream, process) in self.followers.items():
                if process.poll() is None:
                    process.terminate()
                try:
                    process.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=3)
                stream.close()
                self.result["guest_logs"][uid] = path.read_text(errors="replace")[-131072:]
            with self.lock:
                self.result["running_guest_observations"] = list(self.observed.values())
                self.result["seen_guest_pods"] = list(self.seen_pods.values())
                self.result["observer_errors"] = self.observer_errors[-10:]
        self.result["status"] = "passed"

    def diagnostics(self):
        try:
            pods = json.loads(self.kube("get", "pods", "-o", "json", namespace=GUEST_NS))
            self.result["failure_guest_pods"] = [{"pod": redact_pod(pod), "annotation_keys": sorted(pod.get("metadata", {}).get("annotations", {}))} for pod in pods["items"]]
            workers = json.loads(self.kube("get", "pods", "-o", "json"))["items"]
            workers = [pod for pod in workers if pod.get("metadata", {}).get("labels", {}).get("job-name")]
            self.result["failure_worker_pods"] = [redact_pod(pod) for pod in workers]
            for pod in workers:
                text = self.kube("logs", pod["metadata"]["name"], "--all-containers=true", "--tail=100")
                require("sbx1." not in text, "worker diagnostics contain a capability")
                self.result.setdefault("logs", {})[pod["metadata"]["name"]] = text
        except Exception as error:
            self.result.setdefault("diagnostic_errors", []).append(str(error))
        for namespace, name in ((CONTROL_NS, "agentmoor"), (CONTROL_NS, "provider-model")):
            try:
                text = self.kube("logs", name, "--all-containers=true", "--tail=100", namespace=namespace)
                require("sbx1." not in text and self.model_key.read_text() not in text, "diagnostics contain a secret")
                self.result.setdefault("logs", {})[name] = text
            except Exception as error:
                self.result.setdefault("diagnostic_errors", []).append(str(error))

    def clean(self):
        for image in (self.image, self.base_image):
            subprocess.run(["docker", "image", "rm", image], capture_output=True, text=True, timeout=60)
            remaining = subprocess.run(["docker", "image", "inspect", image], capture_output=True, text=True)
            require(remaining.returncode != 0, "owned provider image tag remains after cleanup")
        self.result["provider_image_tags_removed"] = True
        if "dependency_cache" in self.result:
            cache = json.loads(self.p.run("docker", "image", "inspect", self.dependency_cache))[0]
            require(cache["Id"] == self.result["dependency_cache"]["image_id"], "dependency cache identity changed")
            self.result["dependency_cache"]["retained"] = True


def main(smoke_factory=ProviderSmoke, scenario_choices=("file", "skill", "both", "text", "all"), default_scenario="file"):
    os.chdir(ROOT)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", choices=ISOLATED, default="codex")
    parser.add_argument("--bundle", type=Path)
    parser.add_argument("--calico-manifest", type=Path)
    parser.add_argument("--containerd-cache", type=Path, default=os.environ.get("GVISOR_SECURITY_CONTAINERD_CACHE"))
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--scenario", choices=scenario_choices, default=default_scenario)
    options = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="agentmoor-provider-") as directory:
        probe = SecurityProbe(Path(directory), options.bundle, options.calico_manifest, containerd_cache=options.containerd_cache)
        smoke = smoke_factory(probe)
        smoke.adapter_id = options.agent
        smoke.result["adapter"] = options.agent
        code = 1
        try:
            smoke.prepare_tls()
            probe.prepare()
            probe.setup()
            scenarios = ("file", "skill", "text") if options.scenario == "all" else ("file", "skill") if options.scenario == "both" else (options.scenario,)
            smoke.execute(scenarios)
            code = 0
        except Exception as error:
            smoke.result["status"] = "failed"
            smoke.result["failure"] = {"type": type(error).__name__, "message": str(error)}
            smoke.diagnostics()
        finally:
            try:
                probe.clean_security()
                smoke.clean()
                smoke.result["cleanup"] = probe.security["cleanup"]
            except Exception as error:
                smoke.result["status"], code = "failed", 1
                smoke.result["cleanup_error"] = str(error)
            smoke.result["runtime_setup"] = probe.result
            smoke.result["cni_setup"] = probe.security
            smoke.result["finished_at_utc"] = now()
            result, redactions = safe_evidence(smoke.result)
            if redactions:
                code = 1
            options.output.write_text(json.dumps(result, indent=2, sort_keys=True) + "\n")
            print("SANDBOX_PROVIDER_RESULT " + json.dumps({key: value for key, value in result.items() if key not in ("runtime_setup", "cni_setup", "running_guest_observations")}, sort_keys=True), flush=True)
        return code


if __name__ == "__main__":
    raise SystemExit(main())
