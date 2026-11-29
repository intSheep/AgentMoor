package opencode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

type nativeStep struct {
	message, reason string
	parts           []json.RawMessage
}

type turnTrace struct {
	id, text string
	steps    []*nativeStep
}

func jsonObject(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 48 {
			return fmt.Errorf("OpenCode JSON exceeds depth bound")
		}
		token, err := d.Token()
		if err != nil {
			return err
		}
		delim, compound := token.(json.Delim)
		if !compound {
			return nil
		}
		seen := map[string]bool{}
		for d.More() {
			if delim == '{' {
				key, err := d.Token()
				name, ok := key.(string)
				if err != nil || !ok || seen[strings.ToLower(name)] {
					return fmt.Errorf("ambiguous OpenCode JSON key")
				}
				seen[strings.ToLower(name)] = true
			}
			if err := walk(depth + 1); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	}
	if err := walk(0); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing OpenCode JSON")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("OpenCode JSON must be an object")
	}
	return object, nil
}

func field(object map[string]json.RawMessage, name string) string {
	var value string
	if json.Unmarshal(object[name], &value) != nil {
		return ""
	}
	return value
}

func number(object map[string]json.RawMessage, name string) int64 {
	var value int64
	if json.Unmarshal(object[name], &value) != nil {
		return 0
	}
	return value
}

func canonical(raw json.RawMessage) ([]byte, error) {
	if _, err := jsonObject(raw); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value any
	if err := d.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func sameJSON(left, right json.RawMessage) bool {
	l, err := canonical(left)
	if err != nil {
		return false
	}
	r, err := canonical(right)
	return err == nil && bytes.Equal(l, r)
}

func nativeIdentity(value, prefix string) bool {
	return strings.HasPrefix(value, prefix) && len(value) > len(prefix) && len(value) <= 128 && !strings.ContainsAny(value, " \t\r\n\x00/\\")
}

// Fixed 1.19.6 emits a tool_use only after completion, between step_start and
// step_finish(tool-calls). There is no tool-start or session-idle JSON event.
func parseNativeTurn(raw []byte, expected string, file *fileTurn) (*turnTrace, error) {
	invalid := func() (*turnTrace, error) { return nil, fmt.Errorf("incomplete or unsupported OpenCode native turn") }
	if len(raw) == 0 || len(raw) > 2<<20 || raw[len(raw)-1] != '\n' || !utf8.Valid(raw) {
		return invalid()
	}
	trace := &turnTrace{}
	var active *nativeStep
	var stopped bool
	var text strings.Builder
	parts, messages, calls := map[string]bool{}, map[string]bool{}, map[string]bool{}
	loaded := map[string]bool{}
	allowed := map[string]string{}
	if file != nil {
		for _, skill := range file.skills {
			allowed[skill.Name] = filepath.Dir(skill.Manifest)
		}
	}
	renders, tools := 0, 0
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		e, err := jsonObject(scanner.Bytes())
		if err != nil || stopped || number(e, "timestamp") <= 0 {
			return invalid()
		}
		id := field(e, "sessionID")
		if !sessionfile.OpenCodeID.MatchString(id) || (expected != "" && id != expected) || (trace.id != "" && trace.id != id) {
			return invalid()
		}
		trace.id = id
		p, err := jsonObject(e["part"])
		pid, mid := field(p, "id"), field(p, "messageID")
		if err != nil || field(p, "sessionID") != id || !nativeIdentity(pid, "prt_") || !nativeIdentity(mid, "msg_") || parts[pid] {
			return invalid()
		}
		parts[pid] = true
		kind := field(e, "type")
		if kind == "step_start" {
			if active != nil || messages[mid] || field(p, "type") != "step-start" || len(trace.steps) >= 256 {
				return invalid()
			}
			messages[mid] = true
			active = &nativeStep{message: mid}
			trace.steps = append(trace.steps, active)
			text.Reset()
			tools = 0
		} else if active == nil || active.message != mid {
			return invalid()
		}
		active.parts = append(active.parts, append(json.RawMessage(nil), e["part"]...))
		switch kind {
		case "step_start":
		case "text", "reasoning":
			if field(p, "type") != kind {
				return invalid()
			}
			if kind == "text" {
				text.WriteString(field(p, "text"))
			}
		case "tool_use":
			if file == nil || field(p, "type") != "tool" {
				return invalid()
			}
			call, name := field(p, "callID"), field(p, "tool")
			state, err := jsonObject(p["state"])
			if err != nil || !nativeIdentity(call, "call_") || calls[call] || field(state, "status") != "completed" || field(state, "output") == "" {
				return invalid()
			}
			if _, exists := state["error"]; exists {
				return invalid()
			}
			metadata, err := jsonObject(state["metadata"])
			if err != nil || !bytes.Equal(bytes.TrimSpace(metadata["truncated"]), []byte("false")) {
				return invalid()
			}
			timing, err := jsonObject(state["time"])
			if err != nil || number(timing, "start") <= 0 || number(timing, "end") < number(timing, "start") {
				return invalid()
			}
			input, err := jsonObject(state["input"])
			if err != nil || len(input) == 0 {
				return invalid()
			}
			if name == "skill" {
				name := field(input, "name")
				if len(input) != 1 || allowed[name] == "" || loaded[name] || field(metadata, "name") != name || field(metadata, "dir") != allowed[name] {
					return invalid()
				}
				loaded[name] = true
			} else if name == "report_render" {
				if len(loaded) != len(allowed) {
					return invalid()
				}
				renders++
			} else {
				return invalid()
			}
			calls[call] = true
			tools++
		case "step_finish":
			if field(p, "type") != "step-finish" {
				return invalid()
			}
			active.reason = field(p, "reason")
			if active.reason == "stop" {
				if tools != 0 || strings.TrimSpace(text.String()) == "" {
					return invalid()
				}
				trace.text = text.String()
				stopped = true
			} else if active.reason != "tool-calls" || tools == 0 {
				return invalid()
			}
			active = nil
		default:
			return invalid()
		}
	}
	if scanner.Err() != nil || !stopped || active != nil || (file != nil && (renders == 0 || len(loaded) != len(allowed))) {
		return invalid()
	}
	return trace, nil
}

