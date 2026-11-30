"""Install OpenCode's pinned Skill discovery dependency during trusted build."""
from pathlib import Path
import hashlib
import platform
import tarfile

from install_assets import copy_exact, download_verified, publish_file_noreplace, stage_directory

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
        with stage_directory(destination) as stage:
            staged = stage / "rg"
            with package.extractfile(entry) as src, staged.open("xb") as dst:
                copy_exact(src, dst, size=entry.size, max_bytes=MAX_BYTES)
            publish_file_noreplace(staged, destination)


def install(*, destination=Path("/usr/local/bin/rg")):
    target, digest = PACKAGES[platform.machine()]
    name = "ripgrep-" + RELEASE + "-" + target
    url = "https://github.com/BurntSushi/ripgrep/releases/download/" + RELEASE + "/" + name + ".tar.gz"
    with download_verified(url, algorithm="sha256", digest=bytes.fromhex(digest),
                           max_bytes=MAX_BYTES, label="ripgrep-" + RELEASE + "-" + target) as (archive, _receipt):
        extract(archive, digest, name + "/rg", destination)


if __name__ == "__main__":
    install()
