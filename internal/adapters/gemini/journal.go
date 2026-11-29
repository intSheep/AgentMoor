package gemini

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

const maxJournalBytes = 32 << 20

type nativeJournal struct {
	id       string
	messages []object
}

// Canonical parts are a derived validation view only. Original JSONL bytes are
// never replaced with this view. 0.70.0 stores calls in toolCalls first and
// normalizes them into content when resuming.
func messageParts(message object) ([]any, error) {
	var parts []any
	switch value := message["content"].(type) {
	case string:
		if value != "" {
			parts = append(parts, object{"text": value})
		}
	case []any:
		parts = append(parts, value...)
	default:
		return nil, fmt.Errorf("invalid Gemini native content")
	}
	for _, value := range parts {
		part := mapValue(value)
		if part == nil {
			return nil, fmt.Errorf("invalid Gemini native part")
		}
		types := 0
		for _, key := range []string{"text", "functionCall", "functionResponse"} {
			if _, ok := part[key]; ok {
				types++
			}
		}
		if types != 1 {
			return nil, fmt.Errorf("ambiguous Gemini native part")
		}
		for key := range part {
			if key != "text" && key != "functionCall" && key != "functionResponse" && key != "thoughtSignature" {
				return nil, fmt.Errorf("unsupported Gemini native part")
			}
		}
	}
	for _, value := range arrayValue(message["toolCalls"]) {
		call := mapValue(value)
		if stringValue(call["id"]) == "" || stringValue(call["name"]) == "" || mapValue(call["args"]) == nil {
			return nil, fmt.Errorf("invalid Gemini native call identity")
		}
		function := object{"id": call["id"], "name": call["name"], "args": call["args"]}
		found := false
		for _, value := range parts {
			part := mapValue(value)
			if mapValue(part["functionCall"])["id"] == call["id"] {
				if !same(part["functionCall"], function) {
					return nil, fmt.Errorf("Gemini content/toolCalls disagree")
				}
				found = true
			}
		}
		if !found {
			parts = append(parts, object{"functionCall": function})
		}
	}
	// A patched content array must not smuggle an extra call/result alongside
	// the separately recorded successful toolCalls.
	if message["type"] == "gemini" {
		seen := map[string]bool{}
		for _, value := range parts {
			part := mapValue(value)
			if part["functionResponse"] != nil {
				return nil, fmt.Errorf("Gemini assistant contains a tool result")
			}
			if function := mapValue(part["functionCall"]); function != nil {
				id := stringValue(function["id"])
				found := false
				for _, value := range arrayValue(message["toolCalls"]) {
					call := mapValue(value)
					if call["id"] == id {
						found = true
					}
				}
				if id == "" || seen[id] || !found {
					return nil, fmt.Errorf("Gemini content contains an unrecorded or repeated call")
				}
				seen[id] = true
			}
		}
	}
	return parts, nil
}

func contextMessage(message object) bool {
	if message["type"] != "user" {
		return false
	}
	parts, err := messageParts(message)
	if err != nil || len(parts) != 1 {
		return false
	}
	text := stringValue(mapValue(parts[0])["text"])
	return strings.HasPrefix(text, "<session_context>\nThis is the Gemini CLI.") && strings.HasSuffix(text, "</session_context>")
}

func messageText(message object) string {
	parts, err := messageParts(message)
	if err != nil {
		return ""
	}
	var text string
	for _, value := range parts {
		text += stringValue(mapValue(value)["text"])
	}
	return text
}

