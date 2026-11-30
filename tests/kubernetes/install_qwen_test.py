"""Synthetic caller tests; no official package download or native execution."""
from contextlib import contextmanager
import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import install_qwen as qwen


def archive_bytes(entries):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode='w:gz') as archive:
        for name, data in entries:
            member = tarfile.TarInfo(name)
            member.size, member.mode = len(data), 0o644
            archive.addfile(member, io.BytesIO(data))
    return output.getvalue()


class QwenInstall(unittest.TestCase):
    node = b'synthetic-node-not-executed\n'
    license = b'synthetic-license\n'
    resources = [('package/package.json', b'{"synthetic":true}\n'),
                 ('package/cli-entry.js', b'not executable test data\n'),
                 ('package/resources/empty', b'')]

    @contextmanager
    def synthetic_packages(self, events=None):
        """Stub package validation, not a claim of official package shape."""
        events = events if events is not None else []
        node_archive = archive_bytes([('node-v24.22.3-linux-arm64/bin/node', self.node),
                                      ('node-v24.22.3-linux-arm64/LICENSE', self.license)])
        packages = {qwen.QWEN_URL: archive_bytes(self.resources),
                    'https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-arm64.tar.xz': node_archive}

        @contextmanager
        def verified(url, digest, *, label):
            events.append(('verified', label))
            with tarfile.open(fileobj=io.BytesIO(packages[url]), mode='r:gz') as archive:
                yield archive

        def validated(archive):
            events.append(('qwen-validator',))
            return archive.getmembers()

        with (patch.object(qwen, 'verified_archive', side_effect=verified),
              patch.object(qwen, 'qwen_members', side_effect=validated),
              patch.object(qwen, 'NODE', {'arm64': ('a' * 64, hashlib.sha256(self.node).hexdigest())})):
            yield events

    def prefix(self, directory):
        root = Path(directory).resolve()
        (root / 'opt').mkdir()
        (root / 'usr/local/bin').mkdir(parents=True)
        return root

    def assert_no_scratch(self, root):
        self.assertEqual(sorted(p.name for p in (root / 'opt').iterdir()),
                         sorted(p.name for p in (root / 'opt').iterdir() if p.name in ('qwen-node', 'qwen-code')))
        self.assertEqual(sorted(p.name for p in (root / 'usr/local/bin').iterdir()),
                         ['qwen'] if (root / 'usr/local/bin/qwen').exists() else [])

    def test_fixed_sources_and_wrapper_are_unchanged(self):
        self.assertEqual(qwen.QWEN_URL, 'https://registry.npmjs.org/@qwen-code/qwen-code/-/qwen-code-0.29.0.tgz')
        self.assertEqual(qwen.QWEN_SHA256, 'c4c453267d95929a8ebf684dc1648ea6f7baf104ed5acd3108503115a0a9663e')
        self.assertEqual(qwen.QWEN_PACKAGE_SHA256, 'e288b0272a97a32b0b1271b581029a1282c6540a500deb5cd3664fa66571f3ae')
        self.assertEqual(qwen.NODE, {
            'arm64': ('6e51a2ada00f0011cc266f65d98922b403d7ad88f809ca2aa615a5fe1ce6e86c', '8f9c2a55879e9705cb285b6cdd649d95df642c6720f052cb30f300d2677da99f'),
            'x64': ('4f2b175a6d53a5c617a80dba2676238a0688cef28c6da4eba35c7d844e66fcfb', 'a7ec1b37e6ff9d187e4198c5b6df9a4eb1c74dd31804fb3bac55cc4ceca1ac01')})
        self.assertEqual(qwen.WRAPPER, b'#!/bin/sh\nexec /opt/qwen-node/node /opt/qwen-code/cli-entry.js "$@"\n')

    def test_verified_archive_uses_bounded_shared_downloader(self):
        raw = archive_bytes([('package/resource', b'synthetic')])

        @contextmanager
        def downloaded(*args, **kwargs):
            yield io.BytesIO(raw), {}

        with patch.object(qwen, 'download_verified', side_effect=downloaded) as download:
            with qwen.verified_archive(qwen.QWEN_URL, qwen.QWEN_SHA256, label='qwen-code-0.29.0') as archive:
                self.assertEqual(archive.extractfile('package/resource').read(), b'synthetic')
        download.assert_called_once_with(qwen.QWEN_URL, algorithm='sha256', digest=bytes.fromhex(qwen.QWEN_SHA256),
                                         max_bytes=128 << 20, label='qwen-code-0.29.0')

    def test_complete_roots_publish_only_after_both_packages_validate_and_entrypoint_is_last(self):
        with tempfile.TemporaryDirectory() as directory, self.synthetic_packages() as events:
            root = self.prefix(directory)
            directory_publish, file_publish = qwen.publish_directory_noreplace, qwen.publish_file_noreplace

            def publish_directory(source, target):
                events.append(('publish', target.name))
                self.assertIn(('qwen-validator',), events)
                directory_publish(source, target)

            def publish_file(source, target):
                events.append(('publish', target.name))
                self.assertTrue((root / 'opt/qwen-node/node').is_file())
                self.assertTrue((root / 'opt/qwen-code/cli-entry.js').is_file())
                file_publish(source, target)

            with (patch.object(qwen, 'publish_directory_noreplace', side_effect=publish_directory),
                  patch.object(qwen, 'publish_file_noreplace', side_effect=publish_file)):
                qwen.install('arm64', prefix=root)
            self.assertEqual([event for event in events if event[0] == 'publish'],
                             [('publish', 'qwen-node'), ('publish', 'qwen-code'), ('publish', 'qwen')])
            self.assertEqual((root / 'opt/qwen-node/node').read_bytes(), self.node)
            self.assertEqual((root / 'opt/qwen-node/LICENSE').read_bytes(), self.license)
            for name, raw in self.resources:
                self.assertEqual((root / 'opt/qwen-code' / name.removeprefix('package/')).read_bytes(), raw)
            self.assertEqual((root / 'usr/local/bin/qwen').read_bytes(), qwen.WRAPPER)
            for name in ('opt/qwen-node', 'opt/qwen-node/node', 'opt/qwen-code', 'usr/local/bin/qwen'):
                self.assertEqual((root / name).stat().st_mode & 0o777, 0o755)
            self.assert_no_scratch(root)

    def test_copy_failures_never_publish_partial_roots_or_change_old_entrypoint(self):
        for failed_copy in range(1, 6):
            with self.subTest(copy=failed_copy), tempfile.TemporaryDirectory() as directory, self.synthetic_packages():
                root = self.prefix(directory)
                wrapper = root / 'usr/local/bin/qwen'
                wrapper.write_bytes(b'old-entrypoint')
                wrapper.chmod(0o711)
                copy, count = qwen.copy_exact, 0

                def interrupted(source, output, **kwargs):
                    nonlocal count
                    count += 1
                    if count == failed_copy:
                        output.write(b'partial')
                        raise OSError('synthetic copy failure')
                    return copy(source, output, **kwargs)

                with patch.object(qwen, 'copy_exact', side_effect=interrupted), self.assertRaises(OSError):
                    qwen.install('arm64', prefix=root)
                self.assertEqual(list((root / 'opt').iterdir()), [])
                self.assertEqual(wrapper.read_bytes(), b'old-entrypoint')
                self.assertEqual(wrapper.stat().st_mode & 0o777, 0o711)
                self.assert_no_scratch(root)

    def test_node_digest_qwen_validator_and_chmod_failure_precede_all_publication(self):
        for failure in ('node-digest', 'qwen-validator', 'chmod'):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory() as directory, self.synthetic_packages():
                root = self.prefix(directory)
                if failure == 'node-digest':
                    guard = patch.object(qwen, 'NODE', {'arm64': ('a' * 64, '0' * 64)})
                elif failure == 'qwen-validator':
                    guard = patch.object(qwen, 'qwen_members', side_effect=ValueError('synthetic metadata failure'))
                else:
                    chmod = Path.chmod

                    def denied(path, mode, *args, **kwargs):
                        if path.name == 'cli-entry.js':
                            raise PermissionError('synthetic chmod failure')
                        return chmod(path, mode, *args, **kwargs)

                    guard = patch.object(Path, 'chmod', denied)
                with guard, self.assertRaises((ValueError, PermissionError)):
                    qwen.install('arm64', prefix=root)
                self.assertEqual(list((root / 'opt').iterdir()), [])
                self.assertEqual(list((root / 'usr/local/bin').iterdir()), [])

    def test_collisions_preserve_old_targets_and_do_not_rollback_complete_published_roots(self):
        for collision in ('qwen-node', 'qwen-code', 'qwen'):
            with self.subTest(collision=collision), tempfile.TemporaryDirectory() as directory, self.synthetic_packages():
                root = self.prefix(directory)
                target = root / ('usr/local/bin/qwen' if collision == 'qwen' else 'opt/' + collision)
                if collision == 'qwen':
                    target.write_bytes(b'old-entrypoint')
                    target.chmod(0o711)
                    old = target
                else:
                    target.mkdir(mode=0o700)
                    old = target / 'old'
                    old.write_bytes(b'old-root')
                    old.chmod(0o600)
                before = old.read_bytes(), old.stat().st_mode
                with self.assertRaises(FileExistsError):
                    qwen.install('arm64', prefix=root)
                self.assertEqual((old.read_bytes(), old.stat().st_mode), before)
                self.assertEqual((root / 'opt/qwen-node/node').exists(), collision != 'qwen-node')
                self.assertEqual((root / 'opt/qwen-code/cli-entry.js').exists(), collision == 'qwen')
                self.assert_no_scratch(root)

    def test_entrypoint_symlink_is_not_followed_or_replaced(self):
        with tempfile.TemporaryDirectory() as directory, self.synthetic_packages():
            root = self.prefix(directory)
            old = root / 'old'
            old.write_bytes(b'canary')
            target = root / 'usr/local/bin/qwen'
            target.symlink_to(old)
            identity = target.lstat().st_ino
            with self.assertRaises(FileExistsError):
                qwen.install('arm64', prefix=root)
            self.assertEqual(target.lstat().st_ino, identity)
            self.assertTrue(target.is_symlink())
            self.assertEqual(old.read_bytes(), b'canary')
            self.assert_no_scratch(root)

    def test_unsupported_architecture_does_not_stage_or_download(self):
        with patch.object(qwen, 'stage_directory') as stage, patch.object(qwen, 'download_verified') as download:
            with self.assertRaises(ValueError):
                qwen.install('unsupported')
        stage.assert_not_called()
        download.assert_not_called()


