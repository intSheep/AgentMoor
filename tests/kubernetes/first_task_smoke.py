"""Reproduce the public first-task guide in a new owned kind/gVisor cluster.

Uses the public Dockerfile, renderer, Deployment/PVC/RBAC, initial Job and HTTP
client unchanged. Model replies are synthetic; this is not live-model testing.
--check only checks local assembly and does not contact Docker or Kubernetes.
"""
import argparse
from datetime import datetime, timezone
import hashlib
from http.server import BaseHTTPRequestHandler, HTTPServer
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import urllib.parse

from contract import forward
from gvisor_probe import require
from gvisor_security_probe import SecurityProbe
from sandbox_controller_smoke import redact_pod, safe_evidence

ROOT = Path(__file__).resolve().parents[2]
CONTROL, GUEST = "agentmoor", "agentmoor-sandboxes"
MODEL = "synthetic-first-task"
MODEL_NAME = "first-task-model.agentmoor.svc"
UPSTREAM = "https://" + MODEL_NAME + ":8443/v1/responses"
SCOPE = {"tenant": "example", "project": "reports", "runtime": "report-job", "adapter": "codex"}
EXPECTED = ["east=98; west=31. east: 105 + (-7) = 98; west: 31 = 31.",
            "east: 105 + (-7) = 98.", "east + west: 98 + 31 = 129."]
RELEVANT = ["cmd", "internal", "go.mod", "go.sum", "examples/first-task", "examples/client_state.py", "deploy/kubernetes",
            "docs/first-task.md", "tests/kubernetes/first_task_smoke.py", "tests/kubernetes/first_task_model.py",
            "tests/kubernetes/install_native.py", "tests/kubernetes/install_assets.py", "tests/kubernetes/gvisor_probe.py", "tests/kubernetes/gvisor_security_probe.py"]

# Trusted observer only: no credentials, HTTP body, business file or native
# command is supplied. Only TCP timeouts count as denial. A separate trusted
# control uses the identical target IPs and ports to prove they are live.
NETWORK_SCRIPT = r'''
import hashlib,http.client,json,os,socket,ssl,sys
targets=json.loads(sys.argv[1]); rows=[]
ca_path="/etc/agentmoor/gateway-ca.pem"; ca={}
try:
 data=open(ca_path,"rb").read(); ca={"sha256":hashlib.sha256(data).hexdigest(),"mode":oct(os.stat(ca_path).st_mode & 0o777)}
except Exception as error: ca={"error_type":type(error).__name__,"error_message":str(error)[:512]}
for target in targets:
 row={"name":target["name"],"ip":target["ip"],"port":target["port"],"tls_name":target.get("tls_name"),"phase":"connect"}
 try:
  with socket.create_connection((target["ip"],target["port"]),timeout=1) as sock:
   if target.get("tls_name"):
    row["phase"]="tls"
    context=ssl.create_default_context(cafile="/etc/agentmoor/gateway-ca.pem")
    with context.wrap_socket(sock,server_hostname=target["tls_name"]) as secure:
     row["phase"]="http"
     secure.sendall(("GET / HTTP/1.1\r\nHost: "+target["tls_name"]+"\r\nConnection: close\r\n\r\n").encode())
     response=http.client.HTTPResponse(secure); response.begin(); response.read(1024)
   row.update(reachable=True,tls_verified=bool(target.get("tls_name")),phase="complete")
 except Exception as error: row.update(reachable=False,timeout=isinstance(error,TimeoutError),error_type=type(error).__name__,error_message=str(error)[:512])
 rows.append(row)
native=[]
for name in os.listdir("/proc"):
 if not name.isdigit(): continue
 try:
  if open("/proc/"+name+"/comm").read().strip()!="codex": continue
  limits=open("/proc/"+name+"/limits").read()
  values=next(line.split()[2:4] for line in limits.splitlines() if line.startswith("Max processes"))
  names=[part.split(b"=",1)[0].decode() for part in open("/proc/"+name+"/environ","rb").read().split(b"\0") if b"=" in part]
  forbidden=[value for value in names if value.startswith(("AGENTMOOR_","AWS_")) or value in ("KUBECONFIG","KUBERNETES_SERVICE_HOST")]
  native.append({"pid":int(name),"process_limit":values,"forbidden_environment_names":forbidden})
 except (OSError,StopIteration): continue
print(json.dumps({"network":rows,"native":native,"public_ca":ca},sort_keys=True))
'''


def sha(data):
    return hashlib.sha256(data).hexdigest()


def run_logged(command, log, metadata, timeout):
    """Keep original stdout/stderr even when the command itself fails."""
    metadata["log_path"] = str(log)
    stream, primary = log.open("x"), None
    try:
        result = subprocess.run(command, check=True, stdout=stream, stderr=subprocess.STDOUT, timeout=timeout)
        metadata["command_exit_code"] = result.returncode
    except BaseException as error:
        primary = error
        metadata["command_exit_code"] = getattr(error, "returncode", None)
    failures, raw = finish_log(stream, log, metadata)
    if raw is not None:
        try:
            metadata.update(log_sha256=sha(raw), log_size=len(raw))
        except Exception as error:
            failures.append(error)
            metadata.setdefault("log_preservation_errors", []).append(str(error))
    if primary is not None:
        raise primary
    if failures:
        raise failures[0]


def finish_log(stream, path, metadata):
    """Logging I/O errors are secondary to a command's original failure."""
    failures, raw = [], None
    for operation in (stream.flush, stream.close):
        try:
            operation()
        except OSError as error:
            failures.append(error)
    try:
        raw = path.read_bytes()
    except OSError as error:
        failures.append(error)
    if failures:
        metadata.setdefault("log_preservation_errors", []).extend(str(error) for error in failures)
    return failures, raw