func validateJournal(raw []byte, id string) (*nativeJournal, error) {
	if !sessionfile.UUID(id) || len(raw) == 0 || len(raw) > maxJournalBytes || raw[len(raw)-1] != '\n' {
		return nil, fmt.Errorf("invalid or truncated Gemini native journal")
	}
	journal := &nativeJournal{id: id}
	indices := map[string]int{}
	for number, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
		row, err := decodeObject(line)
		if err != nil {
			return nil, err
		}
		if number == 0 {
			if row["sessionId"] != id || stringValue(row["projectHash"]) == "" || row["kind"] != "main" {
				return nil, fmt.Errorf("foreign Gemini journal header")
			}
			for key := range row {
				if key != "sessionId" && key != "projectHash" && key != "startTime" && key != "lastUpdated" && key != "kind" {
					return nil, fmt.Errorf("unsupported Gemini journal header")
				}
			}
			continue
		}
		if set := mapValue(row["$set"]); set != nil {
			if len(row) != 1 || len(set) != 1 {
				return nil, fmt.Errorf("unsupported Gemini metadata overwrite")
			}
			for key, value := range set {
				if key == "sessionId" && value == id {
					continue
				}
				if key == "lastUpdated" {
					if _, err := time.Parse(time.RFC3339Nano, stringValue(value)); err == nil {
						continue
					}
				}
				return nil, fmt.Errorf("unsupported Gemini metadata mutation")
			}
			continue
		}
		if patch := mapValue(row["$patch"]); patch != nil {
			if len(row) != 1 || len(patch) != 1 || patch["updates"] == nil {
				return nil, fmt.Errorf("unsupported Gemini history deletion, reorder or patch")
			}
			updates, ok := patch["updates"].([]any)
			if !ok || len(updates) == 0 {
				return nil, fmt.Errorf("invalid Gemini native patch")
			}
			seen := map[string]bool{}
			for _, value := range updates {
				update := mapValue(value)
				name := stringValue(update["id"])
				index, ok := indices[name]
				if !ok || seen[name] || len(update) != 2 || update["content"] == nil {
					return nil, fmt.Errorf("unsupported Gemini native message patch")
				}
				seen[name] = true
				old := journal.messages[index]
				next := object{}
				for key, value := range old {
					next[key] = value
				}
				next["content"] = update["content"]
				before, e := messageParts(old)
				after, f := messageParts(next)
				if e != nil || f != nil || (!same(before, after) && !(index == 0 && contextMessage(old) && contextMessage(next))) {
					return nil, fmt.Errorf("Gemini patch changed effective original business history")
				}
				journal.messages[index] = next
			}
			continue
		}
		name := stringValue(row["id"])
		if name == "" || len(name) > 128 || (row["type"] != "user" && row["type"] != "gemini") || row["content"] == nil {
			return nil, fmt.Errorf("unsupported Gemini native control or message")
		}
		for key := range row {
			switch key {
			case "id", "timestamp", "type", "content", "thoughts", "tokens", "model", "toolCalls":
			default:
				return nil, fmt.Errorf("unsupported Gemini native message field")
			}
		}
		if _, err := time.Parse(time.RFC3339Nano, stringValue(row["timestamp"])); err != nil {
			return nil, fmt.Errorf("invalid Gemini message timestamp")
		}
		if _, err := messageParts(row); err != nil {
			return nil, err
		}
		for _, value := range arrayValue(row["toolCalls"]) {
			call := mapValue(value)
			if call["status"] != "scheduled" && call["status"] != "success" {
				return nil, fmt.Errorf("Gemini native tool failed or has unknown status")
			}
			if call["error"] != nil {
				return nil, fmt.Errorf("Gemini native tool contains an error")
			}
		}
		if index, ok := indices[name]; ok {
			old := journal.messages[index]
			if index != len(journal.messages)-1 || row["type"] != "gemini" {
				return nil, fmt.Errorf("Gemini overwrote an earlier native message")
			}
			for _, key := range []string{"timestamp", "type", "content", "thoughts", "model"} {
				if !same(old[key], row[key]) {
					return nil, fmt.Errorf("Gemini overwrote native message content")
				}
			}
			before, after := arrayValue(old["toolCalls"]), arrayValue(row["toolCalls"])
			if len(after) == 0 || len(before) > len(after) || (len(before) != 0 && len(before) != len(after)) {
				return nil, fmt.Errorf("Gemini changed native call identity")
			}
			for i, value := range before {
				a, b := mapValue(value), mapValue(after[i])
				if a["status"] != "scheduled" || b["status"] != "success" || a["id"] != b["id"] || a["name"] != b["name"] || !same(a["args"], b["args"]) {
					return nil, fmt.Errorf("Gemini rewrote or repeated a completed native call")
				}
			}
			journal.messages[index] = row
		} else {
			indices[name] = len(journal.messages)
			journal.messages = append(journal.messages, row)
		}
	}
	if err := journal.validateHistory(); err != nil {
		return nil, err
	}
	return journal, nil
}

