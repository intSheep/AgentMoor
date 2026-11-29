package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

const maxTranscriptBytes = 32 << 20

type object = map[string]any

func stringValue(v any) string { s, _ := v.(string); return s }
func mapValue(v any) object    { m, _ := v.(map[string]any); return m }

func decodeObject(raw []byte) (object, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("invalid Claude JSON encoding")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		if depth > 64 {
			return nil, fmt.Errorf("Claude JSON nesting exceeds limit")
		}
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch token {
		case json.Delim('{'):
			value, keys := object{}, map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				name, ok := key.(string)
				if err != nil || !ok || keys[strings.ToLower(name)] {
					return nil, fmt.Errorf("duplicate or ambiguous Claude JSON field")
				}
				keys[strings.ToLower(name)] = true
				value[name], err = read(depth + 1)
				if err != nil {
					return nil, err
				}
			}
			_, err := dec.Token()
			return value, err
		case json.Delim('['):
			value := []any{}
			for dec.More() {
				item, err := read(depth + 1)
				if err != nil {
					return nil, err
				}
				value = append(value, item)
			}
			_, err := dec.Token()
			return value, err
		case json.Delim('}'), json.Delim(']'):
			return nil, fmt.Errorf("invalid Claude JSON delimiter")
		default:
			return token, nil
		}
	}
	v, err := read(0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing Claude JSON data")
	}
	m := mapValue(v)
	if m == nil {
		return nil, fmt.Errorf("Claude JSON record must be an object")
	}
	return m, nil
}

type turnTrace struct {
	id, text string
	messages map[string]object
	calls    map[string]object
	results  map[string]object
}

func contentBlocks(content any) ([]object, error) {
	array, ok := content.([]any)
	if !ok || len(array) == 0 {
		return nil, fmt.Errorf("Claude returned invalid message blocks")
	}
	blocks := make([]object, 0, len(array))
	for _, item := range array {
		block := mapValue(item)
		if block == nil || stringValue(block["type"]) == "" {
			return nil, fmt.Errorf("Claude returned invalid message block")
		}
		blocks = append(blocks, block)
	}
	return blocks, nil
}

func successfulToolResult(block object) bool {
	if failed, present := block["is_error"]; present && failed != false {
		return false
	}
	switch content := block["content"].(type) {
	case string:
		return strings.TrimSpace(content) != ""
	case []any:
		if len(content) == 0 {
			return false
		}
		for _, item := range content {
			m := mapValue(item)
			if m == nil || stringValue(m["type"]) != "text" || stringValue(m["text"]) == "" {
				return false
			}
		}
		return true
	}
	return false
}

