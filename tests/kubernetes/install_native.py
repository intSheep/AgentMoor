"""Install the selected, checksum-pinned CLI into the disposable Linux test image."""
from contextlib import contextmanager
from pathlib import Path, PurePosixPath
import base64
import hashlib
import json
import platform
import shutil
import sys
import tarfile
import tempfile
import urllib.request


@contextmanager
def verified_package(url, digest):
    with tempfile.TemporaryFile() as archive, urllib.request.urlopen(url, timeout=120) as response:
        shutil.copyfileobj(response, archive)
        archive.seek(0)
        if hashlib.file_digest(archive, "sha512").digest() != base64.b64decode(digest):
            raise ValueError("CLI package checksum mismatch")
        archive.seek(0)
        with tarfile.open(fileobj=archive, mode="r:gz") as tar:
            yield tar


def binary(url, digest, member, executable):
    dest = Path("/usr/local/bin") / executable
    with verified_package(url, digest) as tar, dest.open("wb") as out:
        shutil.copyfileobj(tar.extractfile(member), out)
    dest.chmod(0o755)


def pi_bundle(architecture):
    # The official standalone release uses files relative to pi/pi. Keep the
    # complete verified bundle, including native modules, themes and resources.
    digests = {
        "arm64": "cd209cfc90fb94fb4b00ccd785a8d64a4a154f924e52f88febeb6cf36d5c9a24",
        "x64": "42f7ed67e83f727fe51dd2746d50dc45c7d1784159a9518296a282402ac68f4a",
    }
    url = f"https://github.com/earendil-works/pi/releases/download/v1.7.0/pi-linux-{architecture}.tar.gz"
    with tempfile.TemporaryFile() as archive, urllib.request.urlopen(url, timeout=120) as response:
        size = 0
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > 256 << 20:
                raise ValueError("Pi archive exceeds download bound")
            archive.write(chunk)
        archive.seek(0)
        if hashlib.file_digest(archive, "sha256").hexdigest() != digests[architecture]:
            raise ValueError("Pi package checksum mismatch")
        archive.seek(0)
        with tarfile.open(fileobj=archive, mode="r:gz") as tar:
            members = tar.getmembers()
            if len(members) > 4096 or sum(member.size for member in members) > 512 << 20:
                raise ValueError("Pi extracted bundle exceeds bound")
            names = set()
            for member in members:
                path = PurePosixPath(member.name)
                if (path.is_absolute() or ".." in path.parts or not path.parts or path.parts[0] != "pi"
                        or not (member.isfile() or member.isdir()) or str(path) in names):
                    raise ValueError("unsafe Pi bundle member")
                names.add(str(path))
            if "pi/pi" not in names or "pi/package.json" not in names:
                raise ValueError("Pi bundle is missing its executable or package metadata")
            Path("/opt/pi").mkdir(parents=True, exist_ok=False)
            tar.extractall("/opt", filter="data")
    executable = Path("/opt/pi/pi")
    if executable.is_symlink() or not executable.is_file():
        raise ValueError("Pi executable must be a regular file")
    executable.chmod(0o755)
    Path("/usr/local/bin/pi").symlink_to(executable)