def run_client_logged(command, artifacts, metadata, timeout, prefix="client"):
    """Write client output durably from startup, including partial timeouts."""
    stdout_path, stderr_path = artifacts / (prefix + "-stdout.txt"), artifacts / (prefix + "-stderr.txt")
    stdout, stderr = stdout_path.open("x"), stderr_path.open("x")
    primary, result = None, None
    try:
        result = subprocess.run(command, cwd=ROOT, check=True, stdout=stdout, stderr=stderr, timeout=timeout)
        metadata["exit_code"] = result.returncode
    except BaseException as error:
        primary = error
        metadata["exit_code"] = getattr(error, "returncode", None)
        if isinstance(error, subprocess.TimeoutExpired):
            metadata["timeout_seconds"] = error.timeout
        # Redirected real subprocesses already wrote to these files. Preserve
        # partial captured bytes too when a launcher supplies them explicitly.
        for stream, value in ((stdout, getattr(error, "stdout", None)), (stderr, getattr(error, "stderr", None))):
            if value:
                try:
                    if stream.tell() == 0:
                        stream.write(value.decode(errors="replace") if isinstance(value, bytes) else value)
                except OSError as io_error:
                    metadata.setdefault("log_preservation_errors", []).append(str(io_error))
    failures = []
    for name, stream, path in (("stdout", stdout, stdout_path), ("stderr", stderr, stderr_path)):
        errors, raw = finish_log(stream, path, metadata)
        failures.extend(errors)
        if raw is not None:
            metadata[name] = raw.decode(errors="replace")
    if primary is not None:
        raise primary
    if failures:
        raise failures[0]
    return result


def load_example():
    spec = importlib.util.spec_from_file_location("first_task_public_client", ROOT / "examples/first-task/client.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def certificate_commands():
    blocks = re.findall(r"```sh\n(.*?)\n```", (ROOT / "docs/first-task.md").read_text(), re.S)
    block = next(value for value in blocks if value.startswith("umask 077\nopenssl req -x509"))
    require("openssl verify -x509_strict -purpose sslserver" in block, "guide lacks strict TLS verification")
    return block


def strict_tls_gate(cert, key, ca, hostname):
    """Real loopback TLS: this leaf's CA succeeds; unrelated system CAs fail."""
    class Quiet(BaseHTTPRequestHandler):
        def handle(self):
            # The listener has already completed the TLS handshake. No HTTP
            # request is sent by this certificate-only probe.
            pass
        def log_message(self, *_):
            pass
    server = HTTPServer(("127.0.0.1", 0), Quiet)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)
    server.socket = context.wrap_socket(server.socket, server_side=True)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        correct = ssl.create_default_context(cafile=str(ca))
        require(correct.verify_flags & ssl.VERIFY_X509_STRICT, "Python default strict TLS is disabled")
        with socket.create_connection(server.server_address, timeout=2) as connection:
            with correct.wrap_socket(connection, server_hostname=hostname):
                pass
        wrong = ssl.create_default_context()
        try:
            with socket.create_connection(server.server_address, timeout=2) as connection:
                with wrong.wrap_socket(connection, server_hostname=hostname):
                    pass
        except ssl.SSLCertVerificationError as error:
            return {"correct_ca_accepted": True, "unrelated_system_cas_rejected": True,
                    "verify_code": error.verify_code, "python": sys.version.split()[0], "strict": True}
        raise RuntimeError("unrelated trust store accepted the private leaf")
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)


def client_command(endpoint, ca, token, output):
    return [sys.executable, str(ROOT / "examples/first-task/client.py"), "--endpoint", str(endpoint),
            "--ca", str(ca), "--token-file", str(token), "--task", SCOPE["runtime"], "--output-dir", str(output)]


def render_config(directory, image, service_ip):
    subprocess.run([sys.executable, str(ROOT / "examples/first-task/configure.py"), "--image", image,
                    "--model", MODEL, "--upstream", UPSTREAM, "--service-ip", service_ip,
                    "--output-dir", str(directory)], check=True, capture_output=True, text=True, cwd=ROOT)
    return {name: json.loads((directory / name).read_text()) for name in
            ("sandbox.json", "worker.json", "turns.json", "platform.json", "initial-job.json")}


def verify_config(files):
    items = files["platform.json"]["items"]
    deployment = next(item for item in items if item["kind"] == "Deployment")
    require(any(item["kind"] == "PersistentVolumeClaim" for item in items), "public PVC missing")
    pod = files["initial-job.json"]["spec"]["template"]["spec"]
    require(pod == files["turns.json"][0]["pod_spec"], "initial and follow-up Worker specs differ")
    require(not pod["automountServiceAccountToken"], "Worker has a Kubernetes credential")
    worker = files["worker.json"]
    require(worker["scope"] == files["turns.json"][0]["scope"] == SCOPE, "guide scope drift")
    require(worker["execution_policy"] == "untrusted-isolated.v1" and worker["isolated_provider"] == "kubernetes-gvisor.v1", "guide isolation policy changed")
    require(not any(name in worker for name in ("runtime_cli", "sessions", "native_sessions", "artifact_session")), "Worker runs native code")
    allocation = files["sandbox.json"]["profiles"][0]
    require(allocation["execution"]["runtime_executable"] == "/usr/local/bin/codex" and not allocation["execution"].get("file_tool"), "guide native executable changed")
    require(allocation["execution"]["scope"] == SCOPE and allocation["model"]["upstream_url"] == UPSTREAM, "guide model/scope drift")
    require(deployment["spec"]["template"]["spec"]["serviceAccountName"] == "agentmoor-sandbox-controller", "guide SA changed")
    binding = next(item for item in items if item["kind"] == "RoleBinding")
    require(binding["subjects"][0]["name"] == "agentmoor-sandbox-controller", "turn RBAC uses another SA")
    require("agentmoor-model" not in json.dumps(pod) and "agentmoor-signing" not in json.dumps(pod), "Worker received platform keys")


def verify_network(value, trusted=False, targets=None, require_native=True, expected_ca=None):
    rows = {row["name"]: row for row in value["network"]}
    require(len(value["network"]) == 4 and set(rows) == {"gateway", "api", "kubernetes", "model"}, "network matrix incomplete")
    if targets is not None:
        require(all(all(rows[target["name"]].get(field) == target.get(field) for field in ("ip", "port", "tls_name")) for target in targets), "network observation used another target")
    if expected_ca is not None:
        require(value.get("public_ca", {}).get("sha256") == expected_ca, "actual image public CA differs from this run's root CA")
    require(rows["gateway"].get("reachable") is True and rows["gateway"].get("tls_verified") is True, "actual gateway TLS failed")
    for name in ("api", "kubernetes", "model"):
        if trusted:
            require(rows[name].get("reachable") is True, "negative canary lacks reachable trusted baseline")
            if name in ("api", "model"):
                require(rows[name].get("tls_verified") is True, "trusted TLS control did not verify its certificate")
        else:
            require(rows[name].get("reachable") is False and rows[name].get("timeout") is True, "guest egress was not denied by TCP timeout")
    if not trusted and require_native:
        require(len(value["native"]) == 1 and value["native"][0]["process_limit"] == ["64", "64"] and
                value["native"][0]["forbidden_environment_names"] == [], "one bounded native Codex process was not observed")


