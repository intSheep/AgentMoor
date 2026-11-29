package kimi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	textProfile = "agentmoor-text"
	modelAlias  = "agentmoor"
	textPrompt  = "You are a text-only assistant. Reply directly without tools."
	textAgent   = "---\nname: agentmoor-text\ndescription: AgentMoor text-only turn\ntools: []\ndisallowedTools: [select_tools]\nsubagents: []\n---\n" + textPrompt + "\n"
	maxWire     = 8 << 20
)

type wireProof struct {
	Raw      []byte
	Turn     int64
	PromptID string
	Input    string
	Text     string
	StepOK   bool
	Ended    bool
	Complete bool
}

func onlyKeys(o map[string]json.RawMessage, names ...string) error {
	for key := range o {
		known := false
		for _, name := range names {
			known = known || key == name
		}
		if !known {
			return fmt.Errorf("unsupported Kimi field %q", key)
		}
	}
	return nil
}

func equalField(o map[string]json.RawMessage, name, want string) error {
	got, err := stringField(o, name)
	if err != nil || got != want {
		return fmt.Errorf("unsupported Kimi %s", name)
	}
	return nil
}

func numberField(o map[string]json.RawMessage, name string) (int64, error) {
	var n int64
	raw, ok := o[name]
	if !ok || json.Unmarshal(raw, &n) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || n < 0 {
		return 0, fmt.Errorf("invalid Kimi %s", name)
	}
	return n, nil
}

func array(raw json.RawMessage) ([]json.RawMessage, error) {
	var values []json.RawMessage
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &values) != nil {
		return nil, fmt.Errorf("expected explicit Kimi array")
	}
	return values, nil
}

func stringsEqual(raw json.RawMessage, want ...string) error {
	values, err := array(raw)
	if err != nil || len(values) != len(want) {
		return fmt.Errorf("unsupported Kimi tool or delegation policy")
	}
	for i, value := range values {
		var got string
		if json.Unmarshal(value, &got) != nil || got != want[i] {
			return fmt.Errorf("unsupported Kimi tool or delegation policy")
		}
	}
	return nil
}

func textContent(raw json.RawMessage) (string, error) {
	parts, err := array(raw)
	if err != nil {
		return "", err
	}
	var all strings.Builder
	for _, part := range parts {
		p, err := object(part)
		if err != nil || onlyKeys(p, "type", "text", "meta") != nil || equalField(p, "type", "text") != nil {
			return "", fmt.Errorf("non-text Kimi context is not supported")
		}
		text, err := stringField(p, "text")
		if err != nil {
			return "", err
		}
		if raw, ok := p["meta"]; ok {
			meta, err := object(raw)
			if err != nil || onlyKeys(meta, "kind", "added", "removed") != nil || equalField(meta, "kind", "tool_lifecycle") != nil || stringsEqual(meta["added"]) != nil {
				return "", fmt.Errorf("unsupported Kimi content metadata")
			}
		}
		all.WriteString(text)
	}
	return all.String(), nil
}

func safeDisclosure(raw json.RawMessage, cwd string) error {
	o, err := object(raw)
	if err != nil || onlyKeys(o, "cwd") != nil || equalField(o, "cwd", cwd) != nil {
		return fmt.Errorf("unsupported Kimi workspace disclosure")
	}
	return nil
}

