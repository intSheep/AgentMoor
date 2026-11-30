import hashlib
import io
from pathlib import Path
import tarfile
import tempfile
import unittest
from contextlib import contextmanager
from unittest.mock import patch

import install_rg as rg
from install_rg import extract


class RipgrepInstall(unittest.TestCase):
    def package(self, symlink=False, *, name="release/rg", data=b"synthetic-rg-binary\n"):
        raw = io.BytesIO()
        with tarfile.open(fileobj=raw, mode="w:gz") as archive:
            member = tarfile.TarInfo(name)
            if symlink:
                member.type, member.linkname = tarfile.SYMTYPE, "/host/binary"
                archive.addfile(member)
            else:
                member.size = len(data)
                archive.addfile(member, io.BytesIO(data))
        return raw.getvalue()

    def test_verified_bytes_only_and_no_overwrite(self):
        raw = self.package()
        digest = hashlib.sha256(raw).hexdigest()
        with tempfile.TemporaryDirectory() as directory:
            dest = Path(directory).resolve() / "rg"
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
            dest = Path(directory).resolve() / "rg"
            with self.assertRaises(ValueError):
                extract(io.BytesIO(raw), hashlib.sha256(raw).hexdigest(), "release/rg", dest)
            self.assertFalse(dest.exists())

    def test_fixed_sources_remain_unchanged(self):
        self.assertEqual(rg.RELEASE, "15.1.0")
        self.assertEqual(rg.MAX_BYTES, 32 << 20)
        self.assertEqual(rg.PACKAGES, {
            "aarch64": ("aarch64-unknown-linux-gnu", "2b661c6ef508e902f388e9098d9c4c5aca72c87b55922d94abdba830b4dc885e"),
            "x86_64": ("x86_64-unknown-linux-musl", "1c9297be4a084eea7ecaedf93eb03d058d6faae29bbc57ecdaf5063921491599")})

    def test_missing_or_empty_member_never_creates_destination(self):
        for raw in (self.package(name="release/other"), self.package(data=b"")):
            with self.subTest(raw_sha=hashlib.sha256(raw).hexdigest()), tempfile.TemporaryDirectory() as directory:
                dest = Path(directory).resolve() / "rg"
                with self.assertRaises((KeyError, ValueError)):
                    extract(io.BytesIO(raw), hashlib.sha256(raw).hexdigest(), "release/rg", dest)
                self.assertEqual(list(dest.parent.iterdir()), [])

    def test_oversized_regular_member_is_rejected_before_copy(self):
        raw = b"synthetic-archive"
        member = tarfile.TarInfo("release/rg")
        member.size = rg.MAX_BYTES + 1
        with tempfile.TemporaryDirectory() as directory, patch.object(rg.tarfile, 'open') as package:
            package.return_value.__enter__.return_value.getmember.return_value = member
            dest = Path(directory).resolve() / "rg"
            with self.assertRaises(ValueError):
                extract(io.BytesIO(raw), hashlib.sha256(raw).hexdigest(), "release/rg", dest)
            self.assertEqual(list(dest.parent.iterdir()), [])

    def test_copy_or_publication_failure_removes_only_stage_and_preserves_old_entrypoint(self):
        raw = self.package()
        for failure in ('copy', 'publish'):
            for old in (False, True):
                with self.subTest(failure=failure, old=old), tempfile.TemporaryDirectory() as directory:
                    dest = Path(directory).resolve() / "rg"
                    if old:
                        dest.write_bytes(b'old-rg')
                        dest.chmod(0o711)

                    def interrupted(_source, output, **_kwargs):
                        output.write(b'partial')
                        raise OSError('synthetic copy failure')

                    guard = (patch.object(rg, 'copy_exact', side_effect=interrupted) if failure == 'copy'
                             else patch.object(rg, 'publish_file_noreplace', side_effect=PermissionError('synthetic chmod/publish failure')))
                    with guard, self.assertRaises(OSError):
                        extract(io.BytesIO(raw), hashlib.sha256(raw).hexdigest(), "release/rg", dest)
                    if old:
                        self.assertEqual(dest.read_bytes(), b'old-rg')
                        self.assertEqual(dest.stat().st_mode & 0o777, 0o711)
                    else:
                        self.assertFalse(dest.exists())
                    self.assertEqual(list(dest.parent.iterdir()), [dest] if old else [])

    def test_destination_symlink_is_not_followed_or_replaced(self):
        raw = self.package()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            old, dest = root / 'old', root / 'rg'
            old.write_bytes(b'canary')
            dest.symlink_to(old)
            inode = dest.lstat().st_ino
            with self.assertRaises(FileExistsError):
                extract(io.BytesIO(raw), hashlib.sha256(raw).hexdigest(), "release/rg", dest)
            self.assertTrue(dest.is_symlink())
            self.assertEqual(dest.lstat().st_ino, inode)
            self.assertEqual(old.read_bytes(), b'canary')
            self.assertEqual({p.name for p in root.iterdir()}, {'old', 'rg'})

    def test_install_passes_fixed_url_digest_and_download_bound_to_shared_helper(self):
        target = rg.PACKAGES['aarch64'][0]
        name = 'ripgrep-' + rg.RELEASE + '-' + target
        raw = self.package(name=name + '/rg')
        digest = hashlib.sha256(raw).hexdigest()

        @contextmanager
        def downloaded(*_args, **_kwargs):
            yield io.BytesIO(raw), {}

        with (tempfile.TemporaryDirectory() as directory,
              patch.object(rg.platform, 'machine', return_value='aarch64'),
              patch.object(rg, 'PACKAGES', {'aarch64': (target, digest)}),
              patch.object(rg, 'download_verified', side_effect=downloaded) as download):
            dest = Path(directory).resolve() / 'rg'
            rg.install(destination=dest)
            self.assertEqual(dest.read_bytes(), b'synthetic-rg-binary\n')
            self.assertEqual(dest.stat().st_mode & 0o777, 0o755)
        download.assert_called_once_with('https://github.com/BurntSushi/ripgrep/releases/download/15.1.0/' + name + '.tar.gz',
                                         algorithm='sha256', digest=bytes.fromhex(digest), max_bytes=32 << 20,
                                         label=name)
