package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

type object = map[string]any

func stringValue(v any) string { s, _ := v.(string); return s }
func mapValue(v any) object    { m, _ := v.(map[string]any); return m }

func decodeObject(raw []byte) (object, error) {
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("invalid Gemini JSON encoding")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		if depth > 64 {
			return nil, fmt.Errorf("Gemini JSON nesting exceeds limit")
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
					return nil, fmt.Errorf("duplicate or ambiguous Gemini JSON field")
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
			return nil, fmt.Errorf("invalid Gemini JSON delimiter")
		default:
			return token, nil
		}
	}
	v, err := read(0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing Gemini JSON data")
	}
	m := mapValue(v)
	if m == nil {
		return nil, fmt.Errorf("Gemini JSON record must be an object")
	}
	return m, nil
}

func arrayValue(v any) []any { a, _ := v.([]any); return a }
func same(a, b any) bool {
	x, e := json.Marshal(a)
	y, f := json.Marshal(b)
	return e == nil && f == nil && bytes.Equal(x, y)
}

type nativeCall struct {
	id, name, output, text string
	args                   object
}
type turnTrace struct {
	text, model string
	calls       []nativeCall
}

func parseTurn(raw []byte, id, model string, prompt []byte, file *fileTurn) (*turnTrace, error) {
	if len(raw) == 0 || len(raw) > 2<<20 || raw[len(raw)-1] != '\n' {
		return nil, fmt.Errorf("incomplete Gemini stream")
	}
	trace := &turnTrace{model: model}
	pending := map[string]int{}
	seen := map[string]bool{}
	initialized, user, terminal := false, false, false
	lastAssistant, lastResult, index := -1, -1, 0
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
		e, err := decodeObject(line)
		if err != nil {
			return nil, err
		}
		if terminal {
			return nil, fmt.Errorf("trailing Gemini stream event")
		}
		switch stringValue(e["type"]) {
		case "init":
			if index != 0 || initialized || e["session_id"] != id || e["model"] != model {
				return nil, fmt.Errorf("foreign or repeated Gemini init")
			}
			initialized = true
		case "message":
			if !initialized {
				return nil, fmt.Errorf("Gemini message before init")
			}
			text, ok := e["content"].(string)
			if !ok {
				return nil, fmt.Errorf("invalid Gemini message")
			}
			if e["role"] == "user" {
				if user || index != 1 || text != string(prompt) {
					return nil, fmt.Errorf("Gemini current user does not match assigned input")
				}
				user = true
			} else if e["role"] == "assistant" && user && len(pending) == 0 {
				trace.text += text
				lastAssistant = index
			} else {
				return nil, fmt.Errorf("invalid Gemini message ordering")
			}
		case "tool_use":
			callID, name, args := stringValue(e["tool_id"]), stringValue(e["tool_name"]), mapValue(e["parameters"])
			if !user || file == nil || callID == "" || seen[callID] || args == nil || len(pending) != 0 {
				return nil, fmt.Errorf("unexpected or repeated Gemini tool call")
			}
			if name != "mcp_report_render" {
				if name != "activate_skill" || len(file.skills) != 1 || len(trace.calls) != 0 || args["name"] != file.skills[0].Name {
					return nil, fmt.Errorf("unassigned Gemini tool or skill")
				}
				for key := range args {
					if key != "name" && key != "wait_for_previous" {
						return nil, fmt.Errorf("unknown Gemini skill argument")
					}
				}
			} else if len(file.skills) == 1 && (len(trace.calls) != 1 || trace.calls[0].name != "activate_skill" || trace.calls[0].output == "") {
				return nil, fmt.Errorf("Gemini render did not follow native skill activation")
			}
			seen[callID] = true
			pending[callID] = len(trace.calls)
			trace.calls = append(trace.calls, nativeCall{id: callID, name: name, args: args, text: trace.text})
			trace.text = ""
		case "tool_result":
			callID := stringValue(e["tool_id"])
			i, ok := pending[callID]
			if !ok || e["status"] != "success" || e["error"] != nil || strings.TrimSpace(stringValue(e["output"])) == "" {
				return nil, fmt.Errorf("Gemini tool failed or returned an unmatched result")
			}
			trace.calls[i].output = stringValue(e["output"])
			delete(pending, callID)
			lastResult = index
		case "result":
			if !user || e["status"] != "success" || e["error"] != nil || len(pending) != 0 || strings.TrimSpace(trace.text) == "" || lastAssistant <= lastResult {
				return nil, fmt.Errorf("Gemini has no successful final current-turn response")
			}
			terminal = true
		default:
			return nil, fmt.Errorf("unsupported Gemini stream event")
		}
		index++
	}
	if !terminal {
		return nil, fmt.Errorf("missing Gemini terminal event")
	}
	want := 0
	if file != nil {
		want = 1 + len(file.skills)
	}
	if len(trace.calls) != want {
		return nil, fmt.Errorf("Gemini did not perform exactly the assigned tools")
	}
	if file != nil && trace.calls[len(trace.calls)-1].name != "mcp_report_render" {
		return nil, fmt.Errorf("Gemini did not render the report")
	}
	return trace, nil
}
