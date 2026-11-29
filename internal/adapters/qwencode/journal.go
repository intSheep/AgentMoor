package qwencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

type nativeCall struct {
	id                  string
	args                json.RawMessage
	output              string
	telemetry, returned bool
}
type semantic struct {
	kind, id, text string
	args           json.RawMessage
}
type journalTurn struct {
	input, promptID, text string
	calls                 []nativeCall
	semantics             []semantic
	attributed            bool
}
type journalProof struct {
	raw   []byte
	turns []journalTurn
}
type journalState struct {
	id, cwd, model, mode string
	file                 *fileTurn
	turns                []journalTurn
	head                 string
	permission           bool
	workflow             bool
	lastPrompt           int
	calls                map[string]bool
	started, ended, api  map[string]bool
	activeRequest        string
	apiReady             bool
	requestStart         json.RawMessage
	responseID           string
	responseText         *string
	responses            map[string]bool
}

func sameJSON(a, b []byte) bool {
	var x, y any
	left := json.NewDecoder(bytes.NewReader(a))
	left.UseNumber()
	right := json.NewDecoder(bytes.NewReader(b))
	right.UseNumber()
	return left.Decode(&x) == nil && right.Decode(&y) == nil && reflect.DeepEqual(x, y)
}
func boolField(o map[string]json.RawMessage, k string, v bool) bool {
	return bytes.Equal(bytes.TrimSpace(o[k]), []byte(strconv.FormatBool(v)))
}
func intField(o map[string]json.RawMessage, k string, v int) bool {
	return bytes.Equal(bytes.TrimSpace(o[k]), []byte(strconv.Itoa(v)))
}
func nativeMode(file *fileTurn) string {
	if file != nil && len(file.skills) == 1 {
		return "auto"
	}
	return "default"
}
func (s *journalState) current() *journalTurn {
	if len(s.turns) == 0 {
		return nil
	}
	return &s.turns[len(s.turns)-1]
}
func (s *journalState) complete() bool {
	t := s.current()
	if t == nil || strings.TrimSpace(t.text) == "" || !t.attributed {
		return false
	}
	if s.file == nil {
		return len(t.calls) == 0
	}
	return len(t.calls) == 1 && t.calls[0].returned && t.calls[0].telemetry
}