func parseTurn(raw []byte, id, work, model string, file *fileTurn) (*turnTrace, error) {
	t := &turnTrace{id: id, messages: map[string]object{}, calls: map[string]object{}, results: map[string]object{}}
	var initialized, terminal bool
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		e, err := decodeObject(line)
		if err != nil || terminal || stringValue(e["session_id"]) != id {
			return nil, fmt.Errorf("invalid Claude native event stream or session")
		}
		switch stringValue(e["type"]) {
		case "system":
			if stringValue(e["subtype"]) == "ui_invalidate" && !initialized && stringValue(e["event"]) == "ui.render" {
				continue
			}
			if initialized || stringValue(e["subtype"]) != "init" || stringValue(e["cwd"]) != work || stringValue(e["model"]) != model || stringValue(e["claude_code_version"]) != "2.1.330" {
				return nil, fmt.Errorf("Claude returned a different initialization")
			}
			tools, ok := e["tools"].([]any)
			servers, serversOK := e["mcp_servers"].([]any)
			if !ok || !serversOK || (file == nil && (len(tools) != 0 || len(servers) != 0)) ||
				(file != nil && (len(tools) != 1 || tools[0] != "mcp__report__render" || len(servers) != 1 || stringValue(mapValue(servers[0])["name"]) != "report" || stringValue(mapValue(servers[0])["status"]) != "connected")) {
				return nil, fmt.Errorf("Claude advertised tools outside its assigned pool")
			}
			if file != nil && len(file.skills) == 1 {
				found := 0
				for _, item := range arrayValue(e["skills"]) {
					if item == "agentmoor-pins:"+file.skills[0].Name {
						found++
					}
				}
				if found != 1 {
					return nil, fmt.Errorf("Claude did not load the assigned native skill")
				}
			}
			initialized = true
		case "assistant", "user":
			uid := stringValue(e["uuid"])
			m := mapValue(e["message"])
			if !initialized || !sessionfile.UUID(uid) || t.messages[uid] != nil || m == nil || stringValue(m["role"]) != e["type"] || e["parent_tool_use_id"] != nil {
				return nil, fmt.Errorf("Claude returned an invalid native message")
			}
			blocks, err := contentBlocks(m["content"])
			if err != nil {
				return nil, err
			}
			var text strings.Builder
			for _, block := range blocks {
				switch stringValue(block["type"]) {
				case "text":
					if e["type"] != "assistant" || stringValue(m["model"]) != model {
						return nil, fmt.Errorf("Claude returned unsupported text content")
					}
					text.WriteString(stringValue(block["text"]))
				case "tool_use":
					call := stringValue(block["id"])
					if file == nil || e["type"] != "assistant" || stringValue(m["model"]) != model || call == "" || len(call) > 256 || t.calls[call] != nil || stringValue(block["name"]) != "mcp__report__render" || mapValue(block["input"]) == nil {
						return nil, fmt.Errorf("Claude returned an unexpected report tool call")
					}
					t.calls[call] = block
				case "tool_result":
					call := stringValue(block["tool_use_id"])
					if e["type"] != "user" || t.calls[call] == nil || t.results[call] != nil || !successfulToolResult(block) {
						return nil, fmt.Errorf("Claude report tool failed or returned an unmatched result")
					}
					t.results[call] = block
				default:
					return nil, fmt.Errorf("Claude returned unsupported native content")
				}
			}
			if e["type"] == "assistant" {
				t.text = text.String()
			}
			t.messages[uid] = m
		case "result":
			denials, ok := e["permission_denials"].([]any)
			if !initialized || e["is_error"] != false || stringValue(e["subtype"]) != "success" || stringValue(e["terminal_reason"]) != "completed" || stringValue(e["stop_reason"]) != "end_turn" ||
				!ok || len(denials) != 0 || strings.TrimSpace(t.text) == "" || stringValue(e["result"]) != t.text || len(t.calls) != len(t.results) ||
				(file != nil && len(t.calls) != 1) || (file == nil && len(t.calls) != 0) {
				return nil, fmt.Errorf("Claude returned no successful completed turn")
			}
			terminal = true
		default:
			return nil, fmt.Errorf("Claude returned an unsupported native event")
		}
	}
	if !terminal {
		return nil, fmt.Errorf("Claude returned an incomplete native turn")
	}
	return t, nil
}

func arrayValue(value any) []any { a, _ := value.([]any); return a }

