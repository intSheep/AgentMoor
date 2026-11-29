#!/usr/bin/env python3
"""Render an operator-controlled code workflow; never contacts Kubernetes."""

import argparse
import importlib.util
import json
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
SCOPE = {"tenant": "example", "project": "code", "runtime": "code-job", "adapter": "codex"}
MODEL = "gpt-5.5"


def code_config():
    """The image/operator owns this recipe; it is never a task field."""
    return {"check_argv": ["/usr/local/bin/python3", "-I", "-m", "unittest", "discover", "-s", "tests", "-v"],
            "max_output_bytes": 65536}


def render(image, upstream, service_ip):
    spec = importlib.util.spec_from_file_location("agentmoor_first_task_config", ROOT / "examples/first-task/configure.py")
    base = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(base)
    files = base.render(image, MODEL, upstream, service_ip)
    execution = files["sandbox.json"]["profiles"][0]["execution"]
    execution["scope"] = dict(SCOPE)
    execution["code"] = code_config()
    files["worker.json"]["scope"] = dict(SCOPE)
    files["turns.json"][0]["scope"] = dict(SCOPE)
    files["initial-job.json"]["metadata"]["name"] = "first-code-task"
    files["initial-job.json"]["metadata"]["labels"]["agentmoor.io/example"] = "code-task"
    files["initial-job.json"]["spec"]["template"]["metadata"]["labels"]["agentmoor.io/example"] = "code-task"
    return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--upstream", required=True)
    parser.add_argument("--service-ip", required=True)
    parser.add_argument("--output-dir", required=True, help="new directory for reviewable public configuration")
    args = parser.parse_args()
    files = render(args.image, args.upstream, args.service_ip)
    output = Path(args.output_dir)
    output.mkdir(mode=0o700)
    for name, value in files.items():
        (output / name).write_text(json.dumps(value, indent=2) + "\n")
    print(f"Wrote {len(files)} code configuration files to {output}; review before kubectl apply.")


if __name__ == "__main__":
    main()
