"""Release source identity checks use data only, never execute module code."""

import hashlib
import importlib.util
from pathlib import Path
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("sdk_release_check", ROOT / "scripts/check-sdk-release.py")
CHECK = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(CHECK)


class SourceIdentity(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # Independent enumeration of this trusted checkout, not the candidate
        # scanner under test. The release command separately binds Git objects.
        sources = [ROOT / "go.mod", ROOT / "go.sum"]
        for tree in CHECK.SOURCE_TREES:
            sources.extend((ROOT / tree).rglob("*.go"))
        cls.expected = {}
        for path in sources:
            raw = path.read_bytes()
            cls.expected[path.relative_to(ROOT).as_posix()] = {
                "bytes": len(raw), "raw": raw,
                "sha256": hashlib.sha256(raw).hexdigest(),
                "git_blob_sha1": hashlib.sha1(b"blob " + str(len(raw)).encode() + b"\0" + raw).hexdigest(),
            }

    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="agentmoor-sdk-source-")
        self.addCleanup(temporary.cleanup)
        self.directory = Path(temporary.name)
        for name, entry in self.expected.items():
            path = self.directory / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(entry["raw"])

    def test_matching_selected_sources(self):
        self.assertEqual(set(CHECK.compare_source(self.directory, self.expected)), set(self.expected))
        self.assertEqual(CHECK.validate_origin({}, "a" * 40), {"hash_present": False})

    def test_additive_go_sources_rejected_even_when_origin_missing(self):
        for name in ("sdk/unexpected.go", "internal/adapter/extra/nested.go"):
            with self.subTest(name=name):
                path = self.directory / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(b"package extra\nfunc init() {}\n")
                with self.assertRaises(RuntimeError):
                    CHECK.compare_source(self.directory, self.expected)
                path.unlink()

    def test_missing_and_changed_source_rejected(self):
        path = self.directory / "sdk/sdk.go"
        raw = path.read_bytes()
        path.unlink()
        with self.assertRaises(RuntimeError):
            CHECK.compare_source(self.directory, self.expected)
        path.write_bytes(bytes([raw[0] ^ 1]) + raw[1:])
        with self.assertRaises(RuntimeError):
            CHECK.compare_source(self.directory, self.expected)

    def test_source_directory_symlink_rejected(self):
        moved = self.directory / "moved-sdk"
        (self.directory / "sdk").rename(moved)
        (self.directory / "sdk").symlink_to(moved, target_is_directory=True)
        with self.assertRaises(RuntimeError):
            CHECK.compare_source(self.directory, self.expected)


if __name__ == "__main__":
    unittest.main()
