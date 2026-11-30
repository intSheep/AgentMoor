"""Install fixed native CLIs; downloaded contents are never executed here.

Package channels and pins are unchanged. Generic NPM limits are policy ceilings;
Gemini/Node inventory facts come from a fixed-archive static receipt. Neither
synthetic installer tests nor static inspection prove actual runtime behavior.
"""
from contextlib import contextmanager
from dataclasses import dataclass
from pathlib import Path, PurePosixPath
import base64
import hashlib
import json
import platform
import sys
import tarfile

from install_assets import (copy_exact, download_verified, publish_directory_noreplace,
                            publish_file_noreplace, publish_symlink_noreplace,
                            stage_directory)


# Original per-architecture pins from c2143f0789330813c7633256adbfa8827e237bb922853100e8d5c13d6efd3d29.
PINS = {'claude-code': {'arm64': 'V4yanAY5EA5UpwwRPtjSfqDbNqAlUJeVn3NYZw2AgmRHjdpSsLtHAzbxRXfkAnbjwTXzE0uedjQxUY02ARPcsA==',
                 'x64': '9Gn+V7DtJ8M1nztP9CeDVl9g3RtrepI7rOFTyPRRnZe8D6zebIHKmC7OvBauucuAP0X0k85SDN/LPVZyjsGezQ=='},
 'codex': {'arm64': 'SgY5yDT6bCSIOSX1cV1p4Exq27nRRd7XKa+aHUh5p1DypcV6ZEygUvin326OQmgyM1gGCchpAEjDz9V3wmMZCQ==',
           'x64': 'XJzxIb7fne875B7AuQPOoBS0Fltmc1CqEudZld4+hRQgSjofmpWdNdsfbFhAdTP4m/00il7df5c42MqyOfGDwg=='},
 'opencode': {'arm64': 'WnlZe6BgxKMeauniWrfiKNSq2tkz4FGwAdsBMeN5WPwsxURVu6Qm2eQuv1SvmJYGEmNKxyVfX3m1worvcP+c9Q==',
              'x64': '514i1cj8ZGcgQKXg3EqAe2YVV5ID7EK3u6LuIqsSPhpVnWDwWjiJejYzhOWHbRMYpfbVbt6DHabs9BUbwHn7zg=='},
 'node': {'arm64': 'IZx0J52/1NDwAsY2iyWR9nlPIYuYviTWetjj8+ElvYQh2+XRhLfCfkbFEF/2O5vGI2hcUbyPNHV+nz342FbJXw==',
          'x64': 'KHsob+Fv9YerATvYujMbiyJqnRCvLtrcr/eTNqRqiOSGp97EOiRP1yP47+knGgQ/xnc3XY8xzkW587dlZzNqRA=='},
 'pi': {'arm64': 'cd209cfc90fb94fb4b00ccd785a8d64a4a154f924e52f88febeb6cf36d5c9a24',
        'x64': '42f7ed67e83f727fe51dd2746d50dc45c7d1784159a9518296a282402ac68f4a'},
 'kimi': {'arm64': '1951e624991a9497405f4a49de84b039ce13c83cfbc28d64ebf7df8d92fff7cc',
          'x64': '5d6fc22fc49b4c4a1cfc8d61e3fe7ae64a247636dea73796029840e1cbb7efdb'},
 'copilot': {'arm64': ('43b8636625afff2a7fa5045988d9ee099f5ab151adf15ef939224f01c38ff70f',
                       '51464060afd2e80fbd1b3b4bd6dc56e59c8d870d6fe486d3fd104036980a03e3'),
             'x64': ('bf4e4f2bdcbc266add80ae12759509e7307c6f7dd60b01987957a4c24884613d',
                     '4f93eefa76204698601ed4d695cd2c679dc9b52f2c14baa0938cc8f1b4ffa280')}}

VERSIONS = {"claude-code": "2.1.330", "codex": "0.171.0-alpha.13", "opencode": "1.19.6",
            "gemini-cli": "0.70.0", "pi": "1.7.0", "kimi": "2.8.1", "copilot": "1.0.117"}