func readTranscript(path, id string) ([]byte, []object, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("Claude requires a regular original native transcript")
	}
	if info.Size() > maxTranscriptBytes {
		return nil, nil, fmt.Errorf("Claude native transcript exceeds the 32 MiB limit")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxTranscriptBytes {
		return nil, nil, fmt.Errorf("Claude requires a regular native transcript within the 32 MiB limit")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxTranscriptBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxTranscriptBytes || raw[len(raw)-1] != '\n' {
		return nil, nil, fmt.Errorf("Claude requires a complete native transcript within the 32 MiB limit")
	}
	rows, err := validateTranscript(raw, id)
	return raw, rows, err
}

func validateTranscript(raw []byte, id string) ([]object, error) {
	if len(raw) == 0 || len(raw) > maxTranscriptBytes || raw[len(raw)-1] != '\n' {
		return nil, fmt.Errorf("Claude requires a complete native transcript within the 32 MiB limit")
	}
	var rows []object
	var userSeen, completed bool
	var tip string
	seen, calls, results := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, line := range bytes.Split(raw[:len(raw)-1], []byte{'\n'}) {
		e, err := decodeObject(line)
		if err != nil || stringValue(e["sessionId"]) != id {
			return nil, fmt.Errorf("Claude native history has invalid original JSON or session ownership")
		}
		if version, exists := e["version"]; exists && version != "2.1.330" {
			return nil, fmt.Errorf("Claude native history has a different runtime version")
		}
		if sidechain, exists := e["isSidechain"]; exists && sidechain != false {
			return nil, fmt.Errorf("Claude native history contains an unsupported sidechain")
		}
		if uid, exists := e["uuid"]; exists {
			name := stringValue(uid)
			if !sessionfile.UUID(name) || seen[name] {
				return nil, fmt.Errorf("Claude native history has duplicate or invalid message identity")
			}
			parent := e["parentUuid"]
			if (tip == "" && parent != nil) || (tip != "" && parent != tip) {
				return nil, fmt.Errorf("Claude native history has a foreign message parent")
			}
			seen[name] = true
			tip = name
		}
		switch stringValue(e["type"]) {
		case "user", "assistant":
			m := mapValue(e["message"])
			if !sessionfile.UUID(stringValue(e["uuid"])) || !filepath.IsAbs(stringValue(e["cwd"])) || e["version"] != "2.1.330" || m == nil || m["role"] != e["type"] {
				return nil, fmt.Errorf("Claude native history has an invalid message")
			}
			completed = false
			if e["type"] == "user" {
				userSeen = true
			} else if stringValue(m["model"]) == "" {
				return nil, fmt.Errorf("Claude native assistant omitted its model")
			}
			if text, ok := m["content"].(string); ok && e["type"] == "user" && text != "" {
				break
			}
			blocks, err := contentBlocks(m["content"])
			if err != nil {
				return nil, err
			}
			for _, block := range blocks {
				switch stringValue(block["type"]) {
				case "text":
					if _, ok := block["text"].(string); !ok {
						return nil, fmt.Errorf("invalid Claude native text")
					}
					completed = e["type"] == "assistant" && strings.TrimSpace(stringValue(block["text"])) != ""
				case "tool_use":
					completed = false
					call := stringValue(block["id"])
					if e["type"] != "assistant" || call == "" || calls[call] || stringValue(block["name"]) != "mcp__report__render" || mapValue(block["input"]) == nil {
						return nil, fmt.Errorf("Claude native history has a duplicate or foreign tool call")
					}
					calls[call] = true
				case "tool_result":
					call := stringValue(block["tool_use_id"])
					if e["type"] != "user" || !calls[call] || results[call] || !successfulToolResult(block) {
						return nil, fmt.Errorf("Claude native history has a failed or foreign tool result")
					}
					results[call] = true
				default:
					return nil, fmt.Errorf("unsupported Claude native message content")
				}
			}
		case "attachment", "atis-latch", "queue-operation", "api-request-shape", "api-request-blob", "api-request", "tools-used", "last-prompt", "cost-state", "mode":
		default:
			return nil, fmt.Errorf("unsupported Claude native history record")
		}
		rows = append(rows, e)
	}
	if len(rows) == 0 || !userSeen || !completed || len(calls) != len(results) {
		return nil, fmt.Errorf("Claude native history is incomplete")
	}
	return rows, nil
}

func assignedTranscript(projects, id string) (string, []byte, []object, error) {
	entries, err := os.ReadDir(projects)
	if err != nil {
		return "", nil, nil, err
	}
	var history string
	var raw []byte
	var rows []object
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(projects, entry.Name())
		path := filepath.Join(dir, id+".jsonl")
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		}
		if history != "" {
			return "", nil, nil, fmt.Errorf("Claude returned ambiguous native transcripts")
		}
		raw, rows, err = readTranscript(path, id)
		if err != nil {
			return "", nil, nil, err
		}
		history = dir
	}
	if history == "" {
		return "", nil, nil, fmt.Errorf("Claude omitted its assigned native transcript")
	}
	return history, raw, rows, nil
}