func safeProfile(o map[string]json.RawMessage, cwd string, bind bool) error {
	if bind {
		if onlyKeys(o, "type", "agentId", "modelAlias", "profileName", "thinkingEffort", "systemPrompt", "environmentDisclosure", "renderGeneration", "agentsMdPaths", "activeToolNames", "disallowedTools", "subagents", "time") != nil ||
			equalField(o, "profileName", textProfile) != nil || equalField(o, "modelAlias", modelAlias) != nil || equalField(o, "systemPrompt", textPrompt) != nil || equalField(o, "thinkingEffort", "off") != nil ||
			stringsEqual(o["activeToolNames"]) != nil || stringsEqual(o["subagents"]) != nil || stringsEqual(o["disallowedTools"], "select_tools") != nil || safeDisclosure(o["environmentDisclosure"], cwd) != nil {
			return fmt.Errorf("Kimi session is not bound to the supported text-only profile")
		}
	} else if err := onlyKeys(o, "type", "agentId", "modelAlias", "profileName", "thinkingEffort", "thinkingLevel", "systemPrompt", "environmentDisclosure", "renderGeneration", "agentsMdPaths", "disallowedTools", "time"); err != nil {
		return err
	}
	for key, want := range map[string]string{"profileName": textProfile, "modelAlias": modelAlias, "systemPrompt": textPrompt, "thinkingEffort": "off", "thinkingLevel": "off"} {
		if _, ok := o[key]; ok && equalField(o, key, want) != nil {
			return fmt.Errorf("Kimi profile configuration changed")
		}
	}
	if value, ok := o["disallowedTools"]; ok && stringsEqual(value, "select_tools") != nil {
		return fmt.Errorf("Kimi tool policy changed")
	}
	if value, ok := o["environmentDisclosure"]; ok && safeDisclosure(value, cwd) != nil {
		return fmt.Errorf("Kimi workspace configuration changed")
	}
	if _, ok := o["renderGeneration"]; ok {
		if _, err := numberField(o, "renderGeneration"); err != nil {
			return err
		}
	}
	if value, ok := o["agentsMdPaths"]; ok {
		paths, err := array(value)
		if err != nil {
			return err
		}
		for _, value := range paths {
			var name string
			if json.Unmarshal(value, &name) != nil || !filepath.IsAbs(name) {
				return fmt.Errorf("invalid Kimi instruction path")
			}
			rel, err := filepath.Rel(cwd, name)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("Kimi instruction path is outside its workspace")
			}
		}
	}
	return nil
}

func safeState(root *os.Root, id, cwd string) error {
	raw, err := readFile(root, "state.json", 64<<10)
	if err != nil {
		return err
	}
	o, err := object(raw)
	if err != nil || onlyKeys(o, "id", "version", "cwd", "archived", "agents", "custom", "lastTurnReason", "createdAt", "updatedAt", "isCustomTitle", "title", "lastPrompt") != nil || equalField(o, "id", id) != nil || equalField(o, "cwd", cwd) != nil {
		return fmt.Errorf("unsupported Kimi session state")
	}
	// Kimi 2.8.1 SessionMeta makes this summary optional. Its outcome mirror
	// updates it asynchronously and can reconstruct it from durable turn events.
	// An absent summary never replaces the complete wire proof checked below.
	if _, ok := o["lastTurnReason"]; ok && equalField(o, "lastTurnReason", "completed") != nil {
		return fmt.Errorf("unsupported Kimi session outcome summary")
	}
	version, err := numberField(o, "version")
	if err != nil || version != 2 || !bytes.Equal(bytes.TrimSpace(o["archived"]), []byte("false")) {
		return fmt.Errorf("unsupported Kimi session state version or archive status")
	}
	custom, err := object(o["custom"])
	if err != nil || len(custom) != 0 {
		return fmt.Errorf("Kimi custom session state is not supported")
	}
	agents, err := object(o["agents"])
	if err != nil || len(agents) != 1 {
		return fmt.Errorf("Kimi text sessions require only the main agent")
	}
	main, err := object(agents["main"])
	if err != nil || onlyKeys(main, "homedir", "type") != nil || equalField(main, "type", "main") != nil {
		return fmt.Errorf("unsupported Kimi main agent")
	}
	home, err := stringField(main, "homedir")
	if err != nil || !filepath.IsAbs(home) {
		return fmt.Errorf("invalid original Kimi agent home")
	}
	// Kimi rebuilds the effective agent directory from the new Session root;
	// never follow this original absolute metadata path ourselves.
	return nil
}