ARCHITECTURES = {"aarch64": "arm64", "x86_64": "x64"}
# Policy ceilings. Pi/Kimi/Copilot retain their original download/member bounds.
DOWNLOAD_LIMIT = 256 << 20
MEMBER_LIMIT = 512 << 20
TREE_LIMIT = 512 << 20
MEMBER_COUNT_LIMIT = 4096
COPILOT_MEMBERS = frozenset({"package/copilot", "package/package.json", "package/LICENSE.md",
                             "package/README.md", "package/Unicode.LICENSE.txt"})
GEMINI_DIGEST = "5gilVH8BI2bjSCf+X6zgGpT75bLWzK9UoZS1akjaaBwgWhm1durzKkNC1M3FamcW40YoqV0PDi4hRCIsY3f9Sg=="
GEMINI_WRAPPER = b'#!/bin/sh\nexec /opt/gemini/node /opt/gemini/package/bundle/gemini.js "$@"\n'
# Static official archive gate: report SHA256 aa11f85607f509634916da8e6bfc6fd41015ba4092828fd59cd4f285128ee381.
GEMINI_PROFILE = {
    "archive_bytes": 20843530, "count": 455, "total": 98502179, "single": 17536810,
    "metadata_bytes": 705,
    "metadata_sha256": "02f4de62817d2e1459d7e3c4199ff6af51a2bc6ebec247ede389bff276bb0956",
    "selected_bytes": 6068,
    "selected_sha256": "0019c403e7f28af9bbd21ebed40c27951bd7910cf9ff6b072ee6c35877697a67",
}
NODE_PROFILES = {
    "arm64": {"archive_bytes": 52676085, "count": 2818, "total": 185520457, "single": 123446736,
              "metadata_bytes": 349,
              "metadata_sha256": "0dd7307c66bbfb0091b8ecee48a1afd2f6dc5ca880fda8e699fe78d855daff0a",
              "selected_bytes": 123446736,
              "selected_sha256": "8f9c2a55879e9705cb285b6cdd649d95df642c6720f052cb30f300d2677da99f"},
    "x64": {"archive_bytes": 52752166, "count": 2818, "total": 188965753, "single": 126891984,
            "metadata_bytes": 345,
            "metadata_sha256": "85623d4419869525e1ca8135bb55bb0a0c0b4e2f78801b61aa81553d6cb1fed1",
            "selected_bytes": 126891984,
            "selected_sha256": "a7ec1b37e6ff9d187e4198c5b6df9a4eb1c74dd31804fb3bac55cc4ceca1ac01"},
}


@dataclass(frozen=True)
class Package:
    label: str
    url: str
    algorithm: str
    digest: bytes
    member: str = ""


def packages(agent, architecture):
    """Return only fixed official packages; no task/user URL or version is accepted."""
    if agent not in VERSIONS or architecture not in ("arm64", "x64"):
        raise ValueError("unsupported native package or architecture")
    npm = "https://registry.npmjs.org/"
    if agent == "claude-code":
        name = "claude-code-linux-" + architecture
        url, member = f"{npm}@anthropic-ai/{name}/-/{name}-2.1.330.tgz", "package/claude"
    elif agent == "codex":
        triple = {"arm64": "aarch64", "x64": "x86_64"}[architecture]
        url = f"{npm}@openai/codex/-/codex-0.171.0-alpha.13-linux-{architecture}.tgz"
        member = f"package/vendor/{triple}-unknown-linux-musl/bin/codex"
    elif agent == "opencode":
        name = "opencode-linux-" + architecture + ("-baseline" if architecture == "x64" else "")
        url, member = f"{npm}{name}/-/{name}-1.19.6.tgz", "package/bin/opencode"
    elif agent == "gemini-cli":
        name = "node-linux-" + architecture
        return (Package("gemini-node", f"{npm}{name}/-/{name}-24.22.3.tgz", "sha512",
                        base64.b64decode(PINS["node"][architecture], validate=True), "package/bin/node"),
                Package(agent, f"{npm}@google/gemini-cli/-/gemini-cli-0.70.0.tgz", "sha512",
                        base64.b64decode(GEMINI_DIGEST, validate=True)))
    elif agent == "pi":
        return (Package(agent, "https://github.com/earendil-works/pi/releases/download/"
                        f"v1.7.0/pi-linux-{architecture}.tar.gz", "sha256",
                        bytes.fromhex(PINS[agent][architecture])),)
    elif agent == "kimi":
        return (Package(agent, "https://github.com/MoonshotAI/kimi-code/releases/download/"
                        f"%40moonshot-ai/kimi-code%402.8.1/kimi-code-linux-{architecture}.tar.gz", "sha256",
                        bytes.fromhex(PINS[agent][architecture])),)
    else:
        name = "copilot-linux-" + architecture
        return (Package(agent, f"{npm}@github/{name}/-/{name}-1.0.117.tgz", "sha256",
                        bytes.fromhex(PINS[agent][architecture][0])),)
    return (Package(agent, url, "sha512", base64.b64decode(PINS[agent][architecture], validate=True), member),)


