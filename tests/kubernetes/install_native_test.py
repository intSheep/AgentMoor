"""Data-only installer tests. Synthetic archives are never official runtime proof."""
from contextlib import contextmanager
from pathlib import Path
from unittest import mock
import hashlib
import importlib
import io
import json
import os
import subprocess
import tarfile
import tempfile
import unittest

import install_native as native


BINARY = b"synthetic native bytes; never execute\n"


def archive(entries):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode="w:gz") as tar:
        for name, data, mode, kind in entries:
            info = tarfile.TarInfo(name)
            info.mode, info.type = mode, kind
            info.size = len(data) if kind == tarfile.REGTYPE else 0
            if kind in (tarfile.SYMTYPE, tarfile.LNKTYPE):
                info.linkname = "/outside"
            tar.addfile(info, io.BytesIO(data) if kind == tarfile.REGTYPE else None)
    return out.getvalue()


def regular(name, data=BINARY, mode=0o644):
    return name, data, mode, tarfile.REGTYPE


def directory(name, mode=0o755):
    return name, b"", mode, tarfile.DIRTYPE


def copilot_metadata(**changes):
    obj = {"name": "@github/copilot-linux-arm64", "version": "1.0.117", "os": ["linux"],
           "cpu": ["arm64"], "libc": ["glibc"], "bin": {"copilot-linux-arm64": "copilot"},
           "scripts": {"postinstall": "this must never be executed"}}
    obj.update(changes)
    return json.dumps(obj).encode()


def copilot_entries(metadata=None):
    return [regular("package/copilot"),
            regular("package/package.json", copilot_metadata() if metadata is None else metadata),
            regular("package/LICENSE.md", b"synthetic license"),
            regular("package/README.md", b"synthetic readme"),
            regular("package/Unicode.LICENSE.txt", b"synthetic unicode license")]


def gemini_entries():
    node_metadata = {"name": "node-linux-arm64", "version": "24.22.3", "os": "linux",
                     "cpu": "arm64", "bin": {"node": "bin/node"}}
    gemini_metadata = {"name": "@google/gemini-cli", "version": "0.70.0", "type": "module",
                       "bin": {"gemini": "bundle/gemini.js"}}
    return {"gemini-node": [regular("package/bin/node"),
                            regular("package/package.json", json.dumps(node_metadata).encode())],
            "gemini-cli": [regular("package/bundle/gemini.js", b"synthetic js"),
                           regular("package/bundle/resources/a", b"resource"),
                           regular("package/package.json", json.dumps(gemini_metadata).encode())]}


def synthetic_profile(data, selected):
    """Explicit synthetic injection: official measured constants stay production-only."""
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as tar:
        members = tar.getmembers()
        metadata = tar.extractfile("package/package.json").read()
        binary = tar.extractfile(selected).read()
    return {"archive_bytes": len(data), "count": len(members), "total": sum(m.size for m in members),
            "single": max(m.size for m in members), "metadata_bytes": len(metadata),
            "metadata_sha256": hashlib.sha256(metadata).hexdigest(), "selected_bytes": len(binary),
            "selected_sha256": hashlib.sha256(binary).hexdigest()}


class NativeInstallTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        (self.root / "opt").mkdir()
        (self.root / "usr/local/bin").mkdir(parents=True)
        self.events = []

    @contextmanager
    def downloads(self, fixtures, *, error=None):
        """Skip transport/hash only: shared helper tests cover those real boundaries."""
        by_url = {p.url: p for a in native.VERSIONS for arch in ("arm64", "x64")
                  for p in native.packages(a, arch)}

        @contextmanager
        def fake(url, *, algorithm, digest, max_bytes, label):
            spec = by_url[url]
            self.assertEqual((algorithm, digest, label), (spec.algorithm, spec.digest, spec.label))
            expected_limit = {"gemini-node": native.NODE_PROFILES["arm64"]["archive_bytes"],
                              "gemini-cli": native.GEMINI_PROFILE["archive_bytes"]}.get(label, native.DOWNLOAD_LIMIT)
            self.assertEqual(max_bytes, expected_limit)
            self.events.append(("download", label))
            if error is not None:
                raise error
            data = fixtures[label]
            # This untrusted receipt must not be copied into caller progress output.
            yield io.BytesIO(data), {"bytes": len(data), "private": "/private/tmp/secret?token=hidden"}

        with mock.patch.object(native, "download_verified", fake):
            yield

    def install(self, agent, fixtures, **kwargs):
        with self.downloads(fixtures):
            return native.install(agent, "arm64", prefix=self.root, **kwargs)

    @contextmanager
    def gemini_profiles(self, fixtures):
        node = synthetic_profile(fixtures["gemini-node"], "package/bin/node")
        gemini = synthetic_profile(fixtures["gemini-cli"], "package/bundle/gemini.js")
        with mock.patch.dict(native.NODE_PROFILES, {"arm64": node}), \
                mock.patch.object(native, "GEMINI_PROFILE", gemini):
            yield

    def assert_no_stage(self):
        self.assertEqual(sorted(p.name for p in (self.root / "opt").iterdir()), [])
        self.assertEqual(sorted(p.name for p in (self.root / "usr/local/bin").iterdir()), [])

    def test_import_and_invalid_invocation_have_no_side_effects(self):
        with mock.patch("platform.machine", side_effect=AssertionError("must not inspect host on import")), \
                mock.patch("urllib.request.urlopen", side_effect=AssertionError("no download on import")):
            importlib.reload(native)
        with mock.patch.object(native, "install", side_effect=AssertionError("must not install")):
            for args in ([], ["unknown"], ["codex", "extra"], ["--progress", "--progress", "codex"]):
                with self.subTest(args=args), self.assertRaises(ValueError):
                    native.main(args)
            with mock.patch("platform.machine", return_value="unsupported"), self.assertRaises(ValueError):
                native.main(["codex"])
        with mock.patch.object(native, "download_verified", side_effect=AssertionError("no I/O")):
            for agent, arch in (("unknown", "arm64"), ("codex", "other")):
                with self.assertRaises(ValueError):
                    native.install(agent, arch, prefix=self.root)
        self.assert_no_stage()

    def test_fixed_package_channels_and_pins(self):
        # Independent receipt of the original c2143f... caller pins/URL/member mapping.
        rows = []
        for agent in sorted(native.VERSIONS):
            for arch in ("arm64", "x64"):
                for package in native.packages(agent, arch):
                    rows.append([agent, native.VERSIONS[agent], arch, package.label, package.url,
                                 package.algorithm, package.digest.hex(), package.member])
        digest = hashlib.sha256(json.dumps(rows, separators=(",", ":")).encode()).hexdigest()
        self.assertEqual(digest, "8455a8c34a03bba4c7afb7c46551b6b66a7eab0fe93d442e7e968233cc1a9049")
        self.assertIn("x64-baseline", native.packages("opencode", "x64")[0].url)
        self.assertIn("x86_64-unknown-linux-musl", native.packages("codex", "x64")[0].member)
        self.assertIn("registry.npmjs.org/node-linux-", native.packages("gemini-cli", "arm64")[0].url)
        self.assertIn("registry.npmjs.org/@github/", native.packages("copilot", "arm64")[0].url)

    def test_selected_binary_packages_stage_without_executing(self):
        for agent in ("claude-code", "codex", "opencode"):
            with self.subTest(agent=agent):
                spec = native.packages(agent, "arm64")[0]
                fixture = archive([regular(spec.member)])
                with mock.patch.object(subprocess, "Popen", side_effect=AssertionError("no native")), \
                        mock.patch.object(os, "system", side_effect=AssertionError("no lifecycle")), \
                        mock.patch.object(tarfile.TarFile, "extractall", side_effect=AssertionError("no extractall")):
                    result = self.install(agent, {agent: fixture})
                executable = "claude" if agent == "claude-code" else agent
                target = self.root / "usr/local/bin" / executable
                self.assertEqual(target.read_bytes(), BINARY)
                self.assertEqual(target.stat().st_mode & 0o777, 0o755)
                self.assertEqual(result["binary_sha256"], hashlib.sha256(BINARY).hexdigest())

    def test_pi_complete_resources_and_kimi_single_binary(self):
        data = archive([directory("pi"), regular("pi/pi"), regular("pi/package.json", b"{}"),
                        directory("pi/themes"), regular("pi/themes/a.json", b"theme"),
                        regular("pi/empty", b"")])
        self.install("pi", {"pi": data})
        self.assertEqual((self.root / "opt/pi/themes/a.json").read_bytes(), b"theme")
        self.assertEqual((self.root / "opt/pi/empty").read_bytes(), b"")
        self.assertEqual(os.readlink(self.root / "usr/local/bin/pi"), "/opt/pi/pi")
        self.install("kimi", {"kimi": archive([regular("kimi")])})
        self.assertEqual((self.root / "opt/kimi-code/kimi").read_bytes(), BINARY)
        self.assertEqual(os.readlink(self.root / "usr/local/bin/kimi"), "/opt/kimi-code/kimi")

    def test_copilot_keeps_all_five_files_and_checks_binary(self):
        original = native.PINS["copilot"]["arm64"]
        with mock.patch.dict(native.PINS["copilot"], {"arm64": (original[0], hashlib.sha256(BINARY).hexdigest())}):
            self.install("copilot", {"copilot": archive(copilot_entries())})
        root = self.root / "opt/copilot"
        self.assertEqual({p.name for p in root.iterdir()},
                         {"copilot", "package.json", "LICENSE.md", "README.md", "Unicode.LICENSE.txt"})
        self.assertEqual((root / "copilot").read_bytes(), BINARY)
        self.assertEqual(os.readlink(self.root / "usr/local/bin/copilot"), "/opt/copilot/copilot")

    def test_copilot_metadata_and_binary_rejections_publish_nothing(self):
        changes = ({"name": "other"}, {"version": "new"}, {"os": ["darwin"]},
                   {"cpu": ["x64"]}, {"libc": ["musl"]}, {"bin": {"other": "copilot"}})
        for change in changes:
            with self.subTest(change=change), self.assertRaises(ValueError):
                self.install("copilot", {"copilot": archive(copilot_entries(copilot_metadata(**change)))})
            self.assert_no_stage()
        for metadata in (b"[]", b" " * 8193):
            with self.subTest(metadata_size=len(metadata)), self.assertRaises(ValueError):
                self.install("copilot", {"copilot": archive(copilot_entries(metadata))})
            self.assert_no_stage()
        with self.assertRaisesRegex(ValueError, "executable checksum"):
            self.install("copilot", {"copilot": archive(copilot_entries())})
        self.assert_no_stage()
        for entries in (copilot_entries()[:-1], copilot_entries() + [regular("package/extra")],
                        [directory(row[0]) if row[0] == "package/LICENSE.md" else row for row in copilot_entries()]):
            with self.assertRaises(ValueError):
                self.install("copilot", {"copilot": archive(entries)})
            self.assert_no_stage()

    def test_gemini_private_node_complete_bundle_and_fixed_wrapper(self):
        global_node = self.root / "usr/local/bin/node"
        global_node.write_bytes(b"preexisting global node")
        global_node.chmod(0o700)
        fixtures = {label: archive(entries) for label, entries in gemini_entries().items()}
        real_publish = native.publish_directory_noreplace
        with self.gemini_profiles(fixtures), self.downloads(fixtures), \
                mock.patch.object(native, "publish_directory_noreplace") as publish:
            def record(*args):
                self.events.append(("publish",))
                return real_publish(*args)
            publish.side_effect = record
            old_umask = os.umask(0o077)
            try:
                native.install("gemini-cli", "arm64", prefix=self.root)
            finally:
                os.umask(old_umask)
        self.assertEqual(self.events[:3], [("download", "gemini-node"), ("download", "gemini-cli"), ("publish",)])
        self.assertEqual((self.root / "opt/gemini/node").read_bytes(), BINARY)
        self.assertEqual((self.root / "opt/gemini/package/bundle/resources/a").read_bytes(), b"resource")
        entry = self.root / "usr/local/bin/gemini"
        self.assertFalse(entry.is_symlink())
        self.assertEqual(entry.read_bytes(), native.GEMINI_WRAPPER)
        self.assertEqual(entry.stat().st_mode & 0o777, 0o755)
        self.assertEqual((self.root / "opt/gemini").stat().st_mode & 0o777, 0o755)
        self.assertEqual((self.root / "opt/gemini/package/bundle/resources").stat().st_mode & 0o777, 0o755)
        self.assertEqual((global_node.read_bytes(), global_node.stat().st_mode & 0o777),
                         (b"preexisting global node", 0o700))

    def test_gemini_second_archive_failure_publishes_neither_node_nor_bundle(self):
        fixtures = {label: archive(entries) for label, entries in gemini_entries().items()}
        with self.gemini_profiles(fixtures):
            fixtures["gemini-cli"] = archive([regular("package/wrong")])
            with self.assertRaises(ValueError):
                self.install("gemini-cli", fixtures)
        self.assert_no_stage()

    def test_gemini_fixed_inventory_metadata_and_binary_bindings(self):
        original = {label: archive(entries) for label, entries in gemini_entries().items()}
        for key, value in (("archive_bytes", 1), ("count", 999), ("total", 1), ("single", 1),
                           ("metadata_bytes", 1), ("metadata_sha256", "0" * 64),
                           ("selected_bytes", 1), ("selected_sha256", "0" * 64)):
            for target in ("node", "gemini"):
                with self.subTest(key=key, target=target), self.gemini_profiles(original):
                    profile = native.NODE_PROFILES["arm64"] if target == "node" else native.GEMINI_PROFILE
                    profile[key] = value
                    with self.assertRaises(ValueError):
                        self.install("gemini-cli", original)
                self.assert_no_stage()
        # A self-consistent synthetic hash cannot substitute the wrong native metadata shape.
        for label, change in (("gemini-node", {"os": ["linux"]}), ("gemini-node", {"cpu": ["arm64"]}),
                              ("gemini-cli", {"version": "new"}), ("gemini-cli", {"bin": {"gemini": "other.js"}})):
            entries = gemini_entries()
            data = json.loads(next(row[1] for row in entries[label] if row[0] == "package/package.json"))
            data.update(change)
            entries[label] = [regular(row[0], json.dumps(data).encode(), row[2])
                              if row[0] == "package/package.json" else row for row in entries[label]]
            fixtures = {name: archive(rows) for name, rows in entries.items()}
            with self.subTest(label=label, change=change), self.gemini_profiles(fixtures), self.assertRaises(ValueError):
                self.install("gemini-cli", fixtures)
            self.assert_no_stage()

    def test_noncanonical_duplicate_links_and_parent_conflicts_are_rejected(self):
        valid = regular("package/claude")
        bad_names = ("/package/escape", "package/../escape", "package/./escape", "package//escape",
                     "package/escape\\name", "package/escape\nname", "outside/escape")
        entries = [[valid, regular(name)] for name in bad_names]
        entries += [[valid, valid], [valid, regular("package/claude/child")]]
        entries += [[valid, ("package/link", b"", 0o777, kind)]
                    for kind in (tarfile.SYMTYPE, tarfile.LNKTYPE, tarfile.FIFOTYPE, tarfile.CHRTYPE)]
        for bad in entries:
            with self.subTest(names=[row[0] for row in bad]), self.assertRaises(ValueError):
                self.install("claude-code", {"claude-code": archive(bad)})
            self.assert_no_stage()

    def test_missing_empty_and_oversized_executable_reject(self):
        for entries in ([regular("package/other")], [regular("package/claude", b"")]):
            with self.assertRaises(ValueError):
                self.install("claude-code", {"claude-code": archive(entries)})
            self.assert_no_stage()
        with mock.patch.object(native, "MEMBER_LIMIT", 3), self.assertRaises(ValueError):
            self.install("claude-code", {"claude-code": archive([regular("package/claude")])})
        self.assert_no_stage()

    def test_header_count_total_and_directory_size_bounds(self):
        def header(name, size=1, kind=tarfile.REGTYPE):
            member = tarfile.TarInfo(name)
            member.size, member.type = size, kind
            return member
        bad = [([header("package/a"), header("package/b")], {"count": 1}),
               ([header("package/a", 2), header("package/b", 2)], {"total": 3}),
               ([header("package", 1, tarfile.DIRTYPE)], {}),
               ([header("package/a", -1)], {})]
        for rows, kwargs in bad:
            with self.subTest(kwargs=kwargs), self.assertRaises(ValueError):
                native._members(rows, root="package", **kwargs)
        with self.assertRaises(ValueError):
            self.install("kimi", {"kimi": archive([regular("kimi"), regular("kimi/extra")])})
        self.assert_no_stage()

    def test_existing_binary_file_directory_and_symlink_unchanged(self):
        target = self.root / "usr/local/bin/claude"
        fixture = archive([regular("package/claude")])
        target.write_bytes(b"old bytes")
        target.chmod(0o640)
        with self.assertRaises(OSError):
            self.install("claude-code", {"claude-code": fixture})
        self.assertEqual((target.read_bytes(), target.stat().st_mode & 0o777), (b"old bytes", 0o640))
        target.unlink()
        target.mkdir()
        with self.assertRaises(OSError):
            self.install("claude-code", {"claude-code": fixture})
        self.assertTrue(target.is_dir())
        target.rmdir()
        outside = self.root / "canary"
        outside.write_bytes(b"untouched")
        target.symlink_to(outside)
        with self.assertRaises(OSError):
            self.install("claude-code", {"claude-code": fixture})
        self.assertEqual(outside.read_bytes(), b"untouched")
        self.assertTrue(target.is_symlink())
        self.assertEqual({p.name for p in target.parent.iterdir()}, {"claude"})

    def test_copy_and_bundle_publication_failure_leave_no_partial_install(self):
        error = OSError("synthetic copy failure")
        def broken_copy(source, out, **kwargs):
            out.write(b"partial")
            raise error
        with mock.patch.object(native, "copy_exact", broken_copy):
            with self.assertRaises(OSError) as got:
                self.install("claude-code", {"claude-code": archive([regular("package/claude")])})
            self.assertIs(got.exception, error)
        self.assert_no_stage()
        with mock.patch.object(native, "publish_directory_noreplace", side_effect=error), self.assertRaises(OSError):
            self.install("kimi", {"kimi": archive([regular("kimi")])})
        self.assert_no_stage()

    def test_chmod_failure_and_existing_bundle_do_not_change_old_paths(self):
        fixture = archive([regular("package/claude")])
        original_chmod = Path.chmod
        def broken_chmod(path, *args, **kwargs):
            if path.name == "binary":
                raise OSError("synthetic chmod failure")
            return original_chmod(path, *args, **kwargs)
        with mock.patch.object(Path, "chmod", broken_chmod), self.assertRaises(OSError):
            self.install("claude-code", {"claude-code": fixture})
        self.assert_no_stage()
        destination = self.root / "opt/kimi-code"
        destination.mkdir(mode=0o700)
        canary = destination / "original"
        canary.write_bytes(b"existing bundle")
        with self.assertRaises(OSError):
            self.install("kimi", {"kimi": archive([regular("kimi")])})
        self.assertEqual(canary.read_bytes(), b"existing bundle")
        self.assertEqual(destination.stat().st_mode & 0o777, 0o700)
        self.assertFalse((destination / "kimi").exists())
        self.assertFalse((self.root / "usr/local/bin/kimi").exists())
        self.assertEqual({p.name for p in destination.parent.iterdir()}, {"kimi-code"})

    def test_gemini_wrapper_is_staged_on_the_entrypoint_filesystem(self):
        fixtures = {label: archive(entries) for label, entries in gemini_entries().items()}
        real_publish = native.publish_file_noreplace
        sources = []
        def publish(source, destination, **kwargs):
            sources.append(source)
            self.assertEqual(source.parent.parent, destination.parent)
            return real_publish(source, destination, **kwargs)
        with self.gemini_profiles(fixtures), self.downloads(fixtures), \
                mock.patch.object(native, "publish_file_noreplace", publish):
            native.install("gemini-cli", "arm64", prefix=self.root)
        self.assertEqual(len(sources), 1)

    def test_main_preserves_positional_agent_and_optional_public_progress(self):
        def install(agent, architecture, *, progress):
            self.assertEqual((agent, architecture), ("codex", "x64"))
            if progress is not None:
                progress({"phase": "installed", "agent": "codex"})
        with mock.patch("platform.machine", return_value="x86_64"), \
                mock.patch.object(native, "install", install), mock.patch("sys.stdout", new_callable=io.StringIO) as out:
            native.main(["codex"])
            self.assertEqual(out.getvalue(), "")
            native.main(["codex", "--progress"])
            self.assertEqual(json.loads(out.getvalue()), {"phase": "installed", "agent": "codex"})

    def test_entry_collision_preserves_old_entry_and_complete_published_bundle(self):
        target = self.root / "usr/local/bin/kimi"
        target.write_bytes(b"old entry")
        target.chmod(0o640)
        with self.assertRaises(OSError):
            self.install("kimi", {"kimi": archive([regular("kimi")])})
        self.assertEqual((target.read_bytes(), target.stat().st_mode & 0o777), (b"old entry", 0o640))
        self.assertEqual((self.root / "opt/kimi-code/kimi").read_bytes(), BINARY)
        self.assertEqual({p.name for p in (self.root / "opt").iterdir()}, {"kimi-code"})

    def test_progress_is_closed_public_metadata_and_preserves_primary_failure(self):
        rows = []
        self.install("kimi", {"kimi": archive([regular("kimi")])}, progress=rows.append)
        self.assertEqual([r["phase"] for r in rows], ["verified", "installed"])
        self.assertEqual(set(rows[0]), {"phase", "package", "source", "algorithm", "digest", "bytes"})
        self.assertEqual(set(rows[1]), {"phase", "agent", "version", "architecture", "binary_sha256", "bundle_sha256"})
        wire = json.dumps(rows)
        self.assertNotIn("hidden", wire)
        self.assertNotIn(str(self.root), wire)
        failure = RuntimeError("private redirect ?token=secret")
        def broken_progress(row):
            self.assertEqual(set(row), {"phase", "agent", "version", "architecture", "error_type"})
            self.assertNotIn("secret", json.dumps(row))
            raise OSError("secondary logging error")
        with self.downloads({}, error=failure), self.assertRaises(RuntimeError) as got:
            native.install("kimi", "arm64", prefix=self.root, progress=broken_progress)
        self.assertIs(got.exception, failure)


if __name__ == "__main__":
    unittest.main()