func verifyTranscript(raw []byte, rows []object, previous []byte, trace *turnTrace, work string, prompt []byte, file *fileTurn) error {
	if !bytes.HasPrefix(raw, previous) {
		return fmt.Errorf("Claude changed or lost original native history")
	}
	oldCount := bytes.Count(previous, []byte{'\n'})
	seen := map[string]bool{}
	promptSeen, skillSeen := false, file == nil || len(file.skills) == 0
	var tip string
	for index, row := range rows {
		if sidechain, exists := row["isSidechain"]; exists && sidechain != false {
			return fmt.Errorf("Claude native history contains an unsupported sidechain")
		}
		if uid := stringValue(row["uuid"]); uid != "" {
			parent := row["parentUuid"]
			if (tip == "" && parent != nil) || (tip != "" && parent != tip) {
				return fmt.Errorf("Claude native history departed from the main message chain")
			}
			tip = uid
		}
		if index < oldCount {
			continue
		}
		kind := stringValue(row["type"])
		if kind != "user" && kind != "assistant" {
			continue
		}
		if stringValue(row["cwd"]) != work {
			return fmt.Errorf("Claude recorded a different current workspace")
		}
		m := mapValue(row["message"])
		uid := stringValue(row["uuid"])
		if expected := trace.messages[uid]; expected != nil {
			if !sameNativeMessage(expected, m) {
				return fmt.Errorf("Claude stdout differs from its persisted native message")
			}
			seen[uid] = true
		} else if kind == "assistant" {
			return fmt.Errorf("Claude persisted an assistant absent from the current native stream")
		}
		if kind == "user" {
			if file == nil || len(file.skills) == 0 {
				promptSeen = promptSeen || m["content"] == string(prompt)
			} else {
				command := "/agentmoor-pins:" + file.skills[0].Name
				text := stringValue(m["content"])
				promptSeen = promptSeen || (strings.Contains(text, "<command-name>"+command+"</command-name>") && strings.Contains(text, "<command-args>"+strings.TrimPrefix(string(prompt), command+" ")+"</command-args>"))
				for _, item := range arrayValue(m["content"]) {
					text := stringValue(mapValue(item)["text"])
					skillSeen = skillSeen || strings.HasPrefix(text, "Base directory for this skill: "+filepath.Dir(file.skills[0].Manifest)+"\n")
				}
			}
		}
	}
	if len(seen) != len(trace.messages) || !promptSeen || !skillSeen {
		return fmt.Errorf("Claude native history omitted current input, skill expansion or output")
	}
	return nil
}

// Assistant stdout is emitted before the SDK finalizes usage and stop_reason.
// The persisted message has authoritative tool_use/end_turn and expanded usage;
// its content, identity and actual token counts must still match that event.
func sameNativeMessage(event, persisted object) bool {
	if event["role"] != "assistant" {
		return reflect.DeepEqual(event, persisted)
	}
	for _, key := range []string{"id", "type", "role", "model", "content", "stop_sequence"} {
		if !reflect.DeepEqual(event[key], persisted[key]) {
			return false
		}
	}
	for _, key := range []string{"input_tokens", "output_tokens"} {
		if !reflect.DeepEqual(mapValue(event["usage"])[key], mapValue(persisted["usage"])[key]) {
			return false
		}
	}
	reason := "end_turn"
	for _, part := range arrayValue(event["content"]) {
		if mapValue(part)["type"] == "tool_use" {
			reason = "tool_use"
		}
	}
	return persisted["stop_reason"] == reason && (event["stop_reason"] == nil || event["stop_reason"] == reason)
}
