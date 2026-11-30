"""Bounded I/O and no-replace publication for trusted, pinned installers.

Callers own package formats, member validation and fixed source pins. Nothing in
this module extracts an archive or executes downloaded content.
"""
from contextlib import contextmanager
import ctypes
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import stat
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request


_CHUNK = 1 << 16
_MAX_BYTES = 1 << 30
_PROGRESS_BYTES = 16 << 20
_PROGRESS_SECONDS = 5
_MAX_PROGRESS_UPDATES = 64
# Socket-operation timeout, not a whole-request wall-clock deadline.
_TIMEOUT = 120
_STAGES = {}
_STAGE_LOCK = threading.RLock()
_DIR_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


def _bound(value, *, zero=False):
    if type(value) is not int or not (0 if zero else 1) <= value <= _MAX_BYTES:
        raise ValueError("invalid installer byte bound")
    return value


def _https_url(url):
    if not isinstance(url, str) or len(url) > 8192:
        raise ValueError("installer source must be a bounded HTTPS URL")
    parsed = urllib.parse.urlsplit(url)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
            or parsed.password is not None or parsed.fragment):
        raise ValueError("installer source must be HTTPS without credentials or fragment")
    parsed.port  # Reject invalid port syntax before network access.
    return parsed


class _HTTPSRedirect(urllib.request.HTTPRedirectHandler):
    max_redirections = 5
    max_repeats = 2

    def redirect_request(self, request, response, code, message, headers, new_url):
        _https_url(new_url)
        return super().redirect_request(request, response, code, message, headers, new_url)


def _progress(receipt):
    # Public fixed metadata only; logging must not replace an installation error.
    try:
        print(json.dumps(receipt, sort_keys=True, separators=(",", ":")), file=sys.stderr, flush=True)
    except (OSError, ValueError):
        pass