def _members(tar, *, root, count=MEMBER_COUNT_LIMIT, total=TREE_LIMIT, single=MEMBER_LIMIT):
    """Inspect bounded headers before writing; never extract archive paths wholesale."""
    members, size = {}, 0
    for member in tar:
        name = member.name
        if member.isdir() and name.endswith("/"):
            name = name[:-1]
        path = PurePosixPath(name)
        if (not name or len(name.encode("utf-8")) > 4096 or "\\" in name
                or any(ord(c) < 32 or ord(c) == 127 for c in name)
                or path.is_absolute() or ".." in path.parts or str(path) != name
                or not path.parts or path.parts[0] != root
                or not (member.isfile() or member.isdir()) or name in members
                or member.size < 0 or member.size > single
                or (member.isdir() and member.size != 0)):
            raise ValueError("unsafe native archive member")
        if len(members) >= count or size + member.size > total:
            raise ValueError("native archive exceeds extracted bound")
        members[name] = member
        size += member.size
    for name in members:
        for parent in PurePosixPath(name).parents:
            if str(parent) in members and not members[str(parent)].isdir():
                raise ValueError("native archive has a non-directory parent")
    return members


@contextmanager
def _archive(package, progress, *, root="package", count=MEMBER_COUNT_LIMIT, total=TREE_LIMIT, profile=None):
    limit = DOWNLOAD_LIMIT if profile is None else profile["archive_bytes"]
    with download_verified(package.url, algorithm=package.algorithm, digest=package.digest,
                           max_bytes=limit, label=package.label) as (stream, _receipt):
        stream.seek(0, 2)
        size = stream.tell()
        stream.seek(0)
        if profile is not None and size != profile["archive_bytes"]:
            raise ValueError("unexpected fixed native archive size")
        _emit(progress, {"phase": "verified", "package": package.label, "source": package.url,
                         "algorithm": package.algorithm, "digest": package.digest.hex(), "bytes": size})
        with tarfile.open(fileobj=stream, mode="r:gz") as tar:
            if profile is None:
                members = _members(tar, root=root, count=count, total=total)
            else:
                members = _members(tar, root=root, count=profile["count"], total=profile["total"],
                                   single=profile["single"])
                if (len(members) != profile["count"] or sum(m.size for m in members.values()) != profile["total"]
                        or any(not m.isfile() for m in members.values())):
                    raise ValueError("unexpected fixed native archive inventory")
            yield tar, members


def _regular(members, name, *, positive=False):
    member = members.get(name)
    if member is None or not member.isfile() or (positive and member.size == 0):
        raise ValueError("native archive is missing a regular member")
    return member


def _fixed_metadata(tar, members, profile, expected):
    member = _regular(members, "package/package.json", positive=True)
    if member.size != profile["metadata_bytes"]:
        raise ValueError("unexpected fixed native package metadata size")
    with tar.extractfile(member) as source:
        data = source.read(member.size)
    if hashlib.sha256(data).hexdigest() != profile["metadata_sha256"]:
        raise ValueError("fixed native package metadata checksum mismatch")
    metadata = json.loads(data)
    if not isinstance(metadata, dict) or any(metadata.get(k) != v for k, v in expected.items()):
        raise ValueError("fixed native package metadata mismatch")