func inspectJournal(ctx context.Context, raw []byte, id, cwd, model string, file *fileTurn) (journalProof, error) {
	fail := func(reason string) (journalProof, error) { return journalProof{}, fmt.Errorf("%s", reason) }
	if len(raw) == 0 || len(raw) > maxJournal || raw[len(raw)-1] != '\n' {
		return fail("incomplete or oversized Qwen original journal")
	}
	s := journalState{id: id, cwd: cwd, model: model, mode: nativeMode(file), file: file, lastPrompt: -1, calls: map[string]bool{}, started: map[string]bool{}, ended: map[string]bool{}, api: map[string]bool{}, responses: map[string]bool{}}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	seen := map[string]bool{}
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return journalProof{}, err
		}
		if len(seen) > 100000 {
			return fail("too many Qwen native rows")
		}
		line := scanner.Bytes()
		if err := uniqueJSON(line); err != nil {
			return journalProof{}, err
		}
		o, err := object(line)
		if err != nil {
			return journalProof{}, err
		}
		if onlyKeys(o, "uuid", "parentUuid", "sessionId", "timestamp", "type", "provenance", "cwd", "version", "subtype", "systemPayload", "executionContext", "message", "promptId", "model", "usageMetadata", "toolCallResult", "contextWindowSize") != nil {
			return fail("unsupported Qwen native record fields")
		}
		uuid, err := stringField(o, "uuid")
		if err != nil || !sessionfile.UUID(uuid) || seen[uuid] {
			return fail("invalid or duplicate Qwen native row identity")
		}
		seen[uuid] = true
		parent := ""
		if !bytes.Equal(bytes.TrimSpace(o["parentUuid"]), []byte("null")) {
			parent, err = stringField(o, "parentUuid")
			if err != nil || !sessionfile.UUID(parent) {
				return fail("invalid Qwen native parent")
			}
		}
		if parent != s.head || equalField(o, "sessionId", id) != nil || equalField(o, "cwd", cwd) != nil || equalField(o, "version", "0.29.0") != nil {
			return fail("Qwen original identity, controller or parent chain changed")
		}
		stamp, err := stringField(o, "timestamp")
		if err != nil {
			return journalProof{}, err
		}
		if _, err = time.Parse(time.RFC3339Nano, stamp); err != nil {
			return fail("invalid Qwen native timestamp")
		}
		kind, err := stringField(o, "type")
		if err != nil {
			return journalProof{}, err
		}
		switch kind {
		case "system":
			if equalField(o, "provenance", "system") != nil {
				return fail("Qwen system provenance changed")
			}
			if err = s.system(o, len(seen)); err != nil {
				return journalProof{}, err
			}
		case "user":
			if !s.workflow || s.current() != nil && !s.complete() || s.activeRequest != "" || s.apiReady {
				return fail("Qwen started another question before completing its original turn")
			}
			if onlyKeys(o, "uuid", "parentUuid", "sessionId", "timestamp", "type", "provenance", "cwd", "version", "executionContext", "message", "promptId") != nil || equalField(o, "provenance", "real_user") != nil {
				return fail("unsupported Qwen real user record")
			}
			ec, err := object(o["executionContext"])
			if err != nil || onlyKeys(ec, "modelId", "authType", "approvalMode") != nil || equalField(ec, "modelId", model) != nil || equalField(ec, "authType", "openai") != nil || equalField(ec, "approvalMode", s.mode) != nil {
				return fail("Qwen restored another model, auth or permission profile")
			}
			prompt, err := stringField(o, "promptId")
			prefix := id + "########"
			if err != nil || !strings.HasPrefix(prompt, prefix) {
				return fail("Qwen user lost its prompt identity")
			}
			n, err := strconv.Atoi(strings.TrimPrefix(prompt, prefix))
			if err != nil || n < 0 || n <= s.lastPrompt || prompt != prefix+strconv.Itoa(n) {
				return fail("Qwen reused or rewound its native prompt")
			}
			s.lastPrompt = n
			input, err := singleNativeText(o["message"], "user")
			if err != nil || strings.TrimSpace(input) == "" || strings.ContainsRune(input, '\x00') {
				return fail("Qwen has no complete business question")
			}
			if file != nil && len(file.skills) == 1 {
				if _, err = originalSkillQuestion(input, id, file); err != nil {
					return journalProof{}, err
				}
			} else if strings.HasPrefix(strings.TrimSpace(input), "/") {
				return fail("Qwen restored an unapproved native control prompt")
			}
			s.turns = append(s.turns, journalTurn{input: input, promptID: prompt})
		case "assistant":
			t := s.current()
			if t == nil || t.text != "" || !t.attributed || !s.permission || !s.apiReady || s.activeRequest != "" || equalField(o, "provenance", "assistant_output") != nil || equalField(o, "model", model) != nil {
				return fail("Qwen assistant lacks its current completed model request")
			}
			if len(t.calls) > 0 && !t.calls[len(t.calls)-1].returned {
				return fail("Qwen assistant abandoned an incomplete tool")
			}
			if onlyKeys(o, "uuid", "parentUuid", "sessionId", "timestamp", "type", "provenance", "cwd", "version", "model", "message", "usageMetadata", "contextWindowSize") != nil {
				return fail("unsupported Qwen assistant fields")
			}
			if err := nativeUsage(o); err != nil {
				return journalProof{}, err
			}
			parts, err := nativeParts(o["message"], "model")
			if err != nil || len(parts) != 1 {
				return fail("Qwen requires one current native content part")
			}
			part, err := object(parts[0])
			if err != nil {
				return journalProof{}, err
			}
			if text, ok := part["text"]; ok {
				if onlyKeys(part, "text") != nil {
					return fail("mixed Qwen assistant content")
				}
				var value string
				if json.Unmarshal(text, &value) != nil || strings.TrimSpace(value) == "" {
					return fail("Qwen omitted its final text")
				}
				if s.responseText == nil || *s.responseText != value {
					return fail("Qwen model telemetry differs from its final durable text")
				}
				t.text = value
				t.semantics = append(t.semantics, semantic{kind: "text", text: value})
			} else {
				if s.responseText != nil || file == nil || len(t.calls) != 0 || onlyKeys(part, "functionCall") != nil {
					return fail("Qwen invoked tools outside its assigned current report")
				}
				call, err := object(part["functionCall"])
				if err != nil || onlyKeys(call, "id", "name", "args") != nil || equalField(call, "name", reportName) != nil {
					return fail("Qwen called an unapproved tool")
				}
				cid, err := stringField(call, "id")
				if err != nil || cid == "" || s.calls[cid] {
					return fail("Qwen tool identity missing or duplicated")
				}
				if _, err = object(call["args"]); err != nil {
					return journalProof{}, err
				}
				s.calls[cid] = true
				t.calls = append(t.calls, nativeCall{id: cid, args: bytes.Clone(call["args"])})
				t.semantics = append(t.semantics, semantic{kind: "call", id: cid, args: bytes.Clone(call["args"])})
			}
			s.apiReady = false
		case "tool_result":
			t := s.current()
			if t == nil || len(t.calls) != 1 || t.calls[0].returned || !t.calls[0].telemetry || t.text != "" || equalField(o, "provenance", "tool_result") != nil || onlyKeys(o, "uuid", "parentUuid", "sessionId", "timestamp", "type", "provenance", "cwd", "version", "message", "toolCallResult") != nil {
				return fail("unmatched, failed or duplicated Qwen tool result")
			}
			result, err := object(o["toolCallResult"])
			if err != nil || onlyKeys(result, "callId", "status", "resultDisplay", "executionStatus") != nil || equalField(result, "callId", t.calls[0].id) != nil || equalField(result, "status", "success") != nil || equalField(result, "executionStatus", "success") != nil {
				return fail("Qwen tool failed even if terminal result succeeds")
			}
			display, err := stringField(result, "resultDisplay")
			if err != nil || display == "" {
				return fail("Qwen tool returned no actual content")
			}
			parts, err := nativeParts(o["message"], "user")
			if err != nil || len(parts) != 1 {
				return fail("unsupported Qwen tool response parts")
			}
			part, err := object(parts[0])
			if err != nil || onlyKeys(part, "functionResponse") != nil {
				return fail("unsupported Qwen tool response")
			}
			response, err := object(part["functionResponse"])
			if err != nil || onlyKeys(response, "id", "name", "response") != nil || equalField(response, "id", t.calls[0].id) != nil || equalField(response, "name", reportName) != nil {
				return fail("Qwen tool response changed its call or tool identity")
			}
			content, err := object(response["response"])
			if err != nil || onlyKeys(content, "output") != nil || equalField(content, "output", display) != nil {
				return fail("Qwen tool durable output differs from its display or has an error")
			}
			t.calls[0].output = display
			t.calls[0].returned = true
			t.semantics = append(t.semantics, semantic{kind: "result", id: t.calls[0].id, text: display})
		default:
			return fail("unsupported Qwen durable control record " + kind)
		}
		s.head = uuid
	}
	if scanner.Err() != nil || !s.workflow || !s.complete() || s.activeRequest != "" || s.apiReady {
		return fail("incomplete Qwen native session")
	}
	for id := range s.started {
		if !s.ended[id] || !s.api[id] {
			return fail("Qwen retained an incomplete model request")
		}
	}
	return journalProof{raw: bytes.Clone(raw), turns: s.turns}, nil
}

