package copilot

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
	"golang.org/x/sys/unix"
)

func packageDigest(t *testing.T, directory string) [32]byte {
	t.Helper()
	digest, err := skillDigest([]task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(directory, "SKILL.md")}})
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// Keep the shared resource-boundary regression: arbitrary file bytes must not
// swallow a second entry header and give two distinct packages one digest.
func TestSkillDigestFramesArbitraryResourcePayloads(t *testing.T) {
	roots := []string{t.TempDir(), t.TempDir()}
	for _, root := range roots {
		nativeWrite(t, filepath.Join(root, "SKILL.md"), []byte("---\nname: pinned-report\ndescription: Synthetic pin\n---\nOriginal instructions.\n"), 0600)
	}
	header := fmt.Sprintf("z\x00%d\x00", os.FileMode(0600))
	nativeWrite(t, filepath.Join(roots[0], "a"), []byte("original-resource\n"+header+"split-resource\n"), 0600)
	nativeWrite(t, filepath.Join(roots[1], "a"), []byte("original-resource\n"), 0600)
	nativeWrite(t, filepath.Join(roots[1], "z"), []byte("split-resource\n"), 0600)
	oldTranscript := func(root string) []byte {
		var transcript bytes.Buffer
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(&transcript, "%s\x00%d\x00", filepath.ToSlash(name), info.Mode())
			if entry.IsDir() {
				return nil
			}
			raw, err := os.ReadFile(path)
			transcript.Write(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return transcript.Bytes()
	}
	a, b := oldTranscript(roots[0]), oldTranscript(roots[1])
	if !bytes.Equal(a, b) || sha256.Sum256(a) != sha256.Sum256(b) {
		t.Fatal("control did not reproduce the old unframed tree ambiguity")
	}
	if packageDigest(t, roots[0]) == packageDigest(t, roots[1]) {
		t.Fatal("different original resource trees share an execution-integrity digest")
	}
}

func digestFixture(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	for name, raw := range map[string]string{
		"SKILL.md":             "---\nname: pinned-report\ndescription: Synthetic pin\n---\nOriginal instructions.\n",
		"references/rule.json": `{"policy":"original"}`,
		"scripts/check.py":     "print('original')\n",
	} {
		nativeWrite(t, filepath.Join(directory, name), []byte(raw), 0600)
	}
	return directory
}

func TestSkillDigestPreservesContentModesNamesAndHierarchy(t *testing.T) {
	directory := digestFixture(t)
	before := packageDigest(t, directory)
	if packageDigest(t, directory) != before || packageDigest(t, digestFixture(t)) != before {
		t.Fatal("unchanged package or identical bytes in a new allocation changed digest")
	}
	changes := map[string]func(string) error{
		"manifest-content": func(root string) error {
			return os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("changed instructions"), 0600)
		},
		"resource-content": func(root string) error {
			return os.WriteFile(filepath.Join(root, "references/rule.json"), []byte(`{"policy":"changed"}`), 0600)
		},
		"script-content": func(root string) error {
			return os.WriteFile(filepath.Join(root, "scripts/check.py"), []byte("print('changed')\n"), 0600)
		},
		"file-mode":      func(root string) error { return os.Chmod(filepath.Join(root, "scripts/check.py"), 0700) },
		"directory-mode": func(root string) error { return os.Chmod(filepath.Join(root, "references"), 0750) },
		"root-mode":      func(root string) error { return os.Chmod(root, 0750) },
		"file-name": func(root string) error {
			return os.Rename(filepath.Join(root, "references/rule.json"), filepath.Join(root, "references/renamed.json"))
		},
		"directory-name": func(root string) error {
			return os.Rename(filepath.Join(root, "references"), filepath.Join(root, "renamed"))
		},
		"hierarchy": func(root string) error {
			return os.Rename(filepath.Join(root, "references/rule.json"), filepath.Join(root, "rule.json"))
		},
		"empty-file":      func(root string) error { return os.WriteFile(filepath.Join(root, "empty"), nil, 0600) },
		"empty-directory": func(root string) error { return os.Mkdir(filepath.Join(root, "empty"), 0700) },
		"file-to-directory": func(root string) error {
			path := filepath.Join(root, "references/rule.json")
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Mkdir(path, 0700)
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			root := digestFixture(t)
			before := packageDigest(t, root)
			if err := change(root); err != nil {
				t.Fatal(err)
			}
			if packageDigest(t, root) == before {
				t.Fatal("changed original package kept its digest")
			}
		})
	}
}

func TestSkillDigestStillRejectsSymlinksAndNonRegularResources(t *testing.T) {
	for _, kind := range []string{"internal-symlink", "external-symlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			root := digestFixture(t)
			path := filepath.Join(root, "unsupported")
			var err error
			switch kind {
			case "internal-symlink":
				err = os.Symlink("SKILL.md", path)
			case "external-symlink":
				outside := filepath.Join(t.TempDir(), "resource")
				nativeWrite(t, outside, []byte("outside"), 0600)
				err = os.Symlink(outside, path)
			case "fifo":
				err = unix.Mkfifo(path, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := skillDigest([]task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(root, "SKILL.md")}}); err == nil {
				t.Fatal("unsupported resource accepted")
			}
		})
	}
}