def _fixed_selected(members, name, profile):
    member = _regular(members, name, positive=True)
    if member.size != profile["selected_bytes"]:
        raise ValueError("unexpected fixed native executable size")
    return member


def _copy(tar, member, dest, *, mode=None):
    dest.parent.mkdir(parents=True, exist_ok=True)
    with tar.extractfile(member) as source, dest.open("xb") as out:
        copy_exact(source, out, size=member.size, max_bytes=MEMBER_LIMIT)
    dest.chmod((member.mode & 0o777) if mode is None else mode)


def _copy_tree(tar, members, dest, *, strip=""):
    for name, member in sorted(members.items()):
        relative = name[len(strip):] if strip else name
        if not relative:
            continue
        target = dest / relative
        if member.isdir():
            target.mkdir(parents=True, exist_ok=True)
        else:
            _copy(tar, member, target)
    # Set explicit and implicit directory modes after copying, independently of umask.
    modes = {}
    for name, member in members.items():
        relative = name[len(strip):] if strip else name
        if member.isdir() and relative:
            modes[relative] = member.mode & 0o777
    for directory in sorted((p for p in dest.rglob("*") if p.is_dir()), reverse=True):
        directory.chmod(modes.get(directory.relative_to(dest).as_posix(), 0o755))


def _sha(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def _tree_sha(root):
    """Length-framed tree receipt; no native bytes, prose, or private paths are logged."""
    digest = hashlib.sha256()
    for path in sorted(root.rglob("*")):
        name = path.relative_to(root).as_posix().encode()
        kind = b"d" if path.is_dir() else b"f"
        data = b"" if path.is_dir() else bytes.fromhex(_sha(path))
        mode = (path.stat().st_mode & 0o777).to_bytes(2, "big")
        for field in (name, kind, mode, data):
            digest.update(len(field).to_bytes(8, "big"))
            digest.update(field)
    return digest.hexdigest()


def _emit(progress, row):
    if progress is not None:
        progress(row)


def _install(agent, architecture, prefix, progress):
    specs = packages(agent, architecture)  # Validate before filesystem/network I/O.
    bindir, opt = prefix / "usr/local/bin", prefix / "opt"
    executable = {"claude-code": "claude", "gemini-cli": "gemini"}.get(agent, agent)
    destination = bindir / executable
    if agent in ("claude-code", "codex", "opencode"):
        with _archive(specs[0], progress) as (tar, members), stage_directory(destination) as scratch:
            staged = scratch / "binary"
            _copy(tar, _regular(members, specs[0].member, positive=True), staged, mode=0o755)
            binary_sha = _sha(staged)
            publish_file_noreplace(staged, destination)
        return {"binary_sha256": binary_sha}

    bundle_destination = opt / {"pi": "pi", "kimi": "kimi-code", "copilot": "copilot",
                                "gemini-cli": "gemini"}[agent]
    with stage_directory(bundle_destination) as scratch:
        bundle = scratch / "bundle"
        bundle.mkdir(mode=0o755)
        if agent == "gemini-cli":
            node_profile = NODE_PROFILES[architecture]
            with _archive(specs[0], progress, profile=node_profile) as (tar, members):
                _fixed_metadata(tar, members, node_profile,
                                {"name": "node-linux-" + architecture, "version": "24.22.3",
                                 "os": "linux", "cpu": architecture, "bin": {"node": "bin/node"}})
                _copy(tar, _fixed_selected(members, specs[0].member, node_profile), bundle / "node", mode=0o755)
            if _sha(bundle / "node") != node_profile["selected_sha256"]:
                raise ValueError("Node executable checksum mismatch")
            with _archive(specs[1], progress, profile=GEMINI_PROFILE) as (tar, members):
                _fixed_metadata(tar, members, GEMINI_PROFILE,
                                {"name": "@google/gemini-cli", "version": "0.70.0", "type": "module",
                                 "bin": {"gemini": "bundle/gemini.js"}})
                _fixed_selected(members, "package/bundle/gemini.js", GEMINI_PROFILE)
                _copy_tree(tar, members, bundle)
            target = bundle / "package/bundle/gemini.js"
            if _sha(target) != GEMINI_PROFILE["selected_sha256"]:
                raise ValueError("Gemini entry script checksum mismatch")
            target.chmod(0o755)
        elif agent == "pi":
            with _archive(specs[0], progress, root="pi") as (tar, members):
                _regular(members, "pi/pi", positive=True)
                _regular(members, "pi/package.json", positive=True)
                _copy_tree(tar, members, bundle, strip="pi/")
            target = bundle / "pi"
            target.chmod(0o755)
        elif agent == "kimi":
            with _archive(specs[0], progress, root="kimi", count=1) as (tar, members):
                if set(members) != {"kimi"}:
                    raise ValueError("unexpected Kimi standalone bundle")
                _copy(tar, _regular(members, "kimi", positive=True), bundle / "kimi", mode=0o755)
            target = bundle / "kimi"
        else:
            with _archive(specs[0], progress, count=5, total=5 * MEMBER_LIMIT) as (tar, members):
                if set(members) != COPILOT_MEMBERS or any(not m.isfile() for m in members.values()):
                    raise ValueError("unexpected Copilot NPM platform package")
                metadata = _regular(members, "package/package.json", positive=True)
                if metadata.size > 8192:
                    raise ValueError("Copilot package metadata exceeds bound")
                with tar.extractfile(metadata) as source:
                    package = json.loads(source.read(metadata.size))
                name = "copilot-linux-" + architecture
                if (not isinstance(package, dict) or package.get("name") != "@github/" + name
                        or package.get("version") != "1.0.117" or package.get("os") != ["linux"]
                        or package.get("cpu") != [architecture] or package.get("libc") != ["glibc"]
                        or package.get("bin") != {name: "copilot"}):
                    raise ValueError("Copilot NPM platform/version mismatch")
                _regular(members, "package/copilot", positive=True)
                _copy_tree(tar, members, bundle, strip="package/")
            target = bundle / "copilot"
            if _sha(target) != PINS["copilot"][architecture][1]:
                raise ValueError("Copilot executable checksum mismatch")
            target.chmod(0o755)
        bundle.chmod(0o755)
        result = {"binary_sha256": _sha(target), "bundle_sha256": _tree_sha(bundle)}
        # No multi-root rollback: a complete published bundle remains if entry publication fails.
        if agent == "gemini-cli":
            # The public wrapper is staged on its own target filesystem, not under /opt.
            with stage_directory(destination) as entry_scratch:
                entry = entry_scratch / "entry"
                with entry.open("xb") as out:
                    out.write(GEMINI_WRAPPER)
                publish_directory_noreplace(bundle, bundle_destination)
                publish_file_noreplace(entry, destination)
        else:
            publish_directory_noreplace(bundle, bundle_destination)
            publish_symlink_noreplace(destination, str(Path("/opt") / bundle_destination.name / executable))
        return result


def install(agent, architecture, *, prefix=Path("/"), progress=None):
    """Internal prefix seam exists only for data-only tests, never a CLI/task option."""
    packages(agent, architecture)
    try:
        result = _install(agent, architecture, Path(prefix), progress)
    except Exception as error:
        try:
            _emit(progress, {"phase": "failed", "agent": agent, "version": VERSIONS[agent],
                             "architecture": architecture, "error_type": type(error).__name__})
        except Exception:
            pass  # Preserve the original install failure if receipt output also fails.
        raise
    receipt = {"phase": "installed", "agent": agent, "version": VERSIONS[agent],
               "architecture": architecture, **result}
    _emit(progress, receipt)
    return receipt


def main(argv=None):
    args = list(sys.argv[1:] if argv is None else argv)
    progress = args.count("--progress") == 1
    if progress:
        args.remove("--progress")
    if len(args) != 1 or args[0] not in VERSIONS:
        raise ValueError("expected one fixed native agent and optional --progress")
    architecture = ARCHITECTURES.get(platform.machine())
    if architecture is None:
        raise ValueError("unsupported native architecture")
    emit = (lambda row: print(json.dumps(row, sort_keys=True), flush=True)) if progress else None
    install(args[0], architecture, progress=emit)


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        # Do not print redirect queries, private paths, environment, or remote response text.
        print(json.dumps({"phase": "failed", "error_type": type(error).__name__}), file=sys.stderr)
        sys.exit(1)
