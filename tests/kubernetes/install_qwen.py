"""Install only fixed Qwen0.29.0 + Node24.22.3; no npm/lifecycle/optional downloads."""
from contextlib import contextmanager
import hashlib
import json
from pathlib import Path, PurePosixPath
import platform
import sys
import tarfile

from install_assets import (copy_exact, download_verified, publish_directory_noreplace,
                            publish_file_noreplace, stage_directory)

QWEN_URL = 'https://registry.npmjs.org/@qwen-code/qwen-code/-/qwen-code-0.29.0.tgz'
QWEN_SHA256 = 'c4c453267d95929a8ebf684dc1648ea6f7baf104ed5acd3108503115a0a9663e'
QWEN_PACKAGE_SHA256 = 'e288b0272a97a32b0b1271b581029a1282c6540a500deb5cd3664fa66571f3ae'
NODE = {
    'arm64': ('6e51a2ada00f0011cc266f65d98922b403d7ad88f809ca2aa615a5fe1ce6e86c', '8f9c2a55879e9705cb285b6cdd649d95df642c6720f052cb30f300d2677da99f'),
    'x64': ('4f2b175a6d53a5c617a80dba2676238a0688cef28c6da4eba35c7d844e66fcfb', 'a7ec1b37e6ff9d187e4198c5b6df9a4eb1c74dd31804fb3bac55cc4ceca1ac01'),
}
WRAPPER = b'#!/bin/sh\nexec /opt/qwen-node/node /opt/qwen-code/cli-entry.js "$@"\n'


@contextmanager
def verified_archive(url, digest, *, label):
    with download_verified(url, algorithm='sha256', digest=bytes.fromhex(digest),
                           max_bytes=128 << 20, label=label) as (downloaded, _receipt):
        with tarfile.open(fileobj=downloaded, mode='r:*') as archive:
            yield archive


def qwen_members(archive):
    members = archive.getmembers()
    if len(members) != 1519 or sum(item.size for item in members) != 163566729:
        raise ValueError('unexpected fixed Qwen bundle shape')
    seen = set()
    for item in members:
        path = PurePosixPath(item.name)
        if (path.is_absolute() or '..' in path.parts or not path.parts or path.parts[0] != 'package'
                or item.name != path.as_posix() or item.name in seen or not (item.isdir() or item.isfile())):
            raise ValueError('unsafe Qwen archive member')
        seen.add(item.name)
    metadata = archive.extractfile('package/package.json').read()
    if hashlib.sha256(metadata).hexdigest() != QWEN_PACKAGE_SHA256:
        raise ValueError('Qwen package metadata differs from fixed official source')
    value = json.loads(metadata)
    if (value['name'] != '@qwen-code/qwen-code' or value['version'] != '0.29.0'
            or value['bin'] != {'qwen': 'cli-entry.js'} or value.get('dependencies') != {}
            or len(value.get('optionalDependencies', {})) != 20 or value.get('scripts')):
        raise ValueError('unexpected Qwen runtime/package contract')
    return members


def install(architecture, *, prefix=Path('/')):
    if architecture not in NODE:
        raise ValueError('unsupported Qwen test architecture')
    # Only bin/node is needed. Its upstream SHA is independently identical to
    # the NPM repack; never mix their distinct archive checksums.
    node_root = f'node-v24.22.3-linux-{architecture}'
    node = prefix / 'opt/qwen-node'
    destination = prefix / 'opt/qwen-code'
    wrapper = prefix / 'usr/local/bin/qwen'
    with (stage_directory(node) as node_stage, stage_directory(destination) as qwen_stage,
          stage_directory(wrapper) as wrapper_stage):
        node_bundle, qwen_bundle = node_stage / 'bundle', qwen_stage / 'bundle'
        node_bundle.mkdir(mode=0o755)
        qwen_bundle.mkdir(mode=0o755)
        with verified_archive(f'https://nodejs.org/dist/v24.22.3/{node_root}.tar.xz', NODE[architecture][0],
                              label='qwen-node-24.22.3-' + architecture) as archive:
            item = archive.getmember(node_root + '/bin/node')
            if not item.isfile() or item.size > 160 << 20:
                raise ValueError('invalid Node executable member')
            with archive.extractfile(item) as source, (node_bundle / 'node').open('xb') as output:
                copy_exact(source, output, size=item.size, max_bytes=160 << 20)
            with (node_bundle / 'node').open('rb') as source:
                if hashlib.file_digest(source, 'sha256').hexdigest() != NODE[architecture][1]:
                    raise ValueError('fixed Node executable SHA mismatch')
            (node_bundle / 'node').chmod(0o755)
            license = archive.getmember(node_root + '/LICENSE')
            if not license.isfile() or license.size > 1 << 20:
                raise ValueError('invalid Node license member')
            with archive.extractfile(license) as source, (node_bundle / 'LICENSE').open('xb') as output:
                copy_exact(source, output, size=license.size, max_bytes=1 << 20)
            (node_bundle / 'LICENSE').chmod(0o644)
        with verified_archive(QWEN_URL, QWEN_SHA256, label='qwen-code-0.29.0') as archive:
            for item in qwen_members(archive):
                path = qwen_bundle.joinpath(*PurePosixPath(item.name).parts[1:])
                if item.isdir():
                    path.mkdir(mode=0o755, parents=True, exist_ok=True)
                else:
                    path.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
                    with archive.extractfile(item) as source, path.open('xb') as output:
                        copy_exact(source, output, size=item.size, max_bytes=163566729)
                    path.chmod(item.mode & 0o777)
        staged_wrapper = wrapper_stage / 'qwen'
        with staged_wrapper.open('xb') as output:
            output.write(WRAPPER)
        node_bundle.chmod(0o755)
        qwen_bundle.chmod(0o755)
        # Each complete root is a separate no-replace publication. A later
        # failure leaves earlier complete roots intact; the entrypoint is last.
        publish_directory_noreplace(node_bundle, node)
        publish_directory_noreplace(qwen_bundle, destination)
        publish_file_noreplace(staged_wrapper, wrapper)


if __name__ == '__main__':
    if sys.argv[1:] != ['qwen-code']:
        raise SystemExit('this independent installer accepts only qwen-code')
    install({'aarch64': 'arm64', 'x86_64': 'x64'}.get(platform.machine(), 'unsupported'))
