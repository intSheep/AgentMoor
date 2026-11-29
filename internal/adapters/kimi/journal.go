package kimi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

type typedProof struct {
	wireProof
	calls     []nativeCall
	skillPath string
}

func profileTools(file *fileTurn) []string {
	if file == nil {
		return []string{}
	}
	if len(file.skills) == 1 {
		return []string{"Skill", reportName}
	}
	return []string{reportName}
}

func typedProfile(o map[string]json.RawMessage, cwd string, file *fileTurn, bind bool) error {
	name, prompt := textProfile, textPrompt
	if file != nil {
		name, prompt = fileProfile, filePrompt
	}
	if err := onlyKeys(o, "type", "agentId", "modelAlias", "profileName", "thinkingEffort", "thinkingLevel", "systemPrompt", "environmentDisclosure", "renderGeneration", "agentsMdPaths", "activeToolNames", "disallowedTools", "subagents", "time"); err != nil {
		return err
	}
	for field, want := range map[string]string{"modelAlias": modelAlias, "profileName": name, "thinkingEffort": "off", "systemPrompt": prompt} {
		if _, ok := o[field]; bind || ok {
			if equalField(o, field, want) != nil {
				return fmt.Errorf("Kimi fixed profile %s changed", field)
			}
		}
	}
	if _, ok := o["thinkingLevel"]; ok && equalField(o, "thinkingLevel", "off") != nil {
		return fmt.Errorf("Kimi thinking policy changed")
	}
	for field, want := range map[string][]string{"activeToolNames": profileTools(file), "subagents": {}, "disallowedTools": {"select_tools"}, "agentsMdPaths": {}} {
		if v, ok := o[field]; bind || ok {
			if stringsEqual(v, want...) != nil {
				return fmt.Errorf("Kimi profile %s changed", field)
			}
		}
	}
	if v, ok := o["environmentDisclosure"]; bind || ok {
		if safeDisclosure(v, cwd) != nil {
			return fmt.Errorf("Kimi controller disclosure changed")
		}
	}
	if _, ok := o["renderGeneration"]; ok {
		if _, err := numberField(o, "renderGeneration"); err != nil {
			return err
		}
	}
	return nil
}

func nativeToolSet(raw json.RawMessage, file *fileTurn) error {
	tools, err := array(raw)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, want := range profileTools(file) {
		names[want] = false
	}
	if len(tools) != len(names) {
		return fmt.Errorf("Kimi model tool set changed")
	}
	for _, raw := range tools {
		o, err := object(raw)
		if err != nil || onlyKeys(o, "name", "description", "parameters") != nil {
			return fmt.Errorf("invalid Kimi model tool descriptor")
		}
		name, err := stringField(o, "name")
		seen, ok := names[name]
		if err != nil || !ok || seen {
			return fmt.Errorf("Kimi model gained an unapproved tool")
		}
		names[name] = true
		if _, err := object(o["parameters"]); err != nil {
			return err
		}
	}
	return nil
}

func xmlAttribute(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;").Replace(s)
}
func skillActivationText(file *fileTurn, manifest, prompt string) string {
	name := file.skills[0].Name
	return "Skill tool loaded instructions for this request. Follow them.\n\n<skill-loaded name=\"" + xmlAttribute(name) + "\" trigger=\"model-tool\" source=\"user\" dir=\"" + xmlAttribute(filepath.Dir(manifest)) + "\" args=\"" + xmlAttribute(prompt) + "\">\n" + file.skillBody + "\n\nARGUMENTS: " + strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(prompt) + "\n</skill-loaded>"
}

func inspectTypedSession(ctx context.Context, directory, id, cwd, model string, file *fileTurn) (typedProof, error) {
	raw, err := readSessionWire(ctx, directory, id, cwd)
	if err != nil {
		return typedProof{}, err
	}
	return inspectTypedWire(ctx, raw, cwd, model, file)
}