func nativeParts(raw []byte, role string) ([]json.RawMessage, error) {
	m, err := object(raw)
	if err != nil || onlyKeys(m, "role", "parts") != nil || equalField(m, "role", role) != nil {
		return nil, fmt.Errorf("unsupported Qwen native message role/shape")
	}
	return array(m["parts"])
}
func singleNativeText(raw []byte, role string) (string, error) {
	p, err := nativeParts(raw, role)
	if err != nil || len(p) != 1 {
		return "", fmt.Errorf("Qwen requires one native text part")
	}
	o, err := object(p[0])
	if err != nil || onlyKeys(o, "text") != nil {
		return "", fmt.Errorf("unsupported Qwen text part")
	}
	return stringField(o, "text")
}

func verifyJournal(after, before journalProof, trace resultTrace, prompt string, continuation bool, file *fileTurn) error {
	if len(after.turns) == 0 || (!continuation && len(after.turns) != 1) || (continuation && (len(after.turns) != len(before.turns)+1 || len(after.raw) <= len(before.raw) || !bytes.HasPrefix(after.raw, before.raw))) {
		return fmt.Errorf("Qwen did not append exactly one turn to its original raw history")
	}
	current := after.turns[len(after.turns)-1]
	expected := prompt + "\n\n"
	if file != nil && len(file.skills) == 1 {
		if !strings.HasPrefix(current.input, "Base directory for this skill: "+filepath.Dir(file.skills[0].Manifest)+"\n") {
			return fmt.Errorf("Qwen current Skill base differs from its assigned original manifest")
		}
		question, err := originalSkillQuestion(current.input, trace.session, file)
		if err != nil || question != prompt {
			return fmt.Errorf("Qwen current Skill expansion differs from the assigned original question")
		}
		expected = current.input
	}
	if current.input != expected || current.text != trace.text || len(current.semantics) != len(trace.semantics) {
		return fmt.Errorf("Qwen stdout/durable current question or results differ")
	}
	for i, a := range current.semantics {
		b := trace.semantics[i]
		if a.kind != b.kind || a.id != b.id || a.text != b.text || (a.kind == "call" && !sameJSON(a.args, b.args)) {
			return fmt.Errorf("Qwen stdout/durable tool call or content differs")
		}
	}
	return nil
}
