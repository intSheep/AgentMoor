package kimi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeJSONRequiresCaseSensitiveUniqueObjects(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{`, `{"id":"one","id":"two"}`, `{} {}`, `{} true`} {
		if _, err := object([]byte(raw)); err == nil {
			t.Errorf("accepted malformed or ambiguous native JSON: %s", raw)
		}
	}
	for _, raw := range []string{`{}`, `{"id":null}`, `{"id":42}`, `{"ID":"upper-case"}`} {
		o, err := object([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stringField(o, "id"); err == nil {
			t.Errorf("accepted missing or invalid exact native field: %s", raw)
		}
	}
	o, err := object([]byte(`{"id":"native-value","opaque":{"keep":"original"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := stringField(o, "id"); err != nil || got != "native-value" {
		t.Fatal("could not read exact native field", got, err)
	}
}

func TestReadFileIsBoundedAndRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	writeKimiFile(t, filepath.Join(dir, "original"), []byte("original"))
	if got, err := readFile(root, "original", 8); err != nil || string(got) != "original" {
		t.Fatal("bounded original read failed", string(got), err)
	}
	if _, err := readFile(root, "original", 7); err == nil {
		t.Fatal("accepted oversized native file")
	}
	if err := os.Symlink("original", filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := readFile(root, "linked", 8); err == nil {
		t.Fatal("followed native file symlink")
	}
	if _, err := readFile(root, ".", 8); err == nil {
		t.Fatal("accepted directory as a native file")
	}
}