func (j *nativeJournal) validateHistory() error {
	if len(j.messages) < 3 || !contextMessage(j.messages[0]) {
		return fmt.Errorf("Gemini journal lacks its native context and business conversation")
	}
	seen := map[string]bool{}
	var pending []any
	business, complete := false, false
	for _, message := range j.messages[1:] {
		parts, err := messageParts(message)
		if err != nil {
			return err
		}
		if message["type"] == "user" {
			if pending != nil {
				if !same(parts, pending) {
					return fmt.Errorf("Gemini native tool result does not match its call")
				}
				pending = nil
				continue
			}
			if len(parts) != 1 || strings.TrimSpace(stringValue(mapValue(parts[0])["text"])) == "" || contextMessage(message) || (business && !complete) {
				return fmt.Errorf("Gemini native journal contains an extra user branch")
			}
			business = true
			complete = false
			continue
		}
		if !business || pending != nil || complete {
			return fmt.Errorf("Gemini native journal contains an extra assistant branch")
		}
		calls := arrayValue(message["toolCalls"])
		if len(calls) == 0 {
			for _, value := range parts {
				if mapValue(value)["text"] == nil {
					return fmt.Errorf("Gemini has unrecorded native tool calls")
				}
			}
			if strings.TrimSpace(messageText(message)) == "" {
				return fmt.Errorf("Gemini native journal has no final assistant text")
			}
			complete = true
			continue
		}
		if len(calls) != 1 {
			return fmt.Errorf("Gemini native report history contains parallel tools")
		}
		call := mapValue(calls[0])
		id, name := stringValue(call["id"]), stringValue(call["name"])
		if id == "" || seen[id] || (name != "mcp_report_render" && name != "activate_skill") || mapValue(call["args"]) == nil || call["status"] != "success" || call["error"] != nil {
			return fmt.Errorf("invalid Gemini durable native tool call")
		}
		seen[id] = true
		result, ok := call["result"].([]any)
		if !ok || len(result) != 1 {
			return fmt.Errorf("Gemini native call has no durable successful result")
		}
		response := mapValue(mapValue(result[0])["functionResponse"])
		body := mapValue(response["response"])
		if response["id"] != id || response["name"] != name || body == nil || body["error"] != nil || strings.TrimSpace(stringValue(body["output"])) == "" || strings.TrimSpace(stringValue(call["resultDisplay"])) == "" {
			return fmt.Errorf("Gemini durable native tool result failed")
		}
		if err := bindToolOutput(call, nil, false); err != nil {
			return err
		}
		pending = result
	}
	if !business || !complete || pending != nil {
		return fmt.Errorf("Gemini journal has no completed business turn")
	}
	return nil
}

