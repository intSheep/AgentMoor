"""Install only fixed Qwen0.29.0 + Node24.22.3; no npm/lifecycle/optional downloads."""
from contextlib import contextmanager
import hashlib
import json
from pathlib import Path, PurePosixPath
import platform
import shutil
import sys
import tarfile
import tempfile
import urllib.request

QWEN_URL = 'https://registry.npmjs.org/@qwen-code/qwen-code/-/qwen-code-0.29.0.tgz'
QWEN_SHA256 = 'c4c453267d95929a8ebf684dc1648ea6f7baf104ed5acd3108503115a0a9663e'
QWEN_PACKAGE_SHA256 = 'e288b0272a97a32b0b1271b581029a1282c6540a500deb5cd3664fa66571f3ae'
NODE = {
    'arm64': ('6e51a2ada00f0011cc266f65d98922b403d7ad88f809ca2aa615a5fe1ce6e86c', '8f9c2a55879e9705cb285b6cdd649d95df642c6720f052cb30f300d2677da99f'),
    'x64': ('4f2b175a6d53a5c617a80dba2676238a0688cef28c6da4eba35c7d844e66fcfb', 'a7ec1b37e6ff9d187e4198c5b6df9a4eb1c74dd31804fb3bac55cc4ceca1ac01'),
}


@contextmanager
def verified_archive(url, digest):
    with tempfile.TemporaryFile() as downloaded, urllib.request.urlopen(url, timeout=120) as response:
        size = 0
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > 128 << 20:
                raise ValueError('Qwen/Node archive exceeds download bound')
            downloaded.write(chunk)
        downloaded.seek(0)
        if hashlib.file_digest(downloaded, 'sha256').hexdigest() != digest:
            raise ValueError('fixed Qwen/Node archive SHA256 mismatch')
        downloaded.seek(0)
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


def install(architecture):
    if architecture not in NODE:
        raise ValueError('unsupported Qwen test architecture')
    # Only bin/node is needed. Its upstream SHA is independently identical to
    # the NPM repack; never mix their distinct archive checksums.
    node_root = f'node-v24.22.3-linux-{architecture}'
    node = Path('/opt/qwen-node')
    node.mkdir(mode=0o755)
    with verified_archive(f'https://nodejs.org/dist/v24.22.3/{node_root}.tar.xz', NODE[architecture][0]) as archive:
        item = archive.getmember(node_root + '/bin/node')
        if not item.isfile() or item.size > 160 << 20:
            raise ValueError('invalid Node executable member')
        raw = archive.extractfile(item).read()
        if hashlib.sha256(raw).hexdigest() != NODE[architecture][1]:
            raise ValueError('fixed Node executable SHA mismatch')
        (node / 'node').write_bytes(raw)
        (node / 'node').chmod(0o755)
        license = archive.getmember(node_root + '/LICENSE')
        if not license.isfile() or license.size > 1 << 20:
            raise ValueError('invalid Node license member')
        (node / 'LICENSE').write_bytes(archive.extractfile(license).read())
    destination = Path('/opt/qwen-code')
    destination.mkdir(mode=0o755)
    with verified_archive(QWEN_URL, QWEN_SHA256) as archive:
        for item in qwen_members(archive):
            path = destination.joinpath(*PurePosixPath(item.name).parts[1:])
            if item.isdir():
                path.mkdir(parents=True, exist_ok=True)
            else:
                path.parent.mkdir(parents=True, exist_ok=True)
                with path.open('xb') as output:
                    shutil.copyfileobj(archive.extractfile(item), output)
                path.chmod(item.mode & 0o777)
    wrapper = Path('/usr/local/bin/qwen')
    wrapper.write_text('#!/bin/sh\nexec /opt/qwen-node/node /opt/qwen-code/cli-entry.js "$@"\n')
    wrapper.chmod(0o755)


if __name__ == '__main__':
    if sys.argv[1:] != ['qwen-code']:
        raise SystemExit('this independent installer accepts only qwen-code')
    install({'aarch64': 'arm64', 'x86_64': 'x64'}.get(platform.machine(), 'unsupported'))
