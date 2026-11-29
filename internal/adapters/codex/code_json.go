package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Validate every nested object before interpreting native control data. A
// duplicate in a sidecar or arguments object must not acquire last-key wins.
func codeUnique(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	tokens := 0
	var value func(int) error
	value = func(depth int) error {
		tokens++
		if depth > 64 || tokens > 100000 {
			return fmt.Errorf("Codex code JSON exceeds structure bounds")
		}
		t, err := d.Token()
		if err != nil {
			return err
		}
		delim, ok := t.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				name, ok := k.(string)
				if err != nil || !ok || seen[name] {
					return fmt.Errorf("duplicate or invalid nested Codex code JSON key")
				}
				seen[name] = true
				if err := value(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return fmt.Errorf("incomplete Codex code JSON object")
			}
		case '[':
			for d.More() {
				if err := value(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return fmt.Errorf("incomplete Codex code JSON array")
			}
		default:
			return fmt.Errorf("invalid Codex code JSON delimiter")
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("trailing Codex code JSON value")
	}
	return nil
}

// Native JSON keys are case-sensitive. Reject duplicate keys before reading
// security-sensitive fields; encoding/json's struct matching is too permissive.
func codeObject(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected native JSON object")
	}
	out := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("invalid native JSON key")
		}
		if _, ok := out[name]; ok {
			return nil, fmt.Errorf("duplicate native JSON key")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		out[name] = value
	}
	if token, err = d.Token(); err != nil || token != json.Delim('}') {
		return nil, fmt.Errorf("unfinished native JSON object")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing native JSON value")
	}
	return out, nil
}

func codeString(o map[string]json.RawMessage, name string) (string, error) {
	raw, ok := o[name]
	var value string
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("missing or invalid native %s", name)
	}
	return value, nil
}

func codeRead(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("unsupported Codex code file %q", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, fmt.Errorf("Codex code file exceeds read bound")
	}
	return raw, nil
}
