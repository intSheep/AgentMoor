package copilot

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type resultTrace struct {
	text, message, interaction string
	calls                      []nativeCall
	core                       []eventRecord
	eventIDs                   map[string]bool
}

func parseResult(raw []byte, id, model, prompt string, file *fileTurn) (resultTrace, error) {
	var trace resultTrace
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	started, finished, idle := false, false, false
	pending := -1
	ids := map[string]bool{}
	trace.eventIDs = ids
	var catalogue map[string]json.RawMessage
	for scanner.Scan() {
		if err := uniqueJSON(scanner.Bytes()); err != nil {
			return trace, err
		}
		if finished {
			return trace, fmt.Errorf("Copilot emitted data after its final result")
		}
		o, err := object(scanner.Bytes())
		if err != nil {
			return trace, err
		}
		kind, err := stringField(o, "type")
		if err != nil {
			return trace, err
		}
		if kind == "result" {
			if err := loadedSkillCatalogue(catalogue, file, true); err != nil {
				return trace, err
			}
			if !started || !idle || pending >= 0 || trace.text == "" || onlyKeys(o, "type", "timestamp", "sessionId", "exitCode", "usage") != nil || equalField(o, "sessionId", id) != nil || !intField(o, "exitCode", 0) {
				return trace, fmt.Errorf("Copilot returned no successful native result")
			}
			finished = true
			continue
		}
		e, err := decodeEvent(scanner.Bytes())
		if err != nil {
			return trace, err
		}
		if ids[e.id] {
			return trace, fmt.Errorf("duplicate Copilot print event ID")
		}
		ids[e.id] = true
		d := e.data
		if !started {
			if kind != "session.start" && kind != "session.resume" || profileHeader(d, id, model, kind == "session.start") != nil {
				return trace, fmt.Errorf("Copilot started another session/model")
			}
			started = true
			continue
		}
		switch kind {
		case "user.message":
			if err := loadedSkillCatalogue(catalogue, file, true); err != nil {
				return trace, err
			}
			if trace.message != "" || equalField(d, "content", prompt) != nil {
				return trace, fmt.Errorf("Copilot print omitted its exact current business question")
			}
			trace.message, err = stringField(d, "messageId")
			if err != nil || trace.message == "" {
				return trace, fmt.Errorf("Copilot current print message has no identity")
			}
			trace.interaction, err = stringField(d, "interactionId")
			if err != nil || trace.interaction == "" {
				return trace, err
			}
			trace.core = append(trace.core, e)
		case "assistant.message":
			if trace.message == "" || pending >= 0 || equalField(d, "originatingMessageId", trace.message) != nil || equalField(d, "interactionId", trace.interaction) != nil || !exactModel(d, model) || !boolField(d, "rte", false) {
				return trace, fmt.Errorf("Copilot print assistant references another turn")
			}
			values, err := array(d["toolRequests"])
			if err != nil || len(values) > 1 {
				return trace, fmt.Errorf("unsupported Copilot print tool batch")
			}
			content, err := stringField(d, "content")
			if err != nil {
				return trace, err
			}
			if len(values) == 0 {
				if strings.TrimSpace(content) == "" || trace.text != "" {
					return trace, fmt.Errorf("Copilot print did not return one final answer")
				}
				trace.text = content
			} else {
				if file == nil || content != "" || trace.text != "" {
					return trace, fmt.Errorf("Copilot printed an unapproved tool response")
				}
				c, err := object(values[0])
				if err != nil {
					return trace, err
				}
				callID, err := stringField(c, "toolCallId")
				name, nErr := stringField(c, "name")
				if err != nil || callID == "" || nErr != nil || name != reportName && (name != "skill" || len(file.skills) != 1) {
					return trace, fmt.Errorf("Copilot print called an unapproved tool")
				}
				for _, old := range trace.calls {
					if old.id == callID {
						return trace, fmt.Errorf("duplicate Copilot printed tool ID")
					}
				}
				trace.calls = append(trace.calls, nativeCall{id: callID, name: name, args: c["arguments"]})
				pending = len(trace.calls) - 1
			}
			trace.core = append(trace.core, e)
		case "tool.execution_start":
			if pending < 0 || equalField(d, "toolCallId", trace.calls[pending].id) != nil || equalField(d, "toolName", trace.calls[pending].name) != nil || !sameJSON(d["arguments"], trace.calls[pending].args) {
				return trace, fmt.Errorf("unmatched Copilot print tool start")
			}
			trace.calls[pending].start = e.id
			trace.core = append(trace.core, e)
		case "tool.execution_complete":
			if pending < 0 || trace.calls[pending].start == "" || equalField(d, "toolCallId", trace.calls[pending].id) != nil || !boolField(d, "success", true) {
				return trace, fmt.Errorf("Copilot tool failed before its terminal success")
			}
			if _, ok := d["error"]; ok {
				return trace, fmt.Errorf("Copilot printed a tool error")
			}
			result, err := printedToolResult(d["result"], trace.calls[pending].name == reportName)
			if err != nil {
				return trace, err
			}
			trace.calls[pending].returned = true
			trace.calls[pending].output = result
			pending = -1
			trace.core = append(trace.core, e)
		case "assistant.turn_start", "assistant.turn_end":
			trace.core = append(trace.core, e)
		case "instruction.update":
			if equalField(d, "authority", "runtime") != nil || equalField(d, "name", "sandbox-guidance") != nil {
				return trace, fmt.Errorf("Copilot printed unsupported instruction authority")
			}
		case "session.usage_checkpoint":
		case "assistant.idle":
			if trace.text == "" || pending >= 0 || len(d) != 0 {
				return trace, fmt.Errorf("Copilot became idle before completing its answer")
			}
			idle = true
		case "session.mcp_server_status_changed":
			if file == nil || equalField(d, "serverName", "report") != nil {
				return trace, fmt.Errorf("Copilot started an unassigned MCP server")
			}
			status, err := stringField(d, "status")
			if err != nil || (status != "pending" && status != "connecting" && status != "connected") {
				return trace, fmt.Errorf("Copilot approved MCP startup failed")
			}
		case "session.mcp_server_tools_loaded":
			if file == nil || equalField(d, "serverName", "report") != nil || !intField(d, "toolCount", 1) {
				return trace, fmt.Errorf("Copilot MCP tool pool changed")
			}
		case "session.skills_loaded":
			if err := loadedSkillCatalogue(d, file, false); err != nil {
				return trace, err
			}
			catalogue = d
		case "session.custom_agents_updated":
			if stringsEqual(d["agents"]) != nil || stringsEqual(d["warnings"]) != nil || stringsEqual(d["errors"]) != nil {
				return trace, fmt.Errorf("Copilot loaded unassigned agents")
			}
		case "session.mcp_servers_loaded":
			if err := loadedServers(d, file); err != nil {
				return trace, err
			}
		case "session.tools_updated":
			if !exactModel(d, model) {
				return trace, fmt.Errorf("Copilot tool model changed")
			}
		case "session.info":
			if equalField(d, "infoType", "configuration") != nil {
				return trace, fmt.Errorf("unsupported Copilot native information outcome")
			}
		case "model.call_start":
			if err := loadedSkillCatalogue(catalogue, file, true); err != nil {
				return trace, err
			}
			if !exactModel(d, model) {
				return trace, fmt.Errorf("Copilot called another model")
			}
		case "model.call_finished":
			if equalField(d, "outcome", "success") != nil || !boolField(d, "containsBuiltInFileEditRequest", false) {
				return trace, fmt.Errorf("Copilot model call failed or edited files")
			}
		case "model.call_final_result":
			if !exactModel(d, model) || !boolField(d, "isByok", true) || equalField(d, "result", "success") != nil {
				return trace, fmt.Errorf("Copilot left the fixed BYOK model profile")
			}
		case "assistant.message_start", "assistant.message_delta", "assistant.tool_call_delta", "prompt_cache_prefix_change":
		default:
			return trace, fmt.Errorf("unsupported Copilot print event %s", kind)
		}
	}
	if scanner.Err() != nil || !finished {
		return trace, fmt.Errorf("incomplete Copilot print stream")
	}
	return trace, nil
}