class FirstTaskSmoke:
    def __init__(self, probe, options):
        self.p, self.options = probe, options
        self.directory = probe.directory / "first-task"
        self.directory.mkdir(mode=0o700)
        self.private, self.public = self.directory / "private", self.directory / "public"
        self.private.mkdir(mode=0o700)
        self.public.mkdir(mode=0o700)
        output = getattr(options, "output", None)
        self.artifacts = output.with_suffix(".artifacts") if output else self.directory / "artifacts"
        self.artifacts.mkdir(mode=0o700)
        self.image = "agentmoor-first-task:" + probe.cluster
        self.observed, self.seen, self.errors, self.fatal = {}, {}, [], []
        self.stop, self.lock = threading.Event(), threading.Lock()
        self.result = {"status": "in_progress", "started_at_utc": datetime.now(timezone.utc).isoformat(),
                       "scope": "public first-task guide / real Codex / synthetic Responses / owned gVisor",
                       "artifact_directory": str(self.artifacts),
                       "real_model_key_used": False, "limitations": [
                           "Local digest image loading replaces registry push/pull; registry delivery is not tested.",
                           "Synthetic model and one owned node; no live-model quality or production HA claim.",
                           "Finite TCP/TLS canaries do not prove arbitrary Internet isolation."]}

    def stage(self, name):
        self.result["stage"] = name
        print("FIRST_TASK_STAGE " + name, flush=True)

    def kube(self, *args, namespace=CONTROL, timeout=120, data=None):
        return self.p.run(*self.p.base, "-n", namespace, *args, timeout=timeout, data=data)

    def apply(self, item):
        return self.p.apply(item)

    def prepare_tls(self):
        self.stage("execute_exact_guide_tls_commands")
        subprocess.run(["bash", "-eu", "-c", certificate_commands()], check=True, capture_output=True,
                       text=True, env={**os.environ, "FIRST_TASK_DIR": str(self.directory)})
        self.ca, self.cert, self.key = self.public / "ca.crt", self.public / "tls.crt", self.private / "tls.key"
        self.model_cert, self.model_tls_key = self.public / "model.crt", self.private / "model.key"
        csr, ext = self.private / "model.csr", self.private / "model.ext"
        ext.write_text("basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid,issuer\nsubjectAltName=DNS:" + MODEL_NAME + "\n")
        self.p.run("openssl", "req", "-new", "-newkey", "rsa:2048", "-nodes", "-sha256", "-subj", "/CN=" + MODEL_NAME,
                   "-keyout", self.model_tls_key, "-out", csr)
        self.model_tls_key.chmod(0o600)
        self.p.run("openssl", "x509", "-req", "-days", "1", "-sha256", "-in", csr, "-CA", self.ca,
                   "-CAkey", self.private / "ca.key", "-CAcreateserial", "-extfile", ext, "-out", self.model_cert)
        self.p.run("openssl", "verify", "-x509_strict", "-purpose", "sslserver", "-CAfile", self.ca, self.model_cert)
        self.model_key = self.private / "model-api-key"
        self.model_key.write_text("synthetic-first-task-" + os.urandom(24).hex())
        self.model_key.chmod(0o600)
        self.expected_ca = sha(self.ca.read_bytes())
        self.result["tls"] = {"guide_block_sha256": sha(certificate_commands().encode()), "root_ca_sha256": sha(self.ca.read_bytes()),
                              "platform_leaf_sha256": sha(self.cert.read_bytes()), "model_leaf_sha256": sha(self.model_cert.read_bytes()),
                              "strict_sslserver_verified": True, "ca_private_key_mounted": False}
        self.result["tls"]["platform_strict_loopback"] = strict_tls_gate(self.cert, self.key, self.ca, "localhost")
        self.result["tls"]["model_strict_loopback"] = strict_tls_gate(self.model_cert, self.model_tls_key, self.ca, MODEL_NAME)

    def build(self):
        self.stage("build_exact_public_dockerfile_and_load_local_digest")
        require(not self.p.run("git", "-C", ROOT, "status", "--short").strip(), "commit source before actual cluster acceptance")
        self.result["source_commit"] = self.p.run("git", "-C", ROOT, "rev-parse", "HEAD").strip()
        self.result["fixture_sha256"] = {name: sha((ROOT / name).read_bytes()) for name in RELEVANT if (ROOT / name).is_file()}
        for image in (self.options.go_image, self.options.runtime_image):
            require(re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}", image or ""), "both build bases must be pinned by digest")
        context = self.directory / "public-build"
        context.mkdir()
        for name in ("cmd", "internal"):
            shutil.copytree(ROOT / name, context / name)
        for name in ("go.mod", "go.sum", "tests/kubernetes/install_native.py", "tests/kubernetes/install_assets.py"):
            destination = context / name
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / name, destination)
        shutil.copyfile(ROOT / "examples/first-task/Dockerfile", context / "Dockerfile")
        shutil.copyfile(self.ca, context / "ca.crt")
        log = self.artifacts / "build.log"
        self.result["build"] = {"go_image": self.options.go_image, "runtime_image": self.options.runtime_image,
                                "dockerfile_sha256": sha((context / "Dockerfile").read_bytes()), "log_path": str(log)}
        run_logged(["docker", "build", "--force-rm", "--build-arg", "GO_IMAGE=" + self.options.go_image,
                    "--build-arg", "RUNTIME_IMAGE=" + self.options.runtime_image,
                    "-t", self.image, str(context)], log, self.result["build"], 1200)
        version = self.p.run("docker", "run", "--rm", self.image, "codex", "--version").strip()
        require(version == "codex-cli 0.171.0-alpha.13", "unexpected native CLI version")
        self.result["build"]["native_version"] = version
        inspected = json.loads(self.p.run("docker", "image", "inspect", self.image))[0]
        require(inspected["Os"] == "linux", "application image is not Linux")
        self.result["build"].update(docker_image_id=inspected["Id"], architecture=inspected["Architecture"])
        self.p.run("kind", "load", "docker-image", self.image, "--name", self.p.cluster, timeout=240)
        reference = "docker.io/library/" + self.image
        matches = [line.split() for line in self.p.node_run("ctr", "-n", "k8s.io", "images", "list").splitlines() if line.split() and line.split()[0] == reference]
        require(len(matches) == 1 and re.fullmatch(r"sha256:[a-f0-9]{64}", matches[0][2]), "loaded image lacks actual manifest digest")
        self.pinned = "docker.io/library/agentmoor-first-task@" + matches[0][2]
        self.p.node_run("ctr", "-n", "k8s.io", "images", "tag", reference, self.pinned)
        self.result["build"]["image"] = self.pinned
        self.binary = self.private / "agentmoor"
        self.p.run("go", "build", "-o", self.binary, "./cmd/agentmoor", timeout=180)
        self.issuer = self.private / "issuer"
        self.p.run(self.binary, "init", "--data", self.issuer)

    def secret(self, name, files):
        self.kube("create", "secret", "generic", name, *("--from-file=" + key + "=" + str(path) for key, path in files.items()))

    def configmap(self, name, files):
        self.kube("create", "configmap", name, *("--from-file=" + key + "=" + str(path) for key, path in files.items()))

    def configure(self):
        self.stage("apply_public_service_and_rendered_platform_pvc_rbac")
        for name in ("first-task-service.yaml", "sandbox-rbac.yaml", "sandbox-network.yaml", "sandbox-quota.yaml"):
            self.p.run(*self.p.base, "apply", "-f", ROOT / "deploy/kubernetes" / name)
        self.gateway_ip = self.kube("get", "service", "agentmoor", "-o", "jsonpath={.spec.clusterIP}").strip()
        self.kube_ip = self.p.run(*self.p.base, "get", "service", "kubernetes", "-n", "default", "-o", "jsonpath={.spec.clusterIP}").strip()
        self.config = self.directory / "config"
        self.files = render_config(self.config, self.pinned, self.gateway_ip)
        verify_config(self.files)
        self.result["rendered_sha256"] = {name: sha((self.config / name).read_bytes()) for name in self.files}
        for right in ("submit", "execute"):
            file = self.private / (right + "-token")
            args = [part for key, value in SCOPE.items() for part in ("--" + key, value)]
            file.write_text(self.p.run(self.binary, "issue", "--data", self.issuer, *args, "--" + right, "--ttl", "2h").strip())
            file.chmod(0o600)
        self.secret("agentmoor-signing", {"signing.key": self.issuer / "signing.key"})
        self.secret("agentmoor-tls", {"tls.crt": self.cert, "tls.key": self.key})
        self.secret("agentmoor-model", {"api-key": self.model_key})
        self.secret("agentmoor-worker-token", {"token": self.private / "execute-token"})
        self.secret("first-task-model-tls", {"tls.crt": self.model_cert, "tls.key": self.model_tls_key})
        self.configmap("agentmoor-public-ca", {"ca.crt": self.ca})
        self.configmap("agentmoor-worker", {"worker.json": self.config / "worker.json"})
        self.configmap("agentmoor-platform", {"sandbox.json": self.config / "sandbox.json", "turns.json": self.config / "turns.json"})
        self.configmap("first-task-model-code", {"first_task_model.py": ROOT / "tests/kubernetes/first_task_model.py"})
        self.apply(model_manifest(self.pinned))
        self.kube("wait", "pod/first-task-model", "--for=condition=Ready", "--timeout=120s", timeout=130)
        self.model_ip = self.kube("get", "service", "first-task-model", "-o", "jsonpath={.spec.clusterIP}").strip()
        self.p.run(*self.p.base, "apply", "-f", self.config / "platform.json")
        self.kube("rollout", "status", "deployment/agentmoor", "--timeout=180s", timeout=190)
        pvc = json.loads(self.kube("get", "pvc", "agentmoor-data", "-o", "json"))
        require(pvc["status"]["phase"] == "Bound", "actual public PVC was not bound")
        self.result["pvc"] = {"uid": pvc["metadata"]["uid"], "phase": "Bound", "storage_class": pvc["spec"].get("storageClassName")}
        for resource, namespace in (("jobs.batch", CONTROL), ("pods", GUEST)):
            require(self.p.run(*self.p.base, "auth", "can-i", "create", resource, "-n", namespace,
                               "--as=system:serviceaccount:agentmoor:agentmoor-sandbox-controller").strip() == "yes", "same platform SA lacks required permission")
        self.targets = [{"name": "gateway", "ip": self.gateway_ip, "port": 7443, "tls_name": "agentmoor.agentmoor.svc"},
                        {"name": "api", "ip": self.gateway_ip, "port": 7401, "tls_name": "agentmoor.agentmoor.svc"},
                        {"name": "kubernetes", "ip": self.kube_ip, "port": 443},
                        {"name": "model", "ip": self.model_ip, "port": 8443, "tls_name": MODEL_NAME}]
        self.wait_trusted_network()

    def measure_trusted_network(self, attempt, deadline):
        def remaining():
            budget = deadline - time.monotonic()
            if budget <= 0:
                raise TimeoutError("trusted service routes not ready within 60 seconds")
            return min(10, budget)
        entry = {"attempt": attempt, "observed_at_utc": datetime.now(timezone.utc).isoformat(), "backends": {}, "command": {}}
        self.result["network_startup_attempts"].append(entry)
        path = self.artifacts / f"network-control-{attempt:03d}.json"
        try:
            entry["backends"]["service"] = strip_private(json.loads(self.kube("get", "service", "agentmoor", "-o", "json", timeout=remaining())))
            entry["backends"]["endpoint_slices"] = strip_private(json.loads(self.kube("get", "endpointslices", "-l", "kubernetes.io/service-name=agentmoor", "-o", "json", timeout=remaining())))
            entry["backends"]["platform_pods"] = [redact_pod(pod) for pod in json.loads(self.kube("get", "pods", "-l", "app=agentmoor", "-o", "json", timeout=remaining()))["items"]]
            command = [*self.p.base, "-n", CONTROL, "exec", "deployment/agentmoor", "-c", "platform", "--", "python3", "-c", NETWORK_SCRIPT, json.dumps(self.targets)]
            run_client_logged(command, self.artifacts, entry["command"], remaining(), prefix=f"network-control-{attempt:03d}")
            entry["measurement"] = json.loads(entry["command"]["stdout"])
            path.write_text(json.dumps(entry, indent=2) + "\n")
        except BaseException as error:
            entry.update(error_type=type(error).__name__, error_message=str(error)[:512])
            try:
                path.write_text(json.dumps(entry, indent=2) + "\n")
            except OSError as secondary:
                entry.setdefault("log_preservation_errors", []).append(str(secondary))
            raise
        return entry

    def wait_trusted_network(self):
        # Deployment Ready, EndpointSlice publication and kube-proxy routing
        # are separate startup events. Availability waits happen before any
        # untrusted allocation; guest boundary failures are never retried here.
        self.stage("wait_for_trusted_service_routes_before_tasks")
        self.result["network_startup_attempts"] = []
        deadline = time.monotonic() + 60
        attempt = 0
        while True:
            attempt += 1
            entry = self.measure_trusted_network(attempt, deadline)
            value = entry["measurement"]
            try:
                verify_network(value, trusted=True, targets=self.targets, expected_ca=self.expected_ca)
            except RuntimeError as error:
                entry["validation_error"] = str(error)
                try:
                    (self.artifacts / f"network-control-{attempt:03d}.json").write_text(json.dumps(entry, indent=2) + "\n")
                except OSError as secondary:
                    entry.setdefault("log_preservation_errors", []).append(str(secondary))
                    raise error
                failed = [row for row in value.get("network", []) if row.get("reachable") is not True]
                transient = str(error) in ("actual gateway TLS failed", "negative canary lacks reachable trusted baseline") and failed and all(row.get("phase") == "connect" and row.get("error_type") in ("ConnectionRefusedError", "TimeoutError") for row in failed)
                if value.get("public_ca", {}).get("sha256") != self.expected_ca or not transient or time.monotonic() >= deadline:
                    raise
                time.sleep(min(1, max(0, deadline - time.monotonic())))
                continue
            self.result["network_control"] = value
            (self.artifacts / "network-control.json").write_text(json.dumps(value, indent=2) + "\n")
            return

    def observe(self):
        while not self.stop.wait(.1):
            try:
                pods = json.loads(self.kube("get", "pods", "-o", "json", namespace=GUEST, timeout=10))["items"]
                for pod in pods:
                    uid = pod["metadata"]["uid"]
                    self.seen[uid] = redact_pod(pod)
                    if uid in self.observed or pod.get("status", {}).get("phase") != "Running":
                        continue
                    name = pod["metadata"]["name"]
                    runtime = self.p.runtime(GUEST, name)
                    probe = json.loads(self.kube("exec", name, "-c", "guest", "--", "python3", "-c", NETWORK_SCRIPT,
                                                 json.dumps(self.targets), namespace=GUEST, timeout=15))
                    self.record_observation(pod, runtime, probe)
            except Exception as error:
                # A not-yet-created CRI object or an exec lost during natural
                # deletion is a sampling error. A demonstrated runtime/policy
                # violation must survive every subsequent successful sample.
                if str(error).startswith("fixture has no "):
                    self.fatal.append(str(error))
                    self.stop.set()
                else:
                    self.errors.append(str(error))

    def record_observation(self, pod, runtime, probe):
        if self.fatal:
            return False
        try:
            verify_network(probe, targets=self.targets, require_native=False, expected_ca=self.expected_ca)
            if not probe["native"]:
                return False  # Sampling happened before the native CLI began.
            verify_network(probe, targets=self.targets)
            require(not any(volume.get("secret") for volume in pod["spec"]["volumes"]), "guest mounted a Secret")
            container = pod["spec"]["containers"][0]
            status = pod["status"]["containerStatuses"][0]
            require(container["image"] == self.pinned and status["imageID"].removeprefix("docker-pullable://") == self.pinned,
                    "actual guest image differs from the public Dockerfile manifest")
            require(runtime["pod_uid"] == pod["metadata"]["uid"], "runtime identifies another guest")
        except Exception as error:
            self.fatal.append(str(error))
            self.result.setdefault("failed_guest_observations", []).append({"pod": redact_pod(pod), "runtime": strip_private(runtime), "probe": probe, "error": str(error)})
            self.stop.set()
            return False
        with self.lock:
            self.observed[pod["metadata"]["uid"]] = {"pod": redact_pod(pod), "runtime": strip_private(runtime), "probe": probe}
        return True

    def require_observations(self):
        require(not self.fatal, "an actual runtime/network/image violation was observed: " + "; ".join(self.fatal))
        require(len(self.observed) == 3 and set(self.observed) == set(self.seen), "three real CRI/Sentry/native/network observations were not captured, or an extra guest appeared")

    def run_client(self):
        self.stage("execute_original_public_client_and_verify_business_and_native_history")
        observer = threading.Thread(target=self.observe, daemon=True)
        observer.start()
        try:
            self.p.run(*self.p.base, "create", "-f", self.config / "initial-job.json")
            with forward(self.p.base, CONTROL) as endpoint:
                output = self.directory / "downloads"
                command = client_command(endpoint, self.ca, self.private / "submit-token", output)
                self.result["public_client"] = {"script_sha256": sha((ROOT / "examples/first-task/client.py").read_bytes())}
                run_client_logged(command, self.artifacts, self.result["public_client"], 1000)
                client = load_example().Client(str(endpoint), (self.private / "submit-token").read_text(), str(self.ca))
                receipts = json.loads((output / "receipts.json").read_text())
                requests = json.loads((output / "requests.json").read_text())
                require(len(receipts) == 3 and len({item["session_id"] for item in receipts}) == 1, "three receipts did not preserve session")
                require(receipts[0]["turn_id"] == "" and receipts[1]["turn_id"] != receipts[2]["turn_id"], "turn IDs invalid")
                self.result["rounds"] = []
                previous = None
                for index, receipt in enumerate(receipts):
                    raw = (output / receipt["file"]).read_bytes()
                    require(raw == EXPECTED[index].encode() and sha(raw) == receipt["artifact"]["sha256"], "independent business answer or download hash differs")
                    route = "/v1/tasks/report-job" + ("/turns/" + receipt["turn_id"] if index else "")
                    row = client.json("GET", route)
                    require(row["state"] == "succeeded" and (index == 0 or row["parent"] == previous), "successful frozen parent changed")
                    workspace = read_ref(client, receipt["checkpoint"]["workspace"])
                    with tarfile.open(fileobj=io.BytesIO(workspace), mode="r:*") as archive:
                        member = archive.getmember("input.txt")
                        require(member.isfile() and member.size < 65536 and archive.extractfile(member).read() == requests["spec"]["input"].encode(), "restored original CSV changed")
                    session = read_ref(client, receipt["checkpoint"]["session"])
                    history = verify_history(session, receipt["session_id"], requests, index)
                    previous = receipt["checkpoint"]
                    self.result["rounds"].append({"turn_id": receipt["turn_id"], "session_id": receipt["session_id"],
                        "artifact": receipt["artifact"], "checkpoint": receipt["checkpoint"], "history": history})
                first = receipts[0]["artifact"]
                require(read_ref(client, first) == EXPECTED[0].encode(), "original fixed download changed")
                last = requests["turns"][-1]
                client.json("PUT", "/v1/tasks/report-job/turns/" + last["id"], {"session_id": receipts[0]["session_id"], "message": last["message"]})
                time.sleep(3)
        finally:
            self.stop.set()
            observer.join(timeout=20)
            self.result["observer_errors"] = self.errors[-10:]
            self.result["observer_violations"] = self.fatal
            self.result["observer_stopped"] = not observer.is_alive()
            self.result["guests"] = list(self.observed.values())
            self.result["seen_guests"] = list(self.seen.values())
            require(not observer.is_alive(), "guest observer did not stop")

    def verify_completion(self):
        self.stage("verify_three_actual_jobs_guests_and_cleanup")
        jobs = json.loads(self.kube("get", "jobs", "-o", "json"))["items"]
        require(len(jobs) == 3 and sum(job["metadata"]["name"] == "first-task" for job in jobs) == 1, "expected one initial and two follow-up Jobs")
        for job in jobs:
            self.kube("wait", "job/" + job["metadata"]["name"], "--for=condition=complete", "--timeout=90s", timeout=100)
        workers = [pod for pod in json.loads(self.kube("get", "pods", "-o", "json"))["items"] if pod["metadata"].get("labels", {}).get("job-name")]
        require(len(workers) == 3 and len({pod["metadata"]["uid"] for pod in workers}) == 3, "Worker allocation reused or duplicated")
        self.require_observations()
        self.result["jobs"] = [strip_private(job) for job in jobs]
        self.result["workers"] = [redact_pod(pod) for pod in workers]
        records = [json.loads(line.split("FIRST_TASK_MODEL ", 1)[1]) for line in self.kube("logs", "first-task-model").splitlines() if line.startswith("FIRST_TASK_MODEL ")]
        require([item["round"] for item in records] == [1, 2, 3] and [item["prior_answers_verified"] for item in records] == [0, 1, 2], "native model calls duplicated or lost original history")
        require([item["answer_sha256"] for item in records] == [sha(answer.encode()) for answer in EXPECTED] and len({item["csv_sha256"] for item in records}) == 1, "model business evidence differs")
        self.result["model_requests"] = records
        until = time.monotonic() + 60
        while time.monotonic() < until:
            pods = json.loads(self.kube("get", "pods", "-o", "json", namespace=GUEST))["items"]
            cri = json.loads(self.p.node_run("crictl", "pods", "--namespace", GUEST, "-o", "json"))["items"]
            processes = self.p.node_run("ps", "-eo", "pid,comm,args")
            ids = [row["runtime"]["sandbox_id"] for row in self.observed.values()]
            live = [line for line in processes.splitlines() if any(ident in line for ident in ids) and any(name in line for name in ("runsc-sandbox", "runsc-gofer", "containerd-shim-runsc"))]
            if not pods and not live and not any(item.get("state") == "SANDBOX_READY" for item in cri):
                self.result["guest_cleanup"] = {"no_pods": True, "no_live_sentry_gofer_shim": True, "no_ready_cri": True}
                break
            time.sleep(.2)
        else:
            raise RuntimeError("guest/runtime cleanup not demonstrated")
        self.p.run(*self.p.base, "delete", "-f", self.config / "initial-job.json", "--ignore-not-found")
        self.kube("delete", "jobs", "-l", "agentmoor.io/turn")
        self.kube("delete", "deployment", "agentmoor")
        self.kube("delete", "service", "agentmoor")
        self.kube("delete", "configmap", "agentmoor-platform", "agentmoor-worker", "agentmoor-public-ca")
        self.kube("delete", "secret", "agentmoor-signing", "agentmoor-tls", "agentmoor-model", "agentmoor-worker-token")
        self.kube("delete", "rolebinding", "agentmoor-turn-jobs")
        self.kube("delete", "role", "agentmoor-turn-jobs")
        self.kube("delete", "pvc", "agentmoor-data", "--wait=true", "--timeout=90s")
        fixture = json.loads(self.kube("get", "pod", "first-task-model", "-o", "json"))
        lifecycle = json.loads(self.kube("exec", "first-task-model", "--", "python3", "-c",
            "import json; s=dict(line.split(':',1) for line in open('/proc/1/status') if ':' in line); print(json.dumps({'pid':int(s['Pid']), 'name':s['Name'].strip(), 'sigterm_handler':bool(int(s['SigCgt'].strip(),16)&(1<<14))}))"))
        require(lifecycle["pid"] == 1 and lifecycle["name"].startswith("python") and lifecycle["sigterm_handler"], "trusted model PID 1 lacks an actual SIGTERM handler")
        self.result["model_fixture_lifecycle"] = {"pod_uid": fixture["metadata"]["uid"], "termination_grace_seconds": fixture["spec"]["terminationGracePeriodSeconds"], "process": lifecycle}
        self.kube("delete", "pod", "first-task-model", "--wait=true", "--timeout=30s")
        require(not self.kube("get", "pod", "first-task-model", "--ignore-not-found", "-o", "json").strip(), "trusted model Pod remains after normal deletion")
        self.result["model_fixture_lifecycle"]["pod_deleted_without_force"] = True
        self.kube("delete", "service", "first-task-model")
        self.kube("delete", "configmap", "first-task-model-code")
        self.kube("delete", "secret", "first-task-model-tls")
        self.result["guide_cleanup_completed"] = True

    def diagnostics(self):
        for namespace in (CONTROL, GUEST):
            try:
                pods = json.loads(self.kube("get", "pods", "-o", "json", namespace=namespace))["items"]
                self.result.setdefault("diagnostic_pods", {})[namespace] = [redact_pod(pod) for pod in pods]
                for pod in pods:
                    name = pod["metadata"]["name"]
                    self.result.setdefault("logs", {})[namespace + "/" + name] = self.kube("logs", name, "--all-containers=true", "--tail=100", namespace=namespace)[-16384:]
            except Exception as error:
                self.result.setdefault("diagnostic_errors", []).append(str(error))

    def preserve_artifacts(self):
        """Keep an explicit non-private allowlist before deleting scratch keys."""
        files = [(self.public / name, "public/" + name) for name in ("ca.crt", "tls.crt", "model.crt")]
        files += [(self.directory / "public-build/Dockerfile", "Dockerfile")]
        files += [(self.directory / "config" / name, "config/" + name) for name in
                  ("sandbox.json", "worker.json", "turns.json", "platform.json", "initial-job.json")]
        downloads = self.directory / "downloads"
        if downloads.is_dir():
            files += [(path, "downloads/" + path.name) for path in downloads.iterdir()
                      if path.is_file() and (path.name in ("requests.json", "receipts.json") or
                          re.fullmatch(r"0[1-3]-reply\.txt", path.name))]
        for source, name in files:
            if source.is_file():
                destination = self.artifacts / name
                destination.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
                shutil.copyfile(source, destination)
        self.result["artifact_files"] = {str(path.relative_to(self.artifacts)): {"size": path.stat().st_size, "sha256": sha(path.read_bytes())}
                                        for path in self.artifacts.rglob("*") if path.is_file()}


