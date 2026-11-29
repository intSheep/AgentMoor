"""Install OpenCode's pinned Skill discovery dependency during trusted build."""
from pathlib import Path
import hashlib
import platform
import shutil
import tarfile
import tempfile
import urllib.request

RELEASE = "15.1.0"
PACKAGES = {
    "aarch64": ("aarch64-unknown-linux-gnu", "2b661c6ef508e902f388e9098d9c4c5aca72c87b55922d94abdba830b4dc885e"),
    "x86_64": ("x86_64-unknown-linux-musl", "1c9297be4a084eea7ecaedf93eb03d058d6faae29bbc57ecdaf5063921491599"),
}
MAX_BYTES = 32 << 20


def extract(archive, digest, member, destination):
    archive.seek(0)
    if hashlib.file_digest(archive, "sha256").hexdigest() != digest:
        raise ValueError("ripgrep package checksum mismatch")
    archive.seek(0)
    with tarfile.open(fileobj=archive, mode="r:gz") as package:
        entry = package.getmember(member)
        if not entry.isfile() or not 0 < entry.size <= MAX_BYTES:
            raise ValueError("ripgrep must be a bounded regular binary")
        with package.extractfile(entry) as src, destination.open("xb") as dst:
            shutil.copyfileobj(src, dst)
    destination.chmod(0o755)


def install():
    target, digest = PACKAGES[platform.machine()]
    name = "ripgrep-" + RELEASE + "-" + target
    url = "https://github.com/BurntSushi/ripgrep/releases/download/" + RELEASE + "/" + name + ".tar.gz"
    with tempfile.TemporaryFile() as archive, urllib.request.urlopen(url, timeout=120) as response:
        size = 0
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > MAX_BYTES:
                raise ValueError("ripgrep download exceeds bound")
            archive.write(chunk)
        extract(archive, digest, name + "/rg", Path("/usr/local/bin/rg"))


if __name__ == "__main__":
    install()
