package codex

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

type codeFileMeta struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}
type codeFile struct {
	Mode fs.FileMode
	Data []byte
}

func codeDigest(raw []byte) codeContent {
	h := sha256.Sum256(raw)
	return codeContent{hex.EncodeToString(h[:]), int64(len(raw))}
}
func codeManifest(tree map[string]codeFile) map[string]codeFileMeta {
	out := map[string]codeFileMeta{}
	for name, f := range tree {
		h := codeDigest(f.Data)
		out[name] = codeFileMeta{h.SHA256, h.Size, uint32(f.Mode.Perm())}
	}
	return out
}
func codeWorkspace(ctx context.Context, dir, result string) (map[string]codeFile, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	tree := map[string]codeFile{}
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		base := filepath.Base(name)
		if base == ".git" || base == ".codex" || entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("code workspace contains native/git configuration or a link")
		}
		if base == ".env" || strings.HasPrefix(base, ".env.") {
			return fmt.Errorf("code projects cannot supply process environment configuration")
		}
		if name == "out" || base == "__pycache__" || base == ".pytest_cache" {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return fmt.Errorf("code reserved directory is not a directory")
		}
		if name == result || strings.HasSuffix(name, ".pyc") {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !asset.SafePath(filepath.ToSlash(name)) || strings.ContainsAny(name, "\x00\r\n\t \\\"") {
			return fmt.Errorf("code workspace contains an unsupported path or link")
		}
		if entry.IsDir() {
			if base == ".git" || base == ".codex" {
				return fmt.Errorf("code projects cannot supply native/git configuration")
			}
			return nil
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("code workspace requires regular files")
		}
		if len(tree) >= 256 || info.Size() > 8<<20 || total+info.Size() > 32<<20 {
			return fmt.Errorf("code workspace exceeds its bound")
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
		f.Close()
		if err != nil || int64(len(raw)) != info.Size() {
			return fmt.Errorf("code workspace changed during capture")
		}
		total += info.Size()
		tree[filepath.ToSlash(name)] = codeFile{info.Mode(), raw}
		return nil
	})
	return tree, err
}
func codeTestsUnchanged(before, after map[string]codeFile) bool {
	for name, f := range before {
		if name == "tests" || strings.HasPrefix(name, "tests/") {
			now, ok := after[name]
			if !ok || now.Mode != f.Mode || !bytes.Equal(now.Data, f.Data) {
				return false
			}
		}
	}
	return true
}
func codeSameTree(a, b map[string]codeFile) bool {
	if len(a) != len(b) {
		return false
	}
	for name, f := range a {
		v, ok := b[name]
		if !ok || f.Mode != v.Mode || !bytes.Equal(f.Data, v.Data) {
			return false
		}
	}
	return true
}
func codeSourceChanged(a, b map[string]codeFile) bool {
	for name := range b {
		if !strings.HasPrefix(name, "tests/") {
			if _, ok := a[name]; !ok {
				return true
			}
		}
	}
	for name, f := range a {
		if strings.HasPrefix(name, "tests/") {
			continue
		}
		v, ok := b[name]
		if !ok || f.Mode != v.Mode || !bytes.Equal(f.Data, v.Data) {
			return true
		}
	}
	return false
}
func codeLines(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	return strings.SplitAfter(string(raw), "\n")
}
func codePatch(before, after map[string]codeFile) ([]byte, error) {
	names := map[string]bool{}
	for n := range before {
		names[n] = true
	}
	for n := range after {
		names[n] = true
	}
	ordered := make([]string, 0, len(names))
	for n := range names {
		ordered = append(ordered, n)
	}
	sort.Strings(ordered)
	var out bytes.Buffer
	for _, name := range ordered {
		a, aok := before[name]
		b, bok := after[name]
		if aok && bok && a.Mode == b.Mode && bytes.Equal(a.Data, b.Data) {
			continue
		}
		if !utf8.Valid(a.Data) || !utf8.Valid(b.Data) || bytes.IndexByte(a.Data, 0) >= 0 || bytes.IndexByte(b.Data, 0) >= 0 {
			return nil, fmt.Errorf("code patch only supports UTF-8 text changes")
		}
		fmt.Fprintf(&out, "diff --git a/%s b/%s\n", name, name)
		if !aok {
			fmt.Fprintf(&out, "new file mode %06o\n", 0100000|b.Mode.Perm())
		} else if !bok {
			fmt.Fprintf(&out, "deleted file mode %06o\n", 0100000|a.Mode.Perm())
		} else if a.Mode != b.Mode {
			fmt.Fprintf(&out, "old mode %06o\nnew mode %06o\n", 0100000|a.Mode.Perm(), 0100000|b.Mode.Perm())
		}
		if len(a.Data) == 0 && len(b.Data) == 0 {
			continue
		}
		if aok && bok && bytes.Equal(a.Data, b.Data) {
			continue
		}
		left, right := "a/"+name, "b/"+name
		if !aok {
			left = "/dev/null"
		}
		if !bok {
			right = "/dev/null"
		}
		fmt.Fprintf(&out, "--- %s\n+++ %s\n", left, right)
		lines := func(raw []byte) []string {
			if len(raw) == 0 {
				return nil
			}
			v := strings.SplitAfter(string(raw), "\n")
			if v[len(v)-1] == "" {
				v = v[:len(v)-1]
			}
			return v
		}
		aa, bb := lines(a.Data), lines(b.Data)
		startA, startB := 1, 1
		if len(aa) == 0 {
			startA = 0
		}
		if len(bb) == 0 {
			startB = 0
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", startA, len(aa), startB, len(bb))
		for _, pair := range []struct {
			prefix byte
			lines  []string
		}{{'-', aa}, {'+', bb}} {
			for _, line := range pair.lines {
				out.WriteByte(pair.prefix)
				out.WriteString(line)
				if !strings.HasSuffix(line, "\n") {
					out.WriteString("\n\\ No newline at end of file\n")
				}
			}
		}
	}
	if out.Len() == 0 || out.Len() > 8<<20 {
		return nil, fmt.Errorf("code delivery requires a bounded actual patch")
	}
	return out.Bytes(), nil
}
func writeCodeDelivery(work, result string, receipt codeReceipt, patch, stdout, stderr []byte) error {
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw) > task.MaxCodeReceiptBytes {
		return fmt.Errorf("code receipt exceeds its bound")
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(result, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	writer := tar.NewWriter(f)
	for _, entry := range []struct {
		name string
		raw  []byte
	}{{"changes.patch", patch}, {"tests.json", raw}, {"tests.stdout", stdout}, {"tests.stderr", stderr}} {
		if err = writer.WriteHeader(&tar.Header{Name: entry.name, Mode: 0600, Size: int64(len(entry.raw)), Typeflag: tar.TypeReg}); err != nil {
			break
		}
		if _, err = writer.Write(entry.raw); err != nil {
			break
		}
	}
	err2 := writer.Close()
	err3 := f.Close()
	if err != nil {
		return err
	}
	if err2 != nil {
		return err2
	}
	return err3
}