// Read the fixed native journal as an append-only state machine. Unknown
// control records, tool errors and incomplete old turns fail before execution.
func inspectTypedWire(ctx context.Context, raw []byte, cwd, model string, file *fileTurn) (typedProof, error) {
	proof := typedProof{wireProof: wireProof{Raw: raw, Turn: -1}}
	fail := func(message string) (typedProof, error) { return proof, fmt.Errorf("%s", message) }
	if len(raw) == 0 || len(raw) > maxWire || raw[len(raw)-1] != '\n' {
		return fail("incomplete or oversized Kimi journal")
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var metadata, binding, profile bool
	var activeStep string
	var step, block int64
	var text strings.Builder
	var userSeen, activation bool
	var renderCount, skillCount int
	var pending, stepCall int = -1, -1
	ids, promptIDs, uuids := map[string]bool{}, map[string]bool{}, map[string]bool{}
	count := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return proof, err
		}
		count++
		if count > 100000 {
			return fail("too many Kimi journal records")
		}
		o, err := object(scanner.Bytes())
		if err != nil {
			return proof, err
		}
		kind, err := stringField(o, "type")
		if err != nil || !metadata && kind != "metadata" {
			return fail("Kimi journal omitted protocol metadata")
		}
		if kind != "metadata" && equalField(o, "agentId", "main") != nil {
			return fail("Kimi journal references another agent")
		}
		switch kind {
		case "metadata":
			if metadata || count != 1 || onlyKeys(o, "type", "protocol_version", "created_at", "min_protocol_version") != nil || equalField(o, "protocol_version", "1.5") != nil || equalField(o, "min_protocol_version", "1.5") != nil {
				return fail("unsupported Kimi protocol")
			}
			metadata = true
		case "environment.set_binding":
			if binding || onlyKeys(o, "type", "agentId", "environmentId", "time", "cwd") != nil || equalField(o, "environmentId", "local") != nil {
				return fail("Kimi execution environment changed")
			}
			if _, ok := o["cwd"]; ok && equalField(o, "cwd", cwd) != nil {
				return fail("Kimi controller binding changed")
			}
			binding = true
		case "profile.bind":
			if profile || typedProfile(o, cwd, file, true) != nil {
				return fail("unsupported Kimi fixed profile")
			}
			profile = true
		case "config.update":
			if !profile || typedProfile(o, cwd, file, false) != nil {
				return fail("Kimi profile configuration changed")
			}
		case "tools.set_active_tools":
			if !profile || onlyKeys(o, "type", "agentId", "names", "time") != nil || stringsEqual(o["names"], profileTools(file)...) != nil {
				return fail("Kimi active tools changed")
			}
		case "changeNotifier.snapshot":
			if onlyKeys(o, "type", "agentId", "agentsMdHash", "agentsMdFiles", "skillsHash", "subagentNames", "modelPool", "workspacePrimaryByWorkspace", "workspaceAdditionalDirs", "time") != nil || stringsEqual(o["workspaceAdditionalDirs"]) != nil || !bytes.Equal(bytes.TrimSpace(o["modelPool"]), []byte("null")) {
				return fail("Kimi workspace or secondary model changed")
			}
			paths, err := object(o["workspacePrimaryByWorkspace"])
			if err != nil || len(paths) != 1 {
				return fail("invalid Kimi controller map")
			}
			for _, p := range paths {
				var path string
				if json.Unmarshal(p, &path) != nil || path != cwd {
					return fail("Kimi controller map changed")
				}
			}
			paths, err = object(o["agentsMdFiles"])
			if err != nil || len(paths) != 0 || !bytes.Equal(bytes.TrimSpace(o["agentsMdHash"]), []byte("null")) {
				return fail("Kimi loaded unassigned workspace instructions")
			}
			profileName := textProfile
			if file != nil {
				profileName = fileProfile
			}
			if stringsEqual(o["subagentNames"], "plan", "agent", "coder", "explore", profileName) != nil {
				return fail("Kimi discovered unassigned agent profiles")
			}
		case "mcp.tools_discovered":
			if file == nil || onlyKeys(o, "type", "agentId", "serverName", "hash", "tools", "enabledNames", "time") != nil || equalField(o, "serverName", "report") != nil || stringsEqual(o["enabledNames"], "render") != nil {
				return fail("Kimi discovered an unassigned MCP server")
			}
			values, err := array(o["tools"])
			if err != nil || len(values) != 1 {
				return fail("Kimi MCP tool set changed")
			}
			tool, err := object(values[0])
			if err != nil || onlyKeys(tool, "name", "description", "inputSchema", "annotations", "outputSchema") != nil || equalField(tool, "name", "render") != nil {
				return fail("Kimi MCP gained another tool")
			}
		case "turn.prompt":
			turn, err := numberField(o, "turnId")
			if !profile || !binding || onlyKeys(o, "type", "agentId", "input", "origin", "promptId", "turnId", "trigger", "time") != nil || err != nil || turn != proof.Turn+1 || equalField(o, "trigger", "normal") != nil || proof.Turn >= 0 && !proof.Complete {
				return fail("unsupported Kimi turn ordering")
			}
			input, err := textContent(o["input"])
			if err != nil {
				return proof, err
			}
			id, err := stringField(o, "promptId")
			if err != nil || id == "" || promptIDs[id] {
				return fail("duplicate Kimi prompt identity")
			}
			promptIDs[id] = true
			origin, err := object(o["origin"])
			if err != nil || onlyKeys(origin, "kind") != nil || equalField(origin, "kind", "user") != nil {
				return fail("unsupported Kimi prompt origin")
			}
			proof.Turn, proof.PromptID, proof.Input = turn, id, input
			proof.Text = ""
			proof.calls = nil
			proof.skillPath = ""
			proof.StepOK, proof.Ended, proof.Complete = false, false, false
			step, block = 0, 0
			activeStep = ""
			userSeen, activation = false, false
			renderCount, skillCount = 0, 0
			pending, stepCall = -1, -1
		case "context.append_message":
			if proof.Turn < 0 || proof.Ended || onlyKeys(o, "type", "agentId", "message", "time") != nil {
				return fail("Kimi context is outside its current turn")
			}
			m, err := object(o["message"])
			if err != nil || onlyKeys(m, "role", "content", "toolCalls", "id", "origin") != nil || equalField(m, "role", "user") != nil || stringsEqual(m["toolCalls"]) != nil {
				return fail("unsupported Kimi durable context")
			}
			content, err := textContent(m["content"])
			if err != nil {
				return proof, err
			}
			origin, err := object(m["origin"])
			if err != nil {
				return proof, err
			}
			originKind, err := stringField(origin, "kind")
			if err != nil {
				return proof, err
			}
			switch originKind {
			case "user":
				if userSeen || activeStep != "" || onlyKeys(origin, "kind") != nil || content != proof.Input || equalField(m, "id", proof.PromptID) != nil {
					return fail("Kimi business user differs from its prompt")
				}
				userSeen = true
			case "skill_activation":
				if file == nil || len(file.skills) != 1 || skillCount != 1 || pending >= 0 || activation || activeStep != "" || onlyKeys(origin, "kind", "activationId", "skillName", "skillArgs", "trigger", "skillPath", "skillSource") != nil || equalField(origin, "skillName", file.skills[0].Name) != nil || equalField(origin, "skillArgs", proof.Input) != nil || equalField(origin, "trigger", "model-tool") != nil || equalField(origin, "skillSource", "user") != nil {
					return fail("Kimi has an unmatched Skill activation")
				}
				id, err := stringField(origin, "activationId")
				if err != nil || id == "" || uuids[id] {
					return fail("invalid Kimi Skill activation ID")
				}
				uuids[id] = true
				path, err := stringField(origin, "skillPath")
				if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || !strings.HasSuffix(path, string(filepath.Separator)+filepath.Join(".kimi-code", "skills", file.skills[0].Name, "SKILL.md")) || content != skillActivationText(file, path, proof.Input) {
					return fail("Kimi Skill instructions differ from the original assigned pin")
				}
				proof.skillPath = path
				activation = true
			case "injection":
				if onlyKeys(origin, "kind", "variant", "disclosure") != nil {
					return fail("unsupported Kimi injection origin")
				}
				variant, err := stringField(origin, "variant")
				if err != nil {
					return proof, err
				}
				switch variant {
				case "permission_mode":
					if _, ok := origin["disclosure"]; ok {
						return fail("unsupported Kimi permission injection")
					}
				case "date_change":
					d, err := object(origin["disclosure"])
					if err != nil || onlyKeys(d, "kind", "renderGeneration", "localDate", "timeZone") != nil || equalField(d, "kind", "date") != nil {
						return fail("unsupported Kimi date disclosure")
					}
				case "loadable-tools":
					d, err := object(origin["disclosure"])
					if err != nil || onlyKeys(d, "kind", "revision", "added", "removed") != nil || equalField(d, "kind", "delta") != nil || stringsEqual(d["added"]) != nil {
						return fail("Kimi context added dynamic tools")
					}
				default:
					return fail("unsupported Kimi context injection")
				}
			default:
				return fail("unsupported Kimi context origin")
			}
		case "context.append_loop_event":
			if onlyKeys(o, "type", "agentId", "event", "time") != nil || !userSeen || proof.Ended || proof.Complete {
				return fail("Kimi loop is outside its current business turn")
			}
			event, err := object(o["event"])
			if err != nil {
				return proof, err
			}
			eventKind, err := stringField(event, "type")
			if err != nil {
				return proof, err
			}
			if eventKind != "tool.result" && equalField(event, "turnId", fmt.Sprint(proof.Turn)) != nil {
				return fail("Kimi loop references another turn")
			}
			switch eventKind {
			case "step.begin":
				n, err := numberField(event, "step")
				id, idErr := stringField(event, "uuid")
				if onlyKeys(event, "type", "uuid", "turnId", "step") != nil || activeStep != "" || pending >= 0 || proof.StepOK || err != nil || n != step+1 || n > 8 || idErr != nil || id == "" || uuids[id] {
					return fail("invalid Kimi model step ordering")
				}
				uuids[id] = true
				activeStep, step, block = id, n, 0
				text.Reset()
				stepCall = -1
			case "content.part":
				n, err := numberField(event, "step")
				b, bErr := numberField(event, "block")
				if onlyKeys(event, "type", "uuid", "turnId", "step", "stepUuid", "block", "part", "startedAt", "durationMs") != nil || activeStep == "" || equalField(event, "stepUuid", activeStep) != nil || err != nil || n != step || bErr != nil || b != block || stepCall >= 0 {
					return fail("Kimi content has an invalid step or block")
				}
				id, err := stringField(event, "uuid")
				if err != nil || id == "" || uuids[id] {
					return fail("invalid or duplicate Kimi content event identity")
				}
				uuids[id] = true
				part, err := textContent(append(append([]byte{'['}, event["part"]...), ']'))
				if err != nil {
					return proof, err
				}
				text.WriteString(part)
				block++
			case "tool.call":
				n, err := numberField(event, "step")
				if file == nil || activeStep == "" || pending >= 0 || stepCall >= 0 || text.Len() != 0 || onlyKeys(event, "type", "uuid", "turnId", "step", "stepUuid", "toolCallId", "name", "args", "argsRaw", "display") != nil || equalField(event, "stepUuid", activeStep) != nil || err != nil || n != step {
					return fail("invalid Kimi tool call step")
				}
				id, err := stringField(event, "toolCallId")
				uid, uErr := stringField(event, "uuid")
				name, nErr := stringField(event, "name")
				args, aErr := object(event["args"])
				argsRaw, rErr := stringField(event, "argsRaw")
				if err != nil || id == "" || ids[id] || uErr != nil || uid == "" || uuids[uid] || nErr != nil || aErr != nil || rErr != nil || !sameJSON(event["args"], []byte(argsRaw)) {
					return fail("invalid or duplicate Kimi tool identity/arguments")
				}
				if _, err := object([]byte(argsRaw)); err != nil {
					return proof, err
				}
				ids[id], uuids[uid] = true, true
				switch name {
				case reportName:
					if renderCount != 0 || len(file.skills) == 1 && !activation {
						return fail("Kimi report is duplicated or precedes its assigned Skill")
					}
					if _, ok := event["display"]; ok {
						return fail("unsupported Kimi report display")
					}
					renderCount++
				case "Skill":
					if len(file.skills) != 1 || skillCount != 0 || renderCount != 0 || onlyKeys(args, "skill", "args") != nil || equalField(args, "skill", file.skills[0].Name) != nil || equalField(args, "args", proof.Input) != nil {
						return fail("Kimi called an unassigned Skill or arguments")
					}
					display, err := object(event["display"])
					if err != nil || onlyKeys(display, "kind", "skill_name", "args") != nil || equalField(display, "kind", "skill_call") != nil || equalField(display, "skill_name", file.skills[0].Name) != nil || equalField(display, "args", proof.Input) != nil {
						return fail("invalid Kimi Skill call display")
					}
					skillCount++
				default:
					return fail("Kimi called an unapproved tool")
				}
				proof.calls = append(proof.calls, nativeCall{id: id, name: name, uuid: uid, args: event["args"], argsRaw: argsRaw})
				pending = len(proof.calls) - 1
				stepCall = pending
			case "tool.result":
				if pending < 0 || onlyKeys(event, "type", "parentUuid", "toolCallId", "result") != nil || equalField(event, "parentUuid", proof.calls[pending].uuid) != nil || equalField(event, "toolCallId", proof.calls[pending].id) != nil {
					return fail("unmatched or duplicate Kimi durable tool result")
				}
				result, err := object(event["result"])
				if err != nil || onlyKeys(result, "output", "durationMs", "isError") != nil {
					return fail("unsupported Kimi durable tool result")
				}
				if v, ok := result["isError"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("false")) {
					return fail("Kimi tool failed even though the terminal turn may succeed")
				}
				out, err := stringField(result, "output")
				if err != nil || out == "" {
					return fail("Kimi tool has no durable output")
				}
				if _, err := numberField(result, "durationMs"); err != nil {
					return proof, err
				}
				call := &proof.calls[pending]
				if call.name == "Skill" && out != "Skill \""+file.skills[0].Name+"\" loaded inline. Follow its instructions." {
					return fail("Kimi Skill tool output changed")
				}
				call.output, call.returned = out, true
				pending = -1
			case "step.end":
				n, err := numberField(event, "step")
				if activeStep == "" || pending >= 0 || onlyKeys(event, "type", "uuid", "turnId", "step", "finishReason", "usage", "llmFirstTokenLatencyMs", "llmStreamDurationMs", "llmRequestBuildMs", "llmServerFirstTokenMs", "llmServerDecodeMs", "llmClientConsumeMs", "llmClientBlockedMs", "messageId", "providerFinishReason", "rawFinishReason") != nil || equalField(event, "uuid", activeStep) != nil || err != nil || n != step {
					return fail("invalid Kimi model step ending")
				}
				if stepCall >= 0 {
					if equalField(event, "finishReason", "tool_use") != nil || equalField(event, "providerFinishReason", "tool_calls") != nil || equalField(event, "rawFinishReason", "tool_calls") != nil {
						return fail("Kimi tool step failed")
					}
				} else {
					if strings.TrimSpace(text.String()) == "" || equalField(event, "finishReason", "end_turn") != nil || equalField(event, "providerFinishReason", "completed") != nil || equalField(event, "rawFinishReason", "stop") != nil {
						return fail("Kimi final response was incomplete")
					}
					proof.Text = text.String()
					proof.StepOK = true
				}
				activeStep = ""
			default:
				return fail("unsupported Kimi nested control record")
			}
		case "turn.ended":
			n, err := numberField(o, "turnId")
			if onlyKeys(o, "type", "agentId", "turnId", "reason", "durationMs", "replyModel", "modelSteps", "continuation", "time") != nil || err != nil || n != proof.Turn || !proof.StepOK || !userSeen || activeStep != "" || pending >= 0 || proof.Ended || equalField(o, "reason", "completed") != nil || equalField(o, "continuation", "none") != nil {
				return fail("Kimi turn did not complete successfully")
			}
			if file != nil && (renderCount != 1 || len(file.skills) == 1 && (!activation || skillCount != 1)) {
				return fail("Kimi current turn omitted its approved report/Skill execution")
			}
			reply, err := object(o["replyModel"])
			if err != nil || onlyKeys(reply, "provider", "model") != nil || equalField(reply, "provider", "openai") != nil || equalField(reply, "model", model) != nil {
				return fail("Kimi reply model changed")
			}
			modelSteps, err := array(o["modelSteps"])
			if err != nil || len(modelSteps) != int(step) {
				return fail("Kimi model step ledger is incomplete")
			}
			for i, raw := range modelSteps {
				s, err := object(raw)
				if err != nil || onlyKeys(s, "model", "provider", "isKfc", "step", "role") != nil || equalField(s, "model", model) != nil || equalField(s, "provider", "openai") != nil || equalField(s, "role", "step") != nil || !bytes.Equal(bytes.TrimSpace(s["isKfc"]), []byte("false")) {
					return fail("Kimi model step used another provider or model")
				}
				n, err := numberField(s, "step")
				if err != nil || n != int64(i+1) {
					return fail("Kimi model step ledger ordering changed")
				}
			}
			proof.Ended = true
		case "prompt.completed":
			if onlyKeys(o, "type", "agentId", "promptId", "finishedAt", "reason", "time") != nil || !proof.Ended || proof.Complete || equalField(o, "promptId", proof.PromptID) != nil || equalField(o, "reason", "completed") != nil {
				return fail("Kimi prompt did not finish")
			}
			proof.Complete = true
		case "plugin.session_start":
			if onlyKeys(o, "type", "agentId", "content", "time") != nil || !bytes.Equal(bytes.TrimSpace(o["content"]), []byte("null")) {
				return fail("Kimi plugin content is unsupported")
			}
		case "llm.tools_snapshot":
			if onlyKeys(o, "type", "agentId", "hash", "tools", "time") != nil || nativeToolSet(o["tools"], file) != nil {
				return fail("Kimi model tool snapshot changed")
			}
		case "tool_select.tools_changed":
			if onlyKeys(o, "type", "agentId", "added", "removed", "time") != nil || stringsEqual(o["added"]) != nil {
				return fail("Kimi added dynamic tools")
			}
		case "permission.set_mode":
			if onlyKeys(o, "type", "agentId", "mode", "time") != nil || equalField(o, "mode", "auto") != nil {
				return fail("unsupported Kimi permission mode")
			}
		case "tool_select.initialized":
			if onlyKeys(o, "type", "agentId", "tools", "time") != nil {
				return fail("unsupported Kimi tool catalogue record")
			}
		case "usage.record":
			if onlyKeys(o, "type", "agentId", "model", "usage", "usageScope", "time") != nil || equalField(o, "model", modelAlias) != nil || equalField(o, "usageScope", "turn") != nil {
				return fail("unsupported Kimi usage record")
			}
		case "token_counting.turn_recorded":
			n, err := numberField(o, "turnId")
			if onlyKeys(o, "type", "agentId", "turnId", "length", "tokens", "time") != nil || err != nil || n != proof.Turn {
				return fail("unsupported Kimi token accounting record")
			}
		default:
			return fail("unsupported Kimi durable control record " + kind)
		}
	}
	if scanner.Err() != nil || !metadata || !binding || !profile || activeStep != "" || pending >= 0 || !proof.StepOK || !proof.Ended || !proof.Complete {
		return fail("incomplete Kimi durable turn")
	}
	return proof, nil
}

func verifyTypedTurn(after, before typedProof, trace turnTrace, prompt string, continuation bool, file *fileTurn) error {
	if after.Input != prompt || after.Text != trace.text || (!continuation && after.Turn != 0) || (continuation && (after.Turn != before.Turn+1 || after.PromptID == before.PromptID || len(after.Raw) <= len(before.Raw) || !bytes.HasPrefix(after.Raw, before.Raw))) {
		return fmt.Errorf("Kimi did not append the exact assigned complete turn")
	}
	if len(after.calls) != len(trace.calls) {
		return fmt.Errorf("Kimi print/durable tool counts differ")
	}
	for i, call := range after.calls {
		other := trace.calls[i]
		if call.id != other.id || call.name != other.name || !call.returned || !other.returned || !sameJSON(call.args, other.args) || call.output != other.output {
			return fmt.Errorf("Kimi print/durable tool proof differs")
		}
	}
	if file != nil && len(file.skills) == 1 && after.skillPath != file.skills[0].Manifest {
		return fmt.Errorf("Kimi current Skill activation used another private path")
	}
	return nil
}