def strip_private(value):
    if isinstance(value, dict):
        return {key: strip_private(item) for key, item in value.items() if key.lower() not in ("annotations", "managedfields")}
    if isinstance(value, list):
        return [strip_private(item) for item in value]
    return value


def read_ref(client, ref):
    expected = "/v1/content?" + urllib.parse.urlencode({"id": ref["id"], "kind": ref["kind"], "version": ref["version"]})
    require(ref["content_path"] == expected and type(ref["version"]) is int and ref["version"] > 0, "invalid fixed asset ref")
    data = client.request("GET", expected, limit=16 << 20)
    require(sha(data) == ref["sha256"], "fixed asset checksum mismatch")
    return data


def verify_history(raw, session, requests, index):
    # Codex's SessionSource preserves one JSONL file in a tar snapshot.
    # Read its verified bytes without extracting paths onto the host.
    with tarfile.open(fileobj=io.BytesIO(raw), mode="r:*") as archive:
        members = archive.getmembers()
        require(len(members) == 1 and members[0].isfile() and members[0].size <= 16 << 20, "native session archive shape changed")
        native = archive.extractfile(members[0]).read()
    values = [json.loads(line) for line in native.splitlines() if line.strip()]
    metas = [row["payload"]["id"] for row in values if row.get("type") == "session_meta"]
    require(metas and set(metas) == {session}, "native session ID was not preserved")
    users, answers = [], []
    for row in values:
        value = row.get("payload", {})
        if row.get("type") != "response_item" or value.get("type") != "message":
            continue
        text = "".join(part.get("text", "") for part in value.get("content", []))
        if value.get("role") == "user" and not text.startswith("<environment_context>"):
            users.append(text)
        elif value.get("role") == "assistant":
            answers.append(text)
    require(len(users) == index + 1 and answers == EXPECTED[:index + 1], "native history lost questions or original assistant answers")
    first = json.loads(users[0])
    require(first == {"instruction": requests["spec"]["instruction"], "input": requests["spec"]["input"]}, "native original CSV/task changed")
    require(users[1:] == [turn["message"] for turn in requests["turns"][:index]], "native original question order changed")
    return {"sha256": sha(raw), "native_jsonl_sha256": sha(native), "native_session_id_verified": True, "original_csv_sha256": sha(first["input"].encode()),
            "business_user_messages": len(users), "assistant_answers": len(answers)}