func readSessionWire(ctx context.Context, directory, id, cwd string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	count := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > 32 {
			return fmt.Errorf("Kimi text session has too many files")
		}
		if entry.IsDir() {
			if name == "." || name == "agents" || name == "agents/main" || name == "logs" || name == "notify" {
				return nil
			}
		} else if entry.Type().IsRegular() && (name == "state.json" || name == "agents/main/wire.jsonl" || name == "notify/state.json" || name == "logs/kimi-code.log") {
			return nil
		}
		return fmt.Errorf("unsupported file in Kimi text session")
	})
	if err != nil {
		return nil, err
	}
	if err := safeState(root, id, cwd); err != nil {
		return nil, err
	}
	if _, err := root.Lstat("notify/state.json"); err == nil {
		raw, err := readFile(root, "notify/state.json", 4096)
		if err != nil {
			return nil, err
		}
		notify, err := object(raw)
		if err != nil || onlyKeys(notify, "enabled") != nil || !bytes.Equal(bytes.TrimSpace(notify["enabled"]), []byte("false")) {
			return nil, fmt.Errorf("Kimi notifications are unsupported for text sessions")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return readFile(root, "agents/main/wire.jsonl", maxWire)
}

func inspectTextSession(ctx context.Context, directory, id, cwd string) (wireProof, error) {
	raw, err := readSessionWire(ctx, directory, id, cwd)
	if err != nil {
		return wireProof{}, err
	}
	proof, err := inspectWire(ctx, raw, cwd)
	proof.Raw = raw
	return proof, err
}

func inspectWire(ctx context.Context, raw []byte, cwd string) (wireProof, error) {
	proof := wireProof{Turn: -1}
	if len(raw) == 0 || len(raw) > maxWire || raw[len(raw)-1] != '\n' {
		return proof, fmt.Errorf("incomplete or oversized Kimi wire")
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var metadata, binding, profile bool
	var stepID string
	var stepNumber, block int64
	var stepText strings.Builder
	count := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return proof, err
		}
		count++
		if count > 100000 {
			return proof, fmt.Errorf("Kimi wire has too many records")
		}
		o, err := object(scanner.Bytes())
		if err != nil {
			return proof, err
		}
		kind, err := stringField(o, "type")
		if err != nil || (!metadata && kind != "metadata") {
			return proof, fmt.Errorf("Kimi wire omitted its protocol metadata")
		}
		if kind != "metadata" && equalField(o, "agentId", "main") != nil {
			return proof, fmt.Errorf("Kimi wire refers to another agent")
		}
		switch kind {
		case "metadata":
			if metadata || onlyKeys(o, "type", "protocol_version", "created_at", "min_protocol_version") != nil || equalField(o, "protocol_version", "1.5") != nil || equalField(o, "min_protocol_version", "1.5") != nil {
				return proof, fmt.Errorf("unsupported Kimi wire protocol")
			}
			metadata = true
		case "environment.set_binding":
			if binding || onlyKeys(o, "type", "agentId", "environmentId", "time", "cwd") != nil || equalField(o, "agentId", "main") != nil || equalField(o, "environmentId", "local") != nil {
				return proof, fmt.Errorf("unsupported Kimi execution environment")
			}
			if _, ok := o["cwd"]; ok && equalField(o, "cwd", cwd) != nil {
				return proof, fmt.Errorf("Kimi execution environment has another workspace")
			}
			binding = true
		case "profile.bind":
			if profile || equalField(o, "agentId", "main") != nil || safeProfile(o, cwd, true) != nil {
				return proof, fmt.Errorf("unsupported Kimi text profile")
			}
			profile = true
		case "config.update":
			if !profile || equalField(o, "agentId", "main") != nil || safeProfile(o, cwd, false) != nil {
				return proof, fmt.Errorf("Kimi text profile configuration changed")
			}
		case "tools.set_active_tools":
			if !profile || onlyKeys(o, "type", "agentId", "names", "time") != nil || equalField(o, "agentId", "main") != nil || stringsEqual(o["names"]) != nil {
				return proof, fmt.Errorf("Kimi active tools changed")
			}
		case "changeNotifier.snapshot":
			if stringsEqual(o["workspaceAdditionalDirs"]) != nil {
				return proof, fmt.Errorf("Kimi session has additional workspaces")
			}
			if value, ok := o["modelPool"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return proof, fmt.Errorf("Kimi secondary models are unsupported")
			}
			if value, ok := o["workspacePrimaryByWorkspace"]; ok {
				paths, err := object(value)
				if err != nil || len(paths) != 1 {
					return proof, fmt.Errorf("unsupported Kimi workspace map")
				}
				for _, value := range paths {
					var path string
					if json.Unmarshal(value, &path) != nil || path != cwd {
						return proof, fmt.Errorf("Kimi workspace map differs from allocation")
					}
				}
			}
		case "context.append_message":
			if onlyKeys(o, "type", "agentId", "message", "time") != nil {
				return proof, fmt.Errorf("unsupported Kimi context record")
			}
			message, err := object(o["message"])
			if err != nil || onlyKeys(message, "role", "content", "toolCalls", "id", "origin") != nil || stringsEqual(message["toolCalls"]) != nil {
				return proof, fmt.Errorf("unsupported Kimi context message")
			}
			role, err := stringField(message, "role")
			if err != nil || (role != "user" && role != "assistant") {
				return proof, fmt.Errorf("Kimi non-text message role is unsupported")
			}
			if _, err := textContent(message["content"]); err != nil {
				return proof, err
			}
		case "turn.prompt":
			turn, err := numberField(o, "turnId")
			if onlyKeys(o, "type", "agentId", "input", "origin", "promptId", "turnId", "trigger", "time") != nil || !profile || !binding || err != nil || turn != proof.Turn+1 || equalField(o, "trigger", "normal") != nil {
				return proof, fmt.Errorf("unsupported Kimi turn ordering")
			}
			if proof.Turn >= 0 && !proof.Complete {
				return proof, fmt.Errorf("Kimi previous turn was incomplete")
			}
			input, err := textContent(o["input"])
			if err != nil {
				return proof, err
			}
			promptID, err := stringField(o, "promptId")
			if err != nil || promptID == "" {
				return proof, fmt.Errorf("Kimi prompt has no identity")
			}
			proof.Turn, proof.PromptID, proof.Input = turn, promptID, input
			proof.Text = ""
			proof.StepOK, proof.Ended, proof.Complete = false, false, false
			stepNumber = 0
		case "context.append_loop_event":
			event, err := object(o["event"])
			if err != nil || onlyKeys(o, "type", "agentId", "event", "time") != nil {
				return proof, fmt.Errorf("unsupported Kimi loop record")
			}
			typeName, err := stringField(event, "type")
			turn, turnErr := stringField(event, "turnId")
			if err != nil || turnErr != nil || turn != fmt.Sprint(proof.Turn) || proof.Turn < 0 || proof.Ended || proof.Complete {
				return proof, fmt.Errorf("Kimi step refers to another turn")
			}
			switch typeName {
			case "step.begin":
				number, err := numberField(event, "step")
				id, idErr := stringField(event, "uuid")
				if onlyKeys(event, "type", "uuid", "turnId", "step") != nil || stepID != "" || proof.StepOK || err != nil || number != 1 || stepNumber != 0 || idErr != nil || id == "" {
					return proof, fmt.Errorf("unsupported Kimi step beginning")
				}
				stepID, stepNumber, block = id, number, 0
				stepText.Reset()
				proof.StepOK = false
			case "content.part":
				number, err := numberField(event, "step")
				index, indexErr := numberField(event, "block")
				if onlyKeys(event, "type", "uuid", "turnId", "step", "stepUuid", "block", "part", "startedAt", "durationMs") != nil || stepID == "" || equalField(event, "stepUuid", stepID) != nil || err != nil || number != stepNumber || indexErr != nil || index != block {
					return proof, fmt.Errorf("Kimi content refers to another step or block")
				}
				text, err := textContent(append(append([]byte{'['}, event["part"]...), ']'))
				if err != nil {
					return proof, err
				}
				// Fixed 2.8.1 journals each complete assistant content part here,
				// after streaming. Rebuild the same message as its native reducer;
				// print-stream deltas are never evidence of durable output.
				stepText.WriteString(text)
				block++
			case "step.end":
				number, err := numberField(event, "step")
				if onlyKeys(event, "type", "uuid", "turnId", "step", "finishReason", "usage", "llmFirstTokenLatencyMs", "llmStreamDurationMs", "llmRequestBuildMs", "llmServerFirstTokenMs", "llmServerDecodeMs", "llmClientConsumeMs", "llmClientBlockedMs", "messageId", "providerFinishReason", "rawFinishReason") != nil || stepID == "" || equalField(event, "uuid", stepID) != nil || err != nil || number != stepNumber || strings.TrimSpace(stepText.String()) == "" || equalField(event, "finishReason", "end_turn") != nil || equalField(event, "providerFinishReason", "completed") != nil || equalField(event, "rawFinishReason", "stop") != nil {
					return proof, fmt.Errorf("Kimi did not finish a complete model response")
				}
				proof.Text = stepText.String()
				proof.StepOK = true
				stepID = ""
			default:
				return proof, fmt.Errorf("unsupported Kimi nested execution event")
			}
		case "turn.ended":
			turn, err := numberField(o, "turnId")
			if err != nil || turn != proof.Turn || !proof.StepOK || stepID != "" || proof.Ended || proof.Complete || equalField(o, "reason", "completed") != nil || equalField(o, "continuation", "none") != nil {
				return proof, fmt.Errorf("Kimi turn did not finish successfully")
			}
			proof.Ended = true
		case "prompt.completed":
			if !proof.Ended || proof.Complete || equalField(o, "promptId", proof.PromptID) != nil || equalField(o, "reason", "completed") != nil {
				return proof, fmt.Errorf("Kimi prompt did not finish successfully")
			}
			proof.Complete = true
		case "plugin.session_start":
			if !bytes.Equal(bytes.TrimSpace(o["content"]), []byte("null")) {
				return proof, fmt.Errorf("Kimi plugin content is unsupported")
			}
		case "llm.tools_snapshot":
			if stringsEqual(o["tools"]) != nil {
				return proof, fmt.Errorf("Kimi model was given executable tools")
			}
		case "tool_select.tools_changed":
			values, err := array(o["added"])
			if err != nil || len(values) != 0 {
				return proof, fmt.Errorf("Kimi dynamic tools were added")
			}
		case "permission.set_mode":
			if onlyKeys(o, "type", "agentId", "mode", "time") != nil || equalField(o, "agentId", "main") != nil || equalField(o, "mode", "auto") != nil {
				return proof, fmt.Errorf("unsupported Kimi permission mode")
			}
		case "tool_select.initialized", "usage.record", "token_counting.turn_recorded":
			// These fixed-version records contain modes, catalogue descriptions or
			// accounting, not callbacks. The executing profile is checked above.
		default:
			return proof, fmt.Errorf("unsupported Kimi durable event %q", kind)
		}
	}
	if scanner.Err() != nil || !metadata || !binding || !profile || stepID != "" || !proof.StepOK || !proof.Ended || !proof.Complete || strings.TrimSpace(proof.Text) == "" {
		return proof, fmt.Errorf("Kimi text history is incomplete")
	}
	return proof, nil
}
