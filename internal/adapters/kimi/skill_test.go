package kimi

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

// A real different-tree collision in the old unframed transcript. It does
// not rely on finding a collision in SHA-256: file data swallowed a header.
func TestSkillDigestFramesArbitraryResourcePayloads(t *testing.T) {
	roots := []string{canonicalTemp(t), canonicalTemp(t)}
	for _, root := range roots {
		nativeWrite(t, filepath.Join(root, "SKILL.md"), []byte("---\nname: pinned-report\ndescription: Synthetic pin\n---\nOriginal instructions.\n"), 0600)
	}
	extraHeader := fmt.Sprintf("z\x00%d\x00", os.FileMode(0600))
	nativeWrite(t, filepath.Join(roots[0], "a"), []byte("original-resource\n"+extraHeader+"split-resource\n"), 0600)
	nativeWrite(t, filepath.Join(roots[1], "a"), []byte("original-resource\n"), 0600)
	nativeWrite(t, filepath.Join(roots[1], "z"), []byte("split-resource\n"), 0600)
	oldTranscript := func(root string) []byte {
		var b bytes.Buffer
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
			fmt.Fprintf(&b, "%s\x00%d\x00", filepath.ToSlash(name), info.Mode())
			if entry.IsDir() {
				return nil
			}
			raw, err := os.ReadFile(path)
			b.Write(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	a, b := oldTranscript(roots[0]), oldTranscript(roots[1])
	if !bytes.Equal(a, b) || sha256.Sum256(a) != sha256.Sum256(b) {
		t.Fatal("control did not reproduce the old tree framing ambiguity")
	}
	digest := func(root string) [32]byte {
		d, err := skillDigest([]task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(root, "SKILL.md")}})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if digest(roots[0]) == digest(roots[1]) {
		t.Fatal("different original resource trees share an execution-integrity digest")
	}
}