class QwenPackageValidator(unittest.TestCase):
    def archive(self, metadata=None):
        """Synthetic declared shape; never copied/claimed to be official bytes."""
        metadata = metadata if metadata is not None else {
            'name': '@qwen-code/qwen-code', 'version': '0.29.0', 'bin': {'qwen': 'cli-entry.js'},
            'dependencies': {}, 'optionalDependencies': {str(n): 'synthetic' for n in range(20)}}
        raw = json.dumps(metadata).encode()
        members = [tarfile.TarInfo('package/package.json')] + [tarfile.TarInfo('package/item-' + str(n)) for n in range(1518)]
        members[0].size, members[1].size = len(raw), 163566729 - len(raw)

        class Archive:
            def getmembers(self):
                return members

            def extractfile(self, name):
                if name != 'package/package.json':
                    raise KeyError(name)
                return io.BytesIO(raw)

        return Archive(), members, hashlib.sha256(raw).hexdigest()

    def test_exact_declared_shape_and_metadata_rules_remain_required(self):
        archive, members, digest = self.archive()
        with patch.object(qwen, 'QWEN_PACKAGE_SHA256', digest):
            self.assertIs(qwen.qwen_members(archive), members)
        for change in ({'version': 'wrong'}, {'bin': {'qwen': 'other.js'}}, {'dependencies': {'x': '1'}},
                       {'optionalDependencies': {}}, {'scripts': {'postinstall': 'must-not-run'}}):
            metadata = {'name': '@qwen-code/qwen-code', 'version': '0.29.0', 'bin': {'qwen': 'cli-entry.js'},
                        'dependencies': {}, 'optionalDependencies': {str(n): 'x' for n in range(20)}}
            metadata.update(change)
            archive, _, digest = self.archive(metadata)
            with self.subTest(change=change), patch.object(qwen, 'QWEN_PACKAGE_SHA256', digest), self.assertRaises(ValueError):
                qwen.qwen_members(archive)

    def test_wrong_metadata_hash_count_total_path_duplicate_and_links_are_rejected(self):
        for failure in ('hash', 'count', 'total', 'absolute', 'parent', 'noncanonical', 'duplicate', 'symlink'):
            archive, members, digest = self.archive()
            if failure == 'count':
                members.pop()
            elif failure == 'total':
                members[1].size += 1
            elif failure in ('absolute', 'parent', 'noncanonical', 'duplicate'):
                members[-1].name = {'absolute': '/outside', 'parent': 'package/../outside',
                                    'noncanonical': 'package//other', 'duplicate': members[-2].name}[failure]
            elif failure == 'symlink':
                members[-1].type, members[-1].linkname = tarfile.SYMTYPE, '/outside'
            with (self.subTest(failure=failure), patch.object(qwen, 'QWEN_PACKAGE_SHA256', '0' * 64 if failure == 'hash' else digest),
                  self.assertRaises(ValueError)):
                qwen.qwen_members(archive)
