import hashlib
import io
from pathlib import Path
import tarfile
import tempfile
import unittest

from install_rg import extract


class RipgrepInstall(unittest.TestCase):
    def package(self, symlink=False):
        raw = io.BytesIO()
        with tarfile.open(fileobj=raw, mode="w:gz") as archive:
            member = tarfile.TarInfo("release/rg")
            if symlink:
                member.type, member.linkname = tarfile.SYMTYPE, "/host/binary"
                archive.addfile(member)
            else:
                data = b"synthetic-rg-binary\n"
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
        return raw.getvalue()

    def test_verified_bytes_only_and_no_overwrite(self):
        raw = self.package()
        digest = hashlib.sha256(raw).hexdigest()
        with tempfile.TemporaryDirectory() as directory:
            dest = Path(directory) / "rg"
            with self.assertRaises(ValueError):
                extract(io.BytesIO(raw), "0" * 64, "release/rg", dest)
            self.assertFalse(dest.exists())
            extract(io.BytesIO(raw), digest, "release/rg", dest)
            self.assertEqual(dest.read_bytes(), b"synthetic-rg-binary\n")
            self.assertEqual(dest.stat().st_mode & 0o777, 0o755)
            with self.assertRaises(FileExistsError):
                extract(io.BytesIO(raw), digest, "release/rg", dest)
            self.assertEqual(dest.read_bytes(), b"synthetic-rg-binary\n")

    def test_symlink_is_not_installed(self):
        raw = self.package(symlink=True)
        with tempfile.TemporaryDirectory() as directory:
            dest = Path(directory) / "rg"
            with self.assertRaises(ValueError):
                extract(io.BytesIO(raw), hashlib.sha256(raw).hexdigest(), "release/rg", dest)
            self.assertFalse(dest.exists())