func assignedJournal(directory, id string) (string, []byte, *nativeJournal, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", nil, nil, err
	}
	if len(entries) != 1 || entries[0].IsDir() || !strings.HasPrefix(entries[0].Name(), "session-") || filepath.Ext(entries[0].Name()) != ".jsonl" {
		return "", nil, nil, fmt.Errorf("Gemini history must contain exactly its assigned native journal")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", nil, nil, err
	}
	defer root.Close()
	info, err := root.Lstat(entries[0].Name())
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxJournalBytes {
		return "", nil, nil, fmt.Errorf("Gemini requires a bounded regular native journal")
	}
	f, err := root.OpenFile(entries[0].Name(), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return "", nil, nil, fmt.Errorf("Gemini journal changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxJournalBytes+1))
	if err != nil {
		return "", nil, nil, err
	}
	j, err := validateJournal(raw, id)
	return entries[0].Name(), raw, j, err
}

func verifyJournal(raw []byte, journal *nativeJournal, previous []byte, trace *turnTrace, prompt []byte, file *fileTurn) error {
	oldCount := 0
	if len(previous) > 0 {
		if !bytes.HasPrefix(raw, previous) {
			return fmt.Errorf("Gemini rewrote original native journal bytes")
		}
		old, err := validateJournal(previous, journal.id)
		if err != nil {
			return err
		}
		oldCount = len(old.messages)
		if len(journal.messages) <= oldCount {
			return fmt.Errorf("Gemini did not append its new native turn")
		}
		for i, prior := range old.messages {
			next := journal.messages[i]
			before, e := messageParts(prior)
			after, f := messageParts(next)
			if prior["id"] != next["id"] || prior["type"] != next["type"] || e != nil || f != nil || (!same(before, after) && !(i == 0 && contextMessage(prior) && contextMessage(next))) || !same(prior["toolCalls"], next["toolCalls"]) {
				return fmt.Errorf("Gemini changed effective original business history")
			}
		}
	} else {
		oldCount = 1
	}
	current := journal.messages[oldCount:]
	if len(current) != 2+2*len(trace.calls) || current[0]["type"] != "user" || messageText(current[0]) != string(prompt) || len(arrayValue(current[0]["content"])) != 1 {
		return fmt.Errorf("Gemini durable current turn does not match assigned input")
	}
	for i, expected := range trace.calls {
		message := current[1+2*i]
		calls := arrayValue(message["toolCalls"])
		if message["type"] != "gemini" || message["model"] != trace.model || len(calls) != 1 || messageText(message) != expected.text {
			return fmt.Errorf("missing Gemini current native call")
		}
		call := mapValue(calls[0])
		if call["id"] != expected.id || call["name"] != expected.name || !same(call["args"], expected.args) || call["resultDisplay"] != expected.output || !same(current[2+2*i]["content"], call["result"]) {
			return fmt.Errorf("Gemini stream and durable current tool proof disagree")
		}
		if err := bindToolOutput(call, file, true); err != nil {
			return err
		}
		if expected.name == "activate_skill" {
			if file == nil || len(file.skills) != 1 || !strings.Contains(expected.output, filepath.Dir(file.skills[0].Manifest)) {
				return fmt.Errorf("Gemini activated a skill outside its assigned private package")
			}
		}
	}
	last := current[len(current)-1]
	if last["type"] != "gemini" || last["model"] != trace.model || messageText(last) != trace.text || len(arrayValue(last["toolCalls"])) != 0 {
		return fmt.Errorf("Gemini stream and durable final text disagree")
	}
	return nil
}

// 0.70.0 renders display text and model text differently. Bind the exact
// native transformation so two matching durable copies cannot invent a
// different model-visible result than the observed stdout receipt.
func bindToolOutput(call object, file *fileTurn, current bool) error {
	result := arrayValue(call["result"])
	if len(result) != 1 {
		return fmt.Errorf("missing Gemini durable tool result")
	}
	response := mapValue(mapValue(result[0])["functionResponse"])
	body := mapValue(response["response"])
	output, display := stringValue(body["output"]), stringValue(call["resultDisplay"])
	if len(body) != 1 {
		return fmt.Errorf("unsupported Gemini native model tool output")
	}
	if call["name"] == "mcp_report_render" {
		expected := "<untrusted_context>\n" + strings.ReplaceAll(display, "</untrusted_context>", "&lt;/untrusted_context&gt;") + "\n</untrusted_context>"
		if output != expected {
			return fmt.Errorf("Gemini model tool output differs from its native display receipt")
		}
		return nil
	}
	name := stringValue(mapValue(call["args"])["name"])
	prefix := "Skill **" + name + "** activated. Resources loaded from `"
	if name == "" || !strings.HasPrefix(display, prefix) {
		return fmt.Errorf("invalid Gemini native Skill display")
	}
	directory, resources, ok := strings.Cut(strings.TrimPrefix(display, prefix), "`:\n\n")
	if !ok || !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !strings.HasPrefix(resources, "Showing up to 200 items (files + folders).\n\n"+directory+"/\n") {
		return fmt.Errorf("Gemini Skill resource origin is not its native assigned directory")
	}
	if current && (file == nil || len(file.skills) != 1 || name != file.skills[0].Name || directory != filepath.Dir(file.skills[0].Manifest)) {
		return fmt.Errorf("Gemini activated an unassigned current Skill resource origin")
	}
	start := "<activated_skill name=\"" + name + "\">\n  <instructions>\n    "
	end := "\n  </instructions>\n\n  <available_resources>\n    " + resources + "\n  </available_resources>\n</activated_skill>"
	if !strings.HasPrefix(output, start) || !strings.HasSuffix(output, end) || len(output) < len(start)+len(end) {
		return fmt.Errorf("Gemini Skill model output disagrees with native display resources")
	}
	if file != nil {
		instructions := output[len(start) : len(output)-len(end)]
		if len(file.skills) != 1 || name != file.skills[0].Name || instructions != file.skillBody {
			return fmt.Errorf("Gemini Skill instructions differ from the frozen original assigned manifest")
		}
	}
	return nil
}

func validatePinnedHistory(journal *nativeJournal, file *fileTurn) error {
	for _, message := range journal.messages {
		for _, value := range arrayValue(message["toolCalls"]) {
			call := mapValue(value)
			if call["name"] == "activate_skill" {
				if file == nil || len(file.skills) != 1 {
					return fmt.Errorf("Gemini original history contains an unassigned Skill activation")
				}
				if err := bindToolOutput(call, file, false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