@contextmanager
def download_verified(url, *, algorithm, digest, max_bytes, label):
    """Yield a seekable stream and receipt only after bounded digest validation."""
    parsed = _https_url(url)
    _bound(max_bytes)
    if algorithm not in ("sha256", "sha512"):
        raise ValueError("installer digest algorithm must be sha256 or sha512")
    if type(digest) is not bytes or len(digest) != hashlib.new(algorithm).digest_size:
        raise ValueError("installer digest must be decoded bytes of the expected length")
    if not isinstance(label, str) or re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]{0,95}", label) is None:
        raise ValueError("installer progress label must be a fixed bounded identifier")
    # Redirect queries can contain credentials. They are never copied to receipts.
    public_url = urllib.parse.urlunsplit((parsed.scheme, parsed.netloc, parsed.path, "", ""))
    receipt = {"label": label, "url": public_url, "algorithm": algorithm,
               "expected_digest": digest.hex(), "bytes": 0, "phase": "download"}
    _progress(receipt)
    opener = urllib.request.build_opener(_HTTPSRedirect())
    request = urllib.request.Request(url, headers={"User-Agent": "AgentMoor-pinned-installer/1"})
    with tempfile.TemporaryFile() as archive:
        checksum = hashlib.new(algorithm)
        next_progress = _PROGRESS_BYTES
        last_progress = time.monotonic()
        progress_updates = 0
        stage = "download"
        try:
            with opener.open(request, timeout=_TIMEOUT) as response:
                _https_url(response.geturl())
                if response.status != 200:
                    raise ValueError("installer download requires a complete HTTP 200 response")
                lengths = response.headers.get_all("Content-Length", [])
                expected_size = None
                if lengths:
                    if len(lengths) != 1 or re.fullmatch(r"[0-9]{1,20}", lengths[0]) is None:
                        raise ValueError("invalid installer content length")
                    expected_size = int(lengths[0])
                    if expected_size > max_bytes:
                        raise ValueError("installer download exceeds byte bound")
                # read1 consumes available data without waiting to fill the chunk.
                # An idle socket still waits for data/timeout; this is no 5s heartbeat.
                read = getattr(response, "read1", None) or response.read
                while chunk := read(min(_CHUNK, max_bytes - receipt["bytes"] + 1)):
                    receipt["bytes"] += len(chunk)
                    if receipt["bytes"] > max_bytes:
                        raise ValueError("installer download exceeds byte bound")
                    archive.write(chunk)
                    checksum.update(chunk)
                    now = time.monotonic()
                    if progress_updates < _MAX_PROGRESS_UPDATES and (
                            receipt["bytes"] >= next_progress or now - last_progress >= _PROGRESS_SECONDS):
                        _progress(receipt)
                        progress_updates += 1
                        last_progress = now
                        next_progress = (receipt["bytes"] // _PROGRESS_BYTES + 1) * _PROGRESS_BYTES
                if expected_size is not None and receipt["bytes"] != expected_size:
                    raise ValueError("truncated installer download")
            stage = "verify"
            if checksum.digest() != digest:
                raise ValueError("installer download checksum mismatch")
        except Exception as error:
            failed = dict(receipt, phase="failed", stage=stage, error_type=type(error).__name__)
            if stage == "verify":
                failed["actual_digest"] = checksum.hexdigest()
            try:
                _progress(failed)
            except Exception:
                pass  # Terminal logging must preserve the original download/verify error.
            raise
        receipt = dict(receipt, actual_digest=checksum.hexdigest(), phase="verified")
        _progress(receipt)
        archive.seek(0)
        # Caller extraction/publication errors are outside the download failure scope.
        yield archive, receipt


def _absolute(path):
    path = Path(path)
    if not path.is_absolute() or ".." in path.parts or path == Path("/"):
        raise ValueError("installer paths must be absolute non-root paths without traversal")
    return path


def _open_directory(path):
    # NOFOLLOW applies to every component, not only the last directory.
    path = Path(path)
    if not path.is_absolute() or ".." in path.parts:
        raise ValueError("installer parent must be an absolute directory")
    descriptor = os.open("/", _DIR_FLAGS)
    try:
        for component in path.parts[1:]:
            child = os.open(component, _DIR_FLAGS, dir_fd=descriptor)
            os.close(descriptor)
            descriptor = child
        return descriptor
    except BaseException:
        os.close(descriptor)
        raise


@contextmanager
def stage_directory(destination):
    """Allocate only an owned private scratch beside the final destination."""
    destination = _absolute(destination)
    if not shutil.rmtree.avoids_symlink_attacks:
        raise OSError("safe fd-based installer stage cleanup is unavailable")
    parent = _open_directory(destination.parent)
    name = ".agentmoor-install-" + secrets.token_hex(16)
    stage = destination.parent / name
    descriptor = None
    created = False
    error = None
    identity = None
    try:
        os.mkdir(name, 0o700, dir_fd=parent)
        created = True
        info = os.stat(name, dir_fd=parent, follow_symlinks=False)
        identity = (info.st_dev, info.st_ino)
        descriptor = os.open(name, _DIR_FLAGS, dir_fd=parent)
        info = os.fstat(descriptor)
        if not stat.S_ISDIR(info.st_mode) or identity != (info.st_dev, info.st_ino):
            raise OSError("installer stage identity changed before opening")
        os.fchmod(descriptor, 0o700)
        with _STAGE_LOCK:
            _STAGES[stage] = descriptor
        yield stage
    except BaseException as exc:
        error = exc
        raise
    finally:
        with _STAGE_LOCK:
            _STAGES.pop(stage, None)
        if descriptor is not None:
            os.close(descriptor)
        try:
            if created:
                info = os.stat(name, dir_fd=parent, follow_symlinks=False)
                if not stat.S_ISDIR(info.st_mode) or identity != (info.st_dev, info.st_ino):
                    raise OSError("installer stage identity changed; refusing cleanup")
                shutil.rmtree(name, dir_fd=parent)
        except BaseException as cleanup_error:
            if error is None:
                raise
            error.add_note("owned installer stage cleanup failed: " + type(cleanup_error).__name__)
        finally:
            os.close(parent)


def copy_exact(source, out, *, size, max_bytes):
    """Copy a caller-validated member without accepting short or extra bytes."""
    _bound(size, zero=True)
    _bound(max_bytes)
    if size > max_bytes:
        raise ValueError("installer member exceeds byte bound")
    remaining = size
    while remaining:
        chunk = source.read(min(_CHUNK, remaining))
        if not chunk or len(chunk) > remaining:
            raise ValueError("truncated or oversized installer member")
        written = out.write(chunk)
        if written != len(chunk):
            raise OSError("short installer stage write")
        remaining -= len(chunk)
    if source.read(1):
        raise ValueError("installer member contains extra bytes")


def _staged_source(path):
    path = _absolute(path)
    with _STAGE_LOCK:
        descriptor = _STAGES.get(path.parent)
        if descriptor is None:
            raise ValueError("installer publication requires a current owned stage child")
        descriptor = os.dup(descriptor)
    if stat.S_IMODE(os.fstat(descriptor).st_mode) != 0o700:
        os.close(descriptor)
        raise ValueError("installer scratch must remain private")
    return descriptor, path.name


def publish_file_noreplace(staged_file, destination, *, mode=0o755):
    """Publish a fully written regular stage file with an atomic hard link."""
    if type(mode) is not int or mode not in (0o644, 0o755):
        raise ValueError("installer file mode must be 0644 or 0755")
    destination = _absolute(destination)
    source_parent, source_name = _staged_source(staged_file)
    try:
        parent = _open_directory(destination.parent)
        try:
            descriptor = os.open(source_name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=source_parent)
            try:
                info = os.fstat(descriptor)
                if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
                    raise ValueError("installer file must be a single-link regular stage file")
                os.fchmod(descriptor, mode)
                os.fsync(descriptor)
                os.link(source_name, destination.name, src_dir_fd=source_parent,
                        dst_dir_fd=parent, follow_symlinks=False)
                os.unlink(source_name, dir_fd=source_parent)
            finally:
                os.close(descriptor)
        finally:
            os.close(parent)
    finally:
        os.close(source_parent)


def _rename_directory(source_parent, source_name, parent, name):
    library = ctypes.CDLL(None, use_errno=True)
    if sys.platform == "linux":
        # Linux UAPI linux/fs.h: RENAME_NOREPLACE = (1 << 0).
        function, flag = getattr(library, "renameat2", None), 1
    elif sys.platform == "darwin":
        # Apple SDK/XNU sys/stdio.h: RENAME_EXCL = 0x00000004.
        function, flag = getattr(library, "renameatx_np", None), 4
    else:
        function = None
    if function is None:
        raise OSError("atomic no-replace directory publication is unavailable")
    function.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
    function.restype = ctypes.c_int
    if function(source_parent, os.fsencode(source_name), parent, os.fsencode(name), flag) != 0:
        number = ctypes.get_errno()
        raise OSError(number, os.strerror(number))


def publish_directory_noreplace(staged_bundle, destination):
    """Publish a complete directory using only a supported no-replace rename."""
    destination = _absolute(destination)
    source_parent, source_name = _staged_source(staged_bundle)
    try:
        parent = _open_directory(destination.parent)
        try:
            descriptor = os.open(source_name, _DIR_FLAGS, dir_fd=source_parent)
            try:
                if stat.S_IMODE(os.fstat(descriptor).st_mode) != 0o755:
                    raise ValueError("installer bundle root must have final mode 0755")
                _rename_directory(source_parent, source_name, parent, destination.name)
            finally:
                os.close(descriptor)
        finally:
            os.close(parent)
    finally:
        os.close(source_parent)


def publish_symlink_noreplace(destination, target):
    """Create only a trusted caller's fixed entrypoint; never replace one."""
    destination = _absolute(destination)
    if not isinstance(target, str) or not target or len(os.fsencode(target)) > 4096 or "\0" in target:
        raise ValueError("invalid fixed installer symlink target")
    parent = _open_directory(destination.parent)
    try:
        os.symlink(target, destination.name, dir_fd=parent)
    finally:
        os.close(parent)