// Copilot's public stream adds display fields that its durable writer omits.
// Bind every display copy to the persisted text instead of dropping them.
func printedToolResult(raw []byte, mcp bool) (json.RawMessage, error) {
	r, err := object(raw)
	if err != nil || onlyKeys(r, "content", "detailedContent", "contents") != nil {
		return nil, fmt.Errorf("unsupported Copilot printed tool result")
	}
	content, err := stringField(r, "content")
	if err != nil || content == "" {
		return nil, fmt.Errorf("Copilot tool omitted its result")
	}
	if _, ok := r["detailedContent"]; ok && equalField(r, "detailedContent", content) != nil {
		return nil, fmt.Errorf("Copilot tool display differs from its result")
	}
	if mcp {
		items, err := array(r["contents"])
		if err != nil || len(items) != 1 {
			return nil, fmt.Errorf("unsupported Copilot MCP result blocks")
		}
		item, err := object(items[0])
		if err != nil || onlyKeys(item, "type", "text") != nil || equalField(item, "type", "text") != nil || equalField(item, "text", content) != nil {
			return nil, fmt.Errorf("Copilot MCP display differs from its result")
		}
	} else if _, ok := r["contents"]; ok {
		return nil, fmt.Errorf("unsupported Copilot Skill result blocks")
	}
	out, _ := json.Marshal(map[string]string{"content": content})
	return out, nil
}
func loadedSkillCatalogue(d map[string]json.RawMessage, file *fileTurn, settled bool) error {
	if onlyKeys(d, "skills", "warnings", "errors") != nil || stringsEqual(d["warnings"]) != nil || stringsEqual(d["errors"]) != nil {
		return fmt.Errorf("Copilot Skill catalogue failed")
	}
	values, err := array(d["skills"])
	if err != nil {
		return err
	}
	pins := 0
	seen := map[string]bool{}
	for _, raw := range values {
		s, err := object(raw)
		if err != nil || onlyKeys(s, "name", "commandName", "description", "source", "userInvocable", "enabled", "path") != nil {
			return fmt.Errorf("unsupported Copilot Skill catalogue entry")
		}
		name, err := stringField(s, "name")
		if err != nil || seen[name] {
			return fmt.Errorf("duplicate Copilot Skill name")
		}
		seen[name] = true
		source, err := stringField(s, "source")
		if err != nil {
			return err
		}
		if source == "builtin" {
			if (name != "customize-cloud-agent" && name != "github-pr-media" && name != "pr-stack") || settled && !boolField(s, "enabled", false) {
				return fmt.Errorf("Copilot enabled an unassigned builtin Skill")
			}
		} else {
			if file == nil || len(file.skills) != 1 || source != "plugin" || name != file.skills[0].Name || !boolField(s, "enabled", true) || equalField(s, "commandName", pluginName+":"+name) != nil || equalField(s, "description", file.skillDescription) != nil || equalField(s, "path", file.skills[0].Manifest) != nil {
				return fmt.Errorf("Copilot discovered an unassigned Skill")
			}
			pins++
		}
	}
	if settled && file != nil && len(file.skills) == 1 && pins != 1 {
		return fmt.Errorf("Copilot omitted its assigned native Skill")
	}
	return nil
}
func loadedServers(d map[string]json.RawMessage, file *fileTurn) error {
	values, err := array(d["servers"])
	if err != nil {
		return err
	}
	report := false
	seen := map[string]bool{}
	for _, raw := range values {
		s, err := object(raw)
		if err != nil || onlyKeys(s, "name", "status", "serverMetadata", "source") != nil {
			return fmt.Errorf("unsupported Copilot MCP catalogue")
		}
		name, err := stringField(s, "name")
		if err != nil || seen[name] {
			return fmt.Errorf("duplicate Copilot MCP catalogue name")
		}
		seen[name] = true
		if name == "report" {
			if _, ok := s["source"]; ok && equalField(s, "source", "user") != nil {
				return fmt.Errorf("Copilot report MCP has an unassigned source")
			}
			if file == nil || equalField(s, "status", "connected") != nil {
				return fmt.Errorf("Copilot report MCP not connected")
			}
			report = true
		} else if (name != "WorkIQ" && name != "browser-use" && name != "github-copilot-browser" && name != "github-mcp-server") || equalField(s, "status", "disabled") != nil {
			return fmt.Errorf("Copilot enabled an unassigned MCP server")
		}
	}
	if file != nil && !report {
		return fmt.Errorf("Copilot omitted its report MCP")
	}
	return nil
}