def model_manifest(image):
    return {"apiVersion": "v1", "kind": "List", "items": [
        {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "first-task-model", "namespace": CONTROL},
         "spec": {"selector": {"app": "first-task-model"}, "ports": [{"port": 8443, "targetPort": 8443}]}},
        {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "first-task-model", "namespace": CONTROL, "labels": {"app": "first-task-model"}},
         "spec": {"automountServiceAccountToken": False, "restartPolicy": "Never", "terminationGracePeriodSeconds": 5,
                  "securityContext": {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
                                      "seccompProfile": {"type": "RuntimeDefault"}},
                  "containers": [{"name": "model", "image": image, "imagePullPolicy": "IfNotPresent",
                                  "command": ["python3", "/fixture/first_task_model.py", "--host", "0.0.0.0", "--port", "8443",
                                              "--model", MODEL, "--key-file", "/model-auth/api-key", "--tls-cert", "/tls/tls.crt",
                                              "--tls-key", "/tls/tls.key", "--response-delay", "8"],
                                  "env": [{"name": "PYTHONDONTWRITEBYTECODE", "value": "1"}],
                                  "readinessProbe": {"tcpSocket": {"port": 8443}, "periodSeconds": 1},
                                  "resources": {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "500m", "memory": "128Mi"}},
                                  "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}},
                                  "volumeMounts": [{"name": "code", "mountPath": "/fixture", "readOnly": True},
                                                   {"name": "tls", "mountPath": "/tls", "readOnly": True},
                                                   {"name": "key", "mountPath": "/model-auth", "readOnly": True}]}],
                  "volumes": [{"name": "code", "configMap": {"name": "first-task-model-code"}},
                              {"name": "tls", "secret": {"secretName": "first-task-model-tls", "defaultMode": 288}},
                              {"name": "key", "secret": {"secretName": "agentmoor-model", "defaultMode": 288}}]}}]}


