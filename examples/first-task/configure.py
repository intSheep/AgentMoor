#!/usr/bin/env python3
"""Render reviewable operator configuration; does not contact Kubernetes."""

import argparse
import ipaddress
import json
from pathlib import Path
import re
import urllib.parse


ROOT = Path(__file__).resolve().parents[2]
SCOPE = {"tenant": "example", "project": "reports", "runtime": "report-job", "adapter": "codex"}


def render(image, model, upstream, service_ip):
    if not re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*@sha256:[a-f0-9]{64}", image):
        raise ValueError("--image must be a registry image pinned by manifest SHA-256")
    if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}", model):
        raise ValueError("invalid fixed model ID")
    url = urllib.parse.urlsplit(upstream)
    if url.scheme != "https" or not url.hostname or url.username or url.password or url.query or url.fragment or url.path != "/v1/responses":
        raise ValueError("--upstream must be the trusted HTTPS /v1/responses endpoint")
    ipaddress.ip_address(service_ip)
    deployment = json.loads((ROOT / "deploy/kubernetes/sandbox-deployment.example.json").read_text())
    profile = deployment["profiles"][0]
    profile["execution"].update({"image": image, "model": model, "gateway_ip": service_ip})
    profile["model"]["upstream_url"] = upstream
    worker = json.loads((ROOT / "deploy/kubernetes/sandbox-worker.example.json").read_text())
    pod = json.loads((ROOT / "deploy/kubernetes/sandbox-worker-pod.example.json").read_text())
    pod["containers"][0]["image"] = image
    initial = {"apiVersion": "batch/v1", "kind": "Job",
               "metadata": {"name": "first-task", "namespace": "agentmoor", "labels": {"agentmoor.io/example": "first-task"}},
               "spec": {"backoffLimit": 0, "activeDeadlineSeconds": 1800, "ttlSecondsAfterFinished": 3600,
                        "template": {"metadata": {"labels": {"agentmoor.io/example": "first-task"}}, "spec": pod}}}
    readonly = {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                "capabilities": {"drop": ["ALL"]}}
    volume_mounts = [
        {"name": "data", "mountPath": "/var/lib/agentmoor"},
        {"name": "signing", "mountPath": "/var/lib/agentmoor/signing.key", "subPath": "signing.key", "readOnly": True},
        {"name": "config", "mountPath": "/config", "readOnly": True},
        {"name": "tls", "mountPath": "/etc/agentmoor-tls", "readOnly": True},
        {"name": "model", "mountPath": "/etc/agentmoor-model", "readOnly": True},
        {"name": "temp", "mountPath": "/tmp"},
    ]
    platform = {"apiVersion": "apps/v1", "kind": "Deployment",
                "metadata": {"name": "agentmoor", "namespace": "agentmoor"},
                "spec": {"replicas": 1, "strategy": {"type": "Recreate"}, "selector": {"matchLabels": {"app": "agentmoor"}},
                         "template": {"metadata": {"labels": {"app": "agentmoor"}}, "spec": {
                             "serviceAccountName": "agentmoor-sandbox-controller",
                             "securityContext": {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
                                                 "seccompProfile": {"type": "RuntimeDefault"}},
                             "containers": [{"name": "platform", "image": image,
                                             "command": ["agentmoor", "serve", "--data", "/var/lib/agentmoor", "--listen", "0.0.0.0:7401",
                                                         "--tls-cert", "/etc/agentmoor-tls/tls.crt", "--tls-key", "/etc/agentmoor-tls/tls.key",
                                                         "--sandbox-config", "/config/sandbox.json", "--turn-jobs", "/config/turns.json"],
                                             "ports": [{"name": "api", "containerPort": 7401}, {"name": "gateway", "containerPort": 7443}],
                                             "readinessProbe": {"tcpSocket": {"port": "api"}, "periodSeconds": 2},
                                             "resources": {"requests": {"cpu": "100m", "memory": "256Mi"},
                                                           "limits": {"cpu": "2", "memory": "1Gi"}},
                                             "securityContext": readonly, "volumeMounts": volume_mounts}],
                             "volumes": [{"name": "data", "persistentVolumeClaim": {"claimName": "agentmoor-data"}},
                                         {"name": "signing", "secret": {"secretName": "agentmoor-signing", "defaultMode": 288}},
                                         {"name": "config", "configMap": {"name": "agentmoor-platform"}},
                                         {"name": "tls", "secret": {"secretName": "agentmoor-tls", "defaultMode": 288}},
                                         {"name": "model", "secret": {"secretName": "agentmoor-model", "defaultMode": 288}},
                                         {"name": "temp", "emptyDir": {}}]}}}}
    # Both controllers run in this one platform Pod and therefore use one SA.
    role = {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": {"name": "agentmoor-turn-jobs", "namespace": "agentmoor"},
            "rules": [{"apiGroups": ["batch"], "resources": ["jobs"], "verbs": ["get", "create"]}]}
    binding = {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
               "metadata": {"name": "agentmoor-turn-jobs", "namespace": "agentmoor"},
               "subjects": [{"kind": "ServiceAccount", "name": "agentmoor-sandbox-controller", "namespace": "agentmoor"}],
               "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": "agentmoor-turn-jobs"}}
    pvc = {"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": "agentmoor-data", "namespace": "agentmoor"},
           "spec": {"accessModes": ["ReadWriteOnce"], "resources": {"requests": {"storage": "10Gi"}}}}
    return {"sandbox.json": deployment, "worker.json": worker, "turns.json": [{"scope": SCOPE, "pod_spec": pod}],
            "initial-job.json": initial, "platform.json": {"apiVersion": "v1", "kind": "List", "items": [role, binding, pvc, platform]}}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--model", required=True)
    parser.add_argument("--upstream", required=True)
    parser.add_argument("--service-ip", required=True)
    parser.add_argument("--output-dir", required=True, help="new directory for generated public configuration")
    args = parser.parse_args()
    files = render(args.image, args.model, args.upstream, args.service_ip)
    output = Path(args.output_dir)
    output.mkdir(mode=0o700)
    for name, value in files.items():
        (output / name).write_text(json.dumps(value, indent=2) + "\n")
    print(f"Wrote {len(files)} configuration files to {output}; review before kubectl apply.")


if __name__ == "__main__":
    main()
