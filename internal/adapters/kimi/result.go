package kimi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

type nativeCall struct {
	id, name, uuid, argsRaw, output string
	args                            json.RawMessage
	returned                        bool
}
type turnTrace struct {
	id, text string
	calls    []nativeCall
}

func sameJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func parseTypedResult(raw []byte, assigned string, file *fileTurn) (turnTrace, error) {
	trace := turnTrace{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	var version, answer, hint bool
	ids := map[string]bool{}
	pending := -1
	for scanner.Scan() {
		o, err := object(scanner.Bytes())
		if err != nil || hint {
			return trace, fmt.Errorf("invalid Kimi task print stream")
		}
		role, err := stringField(o, "role")
		if err != nil {
			return trace, err
		}
		if !version {
			if role != "meta" || onlyKeys(o, "role", "type", "version") != nil || equalField(o, "type", "system.version") != nil || equalField(o, "version", "2.8.1") != nil {
				return trace, fmt.Errorf("wrong Kimi native version")
			}
			version = true
			continue
		}
		switch role {
		case "assistant":
			if answer || pending >= 0 || onlyKeys(o, "role", "content", "tool_calls") != nil {
				return trace, fmt.Errorf("unexpected Kimi assistant message")
			}
			if calls, ok := o["tool_calls"]; ok {
				if file == nil {
					return trace, fmt.Errorf("Kimi text turn called a tool")
				}
				if content, ok := o["content"]; ok && !bytes.Equal(content, []byte("null")) {
					var v string
					if json.Unmarshal(content, &v) != nil || v != "" {
						return trace, fmt.Errorf("unsupported mixed Kimi tool response")
					}
				}
				values, err := array(calls)
				if err != nil || len(values) != 1 {
					return trace, fmt.Errorf("Kimi requires one approved tool per model step")
				}
				call, err := object(values[0])
				if err != nil || onlyKeys(call, "id", "type", "function") != nil || equalField(call, "type", "function") != nil {
					return trace, fmt.Errorf("invalid Kimi print tool call")
				}
				id, err := stringField(call, "id")
				if err != nil || id == "" || ids[id] {
					return trace, fmt.Errorf("duplicate or missing Kimi tool ID")
				}
				ids[id] = true
				fn, err := object(call["function"])
				if err != nil || onlyKeys(fn, "name", "arguments") != nil {
					return trace, fmt.Errorf("invalid Kimi function")
				}
				name, err := stringField(fn, "name")
				if err != nil || name != reportName && (name != "Skill" || len(file.skills) != 1) {
					return trace, fmt.Errorf("Kimi called an unapproved tool")
				}
				args, err := stringField(fn, "arguments")
				if err != nil {
					return trace, err
				}
				if _, err := object([]byte(args)); err != nil {
					return trace, err
				}
				trace.calls = append(trace.calls, nativeCall{id: id, name: name, args: []byte(args)})
				pending = len(trace.calls) - 1
			} else {
				trace.text, err = stringField(o, "content")
				if err != nil || strings.TrimSpace(trace.text) == "" {
					return trace, fmt.Errorf("Kimi returned no final text")
				}
				answer = true
			}
		case "tool":
			if file == nil || pending < 0 || onlyKeys(o, "role", "tool_call_id", "content") != nil || equalField(o, "tool_call_id", trace.calls[pending].id) != nil {
				return trace, fmt.Errorf("unmatched Kimi print tool result")
			}
			out, err := stringField(o, "content")
			if err != nil {
				return trace, err
			}
			trace.calls[pending].output = out
			trace.calls[pending].returned = true
			pending = -1
		case "meta":
			if !answer || pending >= 0 || onlyKeys(o, "role", "type", "session_id", "command", "content") != nil || equalField(o, "type", "session.resume_hint") != nil {
				return trace, fmt.Errorf("Kimi print stream did not finish its turn")
			}
			trace.id, err = stringField(o, "session_id")
			if err != nil || !nativeID(trace.id) || assigned != "" && trace.id != assigned {
				return trace, fmt.Errorf("Kimi changed its original native identity")
			}
			hint = true
		default:
			return trace, fmt.Errorf("unsupported Kimi print role")
		}
	}
	if scanner.Err() != nil || !version || !answer || !hint || pending >= 0 {
		return trace, fmt.Errorf("incomplete Kimi print stream")
	}
	return trace, nil
}