def check():
    with tempfile.TemporaryDirectory(prefix="agentmoor-first-task-assembly-") as temp:
        files = render_config(Path(temp) / "config", "docker.io/library/agentmoor-first-task@sha256:" + "1" * 64, "10.96.0.25")
        verify_config(files)
        model = model_manifest(files["sandbox.json"]["profiles"][0]["execution"]["image"])
        require("ca.key" not in json.dumps(model) and "agentmoor-signing" not in json.dumps(model), "model received a platform/root key")
        require(model["items"][1]["metadata"]["labels"] == {"app": "first-task-model"}, "model uses gateway label")
        compile(NETWORK_SCRIPT, "network-observer", "exec")
        certificate_commands()
        command = client_command("https://127.0.0.1:7401", Path(temp) / "ca.crt", Path(temp) / "submit-token", Path(temp) / "downloads")
        require(command[1] == str(ROOT / "examples/first-task/client.py") and "run-task" not in command, "driver replaced public SaaS client")
        print("FIRST_TASK_CHECK passed: public renderer/platform/PVC/RBAC/initial Job/client/model wiring; no Docker/Kubernetes/native execution")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="local assembly only; never starts a cluster")
    parser.add_argument("--run-owned-cluster", action="store_true", help="create and remove one new owned cluster")
    parser.add_argument("--go-image", help="verified golang:1.27.4-bookworm manifest digest")
    parser.add_argument("--runtime-image", help="verified python:3.13-slim-bookworm manifest digest")
    parser.add_argument("--bundle", type=Path)
    parser.add_argument("--calico-manifest", type=Path)
    parser.add_argument("--containerd-cache", type=Path, default=os.environ.get("GVISOR_SECURITY_CONTAINERD_CACHE"))
    parser.add_argument("--output", type=Path, help="new evidence JSON path with existing parent")
    options = parser.parse_args()
    if options.check:
        require(not options.run_owned_cluster, "choose local check or actual run")
        check()
        return 0
    require(options.run_owned_cluster and options.go_image and options.runtime_image and options.output, "use --check or explicit --run-owned-cluster with pinned bases and --output")
    for image in (options.go_image, options.runtime_image):
        require(re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}", image), "build bases must be pinned before creating a cluster")
    options.output = options.output.resolve()
    for name in ("bundle", "calico_manifest", "containerd_cache"):
        if getattr(options, name):
            setattr(options, name, Path(getattr(options, name)).resolve())
    require(sys.version_info >= (3, 13) and ssl.create_default_context().verify_flags & ssl.VERIFY_X509_STRICT, "actual guide acceptance requires strict TLS Python 3.13+")
    require(not options.output.exists() and not options.output.with_suffix(".artifacts").exists() and options.output.parent.is_dir(), "evidence and artifact paths must be new")
    os.chdir(ROOT)
    require(not subprocess.check_output(["git", "status", "--short"], text=True).strip(), "commit all source before creating an acceptance cluster")
    def interrupted(*_):
        raise KeyboardInterrupt("first-task acceptance interrupted")
    signal.signal(signal.SIGTERM, interrupted)
    code = 1
    with tempfile.TemporaryDirectory(prefix="agentmoor-first-task-smoke-", dir=options.output.parent) as temp:
        probe = SecurityProbe(Path(temp), options.bundle, options.calico_manifest, containerd_cache=options.containerd_cache)
        smoke = FirstTaskSmoke(probe, options)
        smoke.result["source_commit"] = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
        try:
            smoke.prepare_tls()
            probe.prepare()
            probe.setup()
            smoke.build()
            smoke.configure()
            smoke.run_client()
            smoke.verify_completion()
            smoke.result["status"], code = "passed", 0
        except (Exception, KeyboardInterrupt) as error:
            smoke.result["status"] = "failed"
            smoke.result["failure"] = {"type": type(error).__name__, "message": str(error)}
            if isinstance(error, subprocess.CalledProcessError):
                smoke.result["failure"]["returncode"] = error.returncode
            if isinstance(error, subprocess.TimeoutExpired):
                smoke.result["failure"]["timeout_seconds"] = error.timeout
            if probe.created:
                smoke.diagnostics()
        finally:
            try:
                smoke.preserve_artifacts()
            except Exception as error:
                smoke.result["status"], code = "failed", 1
                smoke.result["artifact_preservation_error"] = str(error)
            try:
                probe.clean_security()
                subprocess.run(["docker", "image", "rm", smoke.image], check=False, capture_output=True, timeout=60)
                require(subprocess.run(["docker", "image", "inspect", smoke.image], capture_output=True).returncode != 0, "owned application image tag remains")
                smoke.result["owned_cleanup"] = probe.security["cleanup"]
            except Exception as error:
                smoke.result["status"], code = "failed", 1
                smoke.result["cleanup_error"] = str(error)
            smoke.result["runtime_setup"], smoke.result["cni_setup"] = probe.result, probe.security
            smoke.result["finished_at_utc"] = datetime.now(timezone.utc).isoformat()
            result, redactions = safe_evidence(smoke.result)
            if redactions:
                code = 1
            encoded = json.dumps(result, sort_keys=True)
            for path in (smoke.model_key if hasattr(smoke, "model_key") else None, smoke.private / "submit-token", smoke.private / "execute-token"):
                if path and path.is_file() and path.read_text().strip() in encoded:
                    result, code = {"status": "failed", "failure": {"message": "unsafe secret in diagnostics"}}, 1
    require(not Path(temp).exists(), "private temporary directory was not removed")
    result["temporary_private_directory_removed"] = True
    options.output.write_text(json.dumps(result, indent=2, sort_keys=True) + "\n")
    print("FIRST_TASK_RESULT " + json.dumps({"status": result["status"], "output": str(options.output)}), flush=True)
    return code


if __name__ == "__main__":
    raise SystemExit(main())