def kimi_bundle(architecture):
    # Kimi Code 2.8.1's complete standalone bundle contains one executable.
    # It is distinct from both the archived Python kimi-cli and Desktop.
    digests = {
        "arm64": "1951e624991a9497405f4a49de84b039ce13c83cfbc28d64ebf7df8d92fff7cc",
        "x64": "5d6fc22fc49b4c4a1cfc8d61e3fe7ae64a247636dea73796029840e1cbb7efdb",
    }
    url = ("https://github.com/MoonshotAI/kimi-code/releases/download/"
           f"%40moonshot-ai/kimi-code%402.8.1/kimi-code-linux-{architecture}.tar.gz")
    with tempfile.TemporaryFile() as archive, urllib.request.urlopen(url, timeout=120) as response:
        size = 0
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > 256 << 20:
                raise ValueError("Kimi archive exceeds download bound")
            archive.write(chunk)
        archive.seek(0)
        if hashlib.file_digest(archive, "sha256").hexdigest() != digests[architecture]:
            raise ValueError("Kimi package checksum mismatch")
        archive.seek(0)
        with tarfile.open(fileobj=archive, mode="r:gz") as tar:
            members = tar.getmembers()
            if (len(members) != 1 or members[0].name != "kimi" or not members[0].isfile()
                    or members[0].size > 512 << 20):
                raise ValueError("unexpected Kimi standalone bundle")
            destination = Path("/opt/kimi-code")
            destination.mkdir(parents=True, exist_ok=False)
            tar.extractall(destination, filter="data")
    executable = destination / "kimi"
    if executable.is_symlink() or not executable.is_file():
        raise ValueError("Kimi executable must be a regular file")
    executable.chmod(0o755)
    Path("/usr/local/bin/kimi").symlink_to(executable)


def copilot_bundle(architecture):
    # Official NPM platform packages, not the conflicting standalone channel.
    # These archive SHA256 pins were also checked against fixed official SHA512.
    packages = {
        "arm64": ("43b8636625afff2a7fa5045988d9ee099f5ab151adf15ef939224f01c38ff70f",
                  "51464060afd2e80fbd1b3b4bd6dc56e59c8d870d6fe486d3fd104036980a03e3"),
        "x64": ("bf4e4f2bdcbc266add80ae12759509e7307c6f7dd60b01987957a4c24884613d",
                "4f93eefa76204698601ed4d695cd2c679dc9b52f2c14baa0938cc8f1b4ffa280"),
    }
    archive_sha, executable_sha = packages[architecture]
    name = "copilot-linux-" + architecture
    url = f"https://registry.npmjs.org/@github/{name}/-/{name}-1.0.117.tgz"
    with tempfile.TemporaryFile() as archive, urllib.request.urlopen(url, timeout=120) as response:
        size = 0
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > 256 << 20:
                raise ValueError("Copilot package exceeds download bound")
            archive.write(chunk)
        archive.seek(0)
        if hashlib.file_digest(archive, "sha256").hexdigest() != archive_sha:
            raise ValueError("Copilot NPM archive checksum mismatch")
        archive.seek(0)
        with tarfile.open(fileobj=archive, mode="r:gz") as tar:
            members = tar.getmembers()
            expected = {"package/copilot", "package/package.json", "package/LICENSE.md",
                        "package/README.md", "package/Unicode.LICENSE.txt"}
            if (len(members) != len(expected) or {entry.name for entry in members} != expected
                    or any(not entry.isfile() or entry.size > 512 << 20 for entry in members)):
                raise ValueError("unexpected Copilot NPM platform package")
            metadata = tar.getmember("package/package.json")
            if metadata.size > 8192:
                raise ValueError("Copilot package metadata exceeds bound")
            package = json.load(tar.extractfile(metadata))
            if (package.get("name") != "@github/" + name or package.get("version") != "1.0.117"
                    or package.get("os") != ["linux"] or package.get("cpu") != [architecture]
                    or package.get("libc") != ["glibc"] or package.get("bin") != {name: "copilot"}):
                raise ValueError("Copilot NPM platform/version mismatch")
            destination = Path("/opt/copilot")
            destination.mkdir(parents=True, exist_ok=False)
            executable = destination / "copilot"
            with tar.extractfile("package/copilot") as source, executable.open("xb") as out:
                shutil.copyfileobj(source, out)
            with executable.open("rb") as source:
                if hashlib.file_digest(source, "sha256").hexdigest() != executable_sha:
                    raise ValueError("Copilot executable checksum mismatch")
    executable.chmod(0o755)
    Path("/usr/local/bin/copilot").symlink_to(executable)


arch = {"aarch64": "arm64", "x86_64": "x64"}[platform.machine()]

