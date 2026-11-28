package kimi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Native JSON keys are case-sensitive. Reject duplicate keys before reading
// security-sensitive fields; encoding/json's struct matching is too permissive.
func object(raw []byte) (map[string]json.RawMessage, error) {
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

func stringField(o map[string]json.RawMessage, name string) (string, error) {
	raw, ok := o[name]
	var value string
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("missing or invalid native %s", name)
	}
	return value, nil
}

func readFile(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("unsupported Kimi file %q", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, fmt.Errorf("Kimi file exceeds read bound")
	}
	return raw, nil
}