type nativeExport struct{ messages []json.RawMessage }

func readExport(path, id, workspace string) (nativeExport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nativeExport{}, err
	}
	if len(raw) > 32<<20 || !utf8.Valid(raw) {
		return nativeExport{}, fmt.Errorf("OpenCode export exceeds native bound")
	}
	object, err := jsonObject(raw)
	if err != nil {
		return nativeExport{}, err
	}
	info, err := jsonObject(object["info"])
	if err != nil || field(info, "id") != id || field(info, "directory") != workspace || field(info, "version") != "1.19.6" {
		return nativeExport{}, fmt.Errorf("OpenCode export identity, directory or version changed")
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(object["messages"], &messages); err != nil || messages == nil {
		return nativeExport{}, fmt.Errorf("OpenCode export lacks native messages")
	}
	return nativeExport{messages: messages}, nil
}

// Compare the emitted native parts with the raw export and preserve every
// previous message/part value. A printed stop alone is not a success receipt.
func verifyExport(current, previous nativeExport, trace *turnTrace, prompt []byte, workspace string, typed bool) error {
	fail := func() error { return fmt.Errorf("OpenCode exported history does not match the completed native turn") }
	if len(current.messages) != len(previous.messages)+1+len(trace.steps) {
		return fail()
	}
	for i, old := range previous.messages {
		if !sameJSON(old, current.messages[i]) {
			return fail()
		}
	}
	messageIDs, partIDs, callIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, raw := range current.messages {
		message, err := jsonObject(raw)
		if err != nil {
			return fail()
		}
		info, err := jsonObject(message["info"])
		if err != nil {
			return fail()
		}
		mid := field(info, "id")
		if !nativeIdentity(mid, "msg_") || messageIDs[mid] || field(info, "sessionID") != trace.id {
			return fail()
		}
		messageIDs[mid] = true
		var parts []json.RawMessage
		if json.Unmarshal(message["parts"], &parts) != nil || parts == nil {
			return fail()
		}
		for _, raw := range parts {
			part, err := jsonObject(raw)
			if err != nil {
				return fail()
			}
			pid := field(part, "id")
			if !nativeIdentity(pid, "prt_") || partIDs[pid] || field(part, "sessionID") != trace.id || field(part, "messageID") != mid {
				return fail()
			}
			partIDs[pid] = true
			if field(part, "type") == "tool" {
				call := field(part, "callID")
				if call == "" || callIDs[call] {
					return fail()
				}
				callIDs[call] = true
			}
		}
	}
	user, _ := jsonObject(current.messages[len(previous.messages)])
	userInfo, _ := jsonObject(user["info"])
	if field(userInfo, "role") != "user" {
		return fail()
	}
	var userParts []json.RawMessage
	if json.Unmarshal(user["parts"], &userParts) != nil || len(userParts) != 1 {
		return fail()
	}
	userPart, err := jsonObject(userParts[0])
	if err != nil || field(userPart, "type") != "text" || field(userPart, "text") != string(prompt) {
		return fail()
	}
	for i, step := range trace.steps {
		message, _ := jsonObject(current.messages[len(previous.messages)+1+i])
		info, _ := jsonObject(message["info"])
		timing, _ := jsonObject(info["time"])
		path, _ := jsonObject(info["path"])
		if field(info, "role") != "assistant" || field(info, "id") != step.message || field(info, "parentID") != field(userInfo, "id") || field(info, "finish") != step.reason ||
			number(timing, "created") <= 0 || number(timing, "completed") < number(timing, "created") || field(path, "cwd") != workspace {
			return fail()
		}
		if _, exists := info["error"]; exists {
			return fail()
		}
		if typed && (field(info, "providerID") != "agentmoor" || field(info, "modelID") != "allocated") {
			return fail()
		}
		var parts []json.RawMessage
		if json.Unmarshal(message["parts"], &parts) != nil || len(parts) != len(step.parts) {
			return fail()
		}
		for j, part := range parts {
			if !sameJSON(part, step.parts[j]) {
				return fail()
			}
		}
	}
	return nil
}