agent = sys.argv[1]
if agent == "claude-code":
    name = "claude-code-linux-" + arch
    url = f"https://registry.npmjs.org/@anthropic-ai/{name}/-/{name}-2.1.330.tgz"
    member, exe = "package/claude", "claude"
    digests = {
        "arm64": "V4yanAY5EA5UpwwRPtjSfqDbNqAlUJeVn3NYZw2AgmRHjdpSsLtHAzbxRXfkAnbjwTXzE0uedjQxUY02ARPcsA==",
        "x64": "9Gn+V7DtJ8M1nztP9CeDVl9g3RtrepI7rOFTyPRRnZe8D6zebIHKmC7OvBauucuAP0X0k85SDN/LPVZyjsGezQ==",
    }
elif agent == "codex":
    url = f"https://registry.npmjs.org/@openai/codex/-/codex-0.171.0-alpha.13-linux-{arch}.tgz"
    member = f"package/vendor/{platform.machine()}-unknown-linux-musl/bin/codex"
    exe = "codex"
    digests = {
        "arm64": "SgY5yDT6bCSIOSX1cV1p4Exq27nRRd7XKa+aHUh5p1DypcV6ZEygUvin326OQmgyM1gGCchpAEjDz9V3wmMZCQ==",
        "x64": "XJzxIb7fne875B7AuQPOoBS0Fltmc1CqEudZld4+hRQgSjofmpWdNdsfbFhAdTP4m/00il7df5c42MqyOfGDwg==",
    }
elif agent == "opencode":
    name = "opencode-linux-" + arch + ("-baseline" if arch == "x64" else "")
    url = f"https://registry.npmjs.org/{name}/-/{name}-1.19.6.tgz"
    member, exe = "package/bin/opencode", "opencode"
    digests = {
        "arm64": "WnlZe6BgxKMeauniWrfiKNSq2tkz4FGwAdsBMeN5WPwsxURVu6Qm2eQuv1SvmJYGEmNKxyVfX3m1worvcP+c9Q==",
        "x64": "514i1cj8ZGcgQKXg3EqAe2YVV5ID7EK3u6LuIqsSPhpVnWDwWjiJejYzhOWHbRMYpfbVbt6DHabs9BUbwHn7zg==",
    }
elif agent == "gemini-cli":
    name = "node-linux-" + arch
    node_digest = {
        "arm64": "IZx0J52/1NDwAsY2iyWR9nlPIYuYviTWetjj8+ElvYQh2+XRhLfCfkbFEF/2O5vGI2hcUbyPNHV+nz342FbJXw==",
        "x64": "KHsob+Fv9YerATvYujMbiyJqnRCvLtrcr/eTNqRqiOSGp97EOiRP1yP47+knGgQ/xnc3XY8xzkW587dlZzNqRA==",
    }
    binary(f"https://registry.npmjs.org/{name}/-/{name}-24.22.3.tgz", node_digest[arch], "package/bin/node", "node")
    with verified_package("https://registry.npmjs.org/@google/gemini-cli/-/gemini-cli-0.70.0.tgz",
                          "5gilVH8BI2bjSCf+X6zgGpT75bLWzK9UoZS1akjaaBwgWhm1durzKkNC1M3FamcW40YoqV0PDi4hRCIsY3f9Sg==") as tar:
        tar.extractall("/opt/gemini", filter="data")
    script = Path("/opt/gemini/package/bundle/gemini.js")
    script.chmod(0o755)
    Path("/usr/local/bin/gemini").symlink_to(script)
    sys.exit(0)
elif agent == "pi":
    pi_bundle(arch)
    sys.exit(0)
elif agent == "kimi":
    kimi_bundle(arch)
    sys.exit(0)
elif agent == "copilot":
    copilot_bundle(arch)
    sys.exit(0)
else:
    raise ValueError(agent)

binary(url, digests[arch], member, exe)
