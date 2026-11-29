package copilot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

type nativeCall struct {
	id, name, start, complete string
	args                      json.RawMessage
	output                    json.RawMessage
	returned                  bool
}
type eventRecord struct {
	kind, id, parent string
	timestamp        string
	data             map[string]json.RawMessage
	raw              json.RawMessage
}
type journalProof struct {
	raw                                    []byte
	events                                 []eventRecord
	input, text, message, interaction, cwd string
	users                                  int
	calls                                  []nativeCall
	skillPath                              string
	inheritedSystem                        bool
}

func sameJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
func boolField(o map[string]json.RawMessage, key string, want bool) bool {
	return bytes.Equal(bytes.TrimSpace(o[key]), []byte(fmt.Sprint(want)))
}
func intField(o map[string]json.RawMessage, key string, want int) bool {
	return string(bytes.TrimSpace(o[key])) == fmt.Sprint(want)
}
func decodeEvent(raw []byte) (eventRecord, error) {
	var e eventRecord
	if err := uniqueJSON(raw); err != nil {
		return e, err
	}
	o, err := object(raw)
	if err != nil || onlyKeys(o, "type", "data", "id", "timestamp", "parentId", "ephemeral") != nil {
		return e, fmt.Errorf("unsupported Copilot event envelope")
	}
	e.kind, err = stringField(o, "type")
	if err != nil {
		return e, err
	}
	e.id, err = stringField(o, "id")
	if err != nil || !sessionfile.UUID(e.id) {
		return e, fmt.Errorf("invalid Copilot event identity")
	}
	timestamp, err := stringField(o, "timestamp")
	if err != nil {
		return e, err
	}
	if _, err := time.Parse(time.RFC3339Nano, timestamp); err != nil {
		return e, fmt.Errorf("invalid Copilot event timestamp")
	}
	e.timestamp = timestamp
	if !bytes.Equal(bytes.TrimSpace(o["parentId"]), []byte("null")) {
		e.parent, err = stringField(o, "parentId")
		if err != nil || !sessionfile.UUID(e.parent) {
			return e, fmt.Errorf("invalid Copilot parent identity")
		}
	}
	e.data, err = object(o["data"])
	e.raw = bytes.Clone(raw)
	return e, err
}
func exactModel(d map[string]json.RawMessage, model string) bool {
	return equalField(d, "model", model) == nil
}
func profileHeader(d map[string]json.RawMessage, id, model string, start bool) error {
	if start {
		if onlyKeys(d, "sessionId", "version", "producer", "copilotVersion", "startTime", "selectedModel", "contextTier", "context", "remoteSteerable", "alreadyInUse", "managedModelControls") != nil || equalField(d, "sessionId", id) != nil || !intField(d, "version", 1) || equalField(d, "producer", "copilot-agent") != nil || equalField(d, "copilotVersion", "1.0.117") != nil {
			return fmt.Errorf("unsupported Copilot original session version/profile")
		}
	}
	if equalField(d, "selectedModel", model) != nil || !boolField(d, "remoteSteerable", false) || !boolField(d, "alreadyInUse", false) || !bytes.Equal(bytes.TrimSpace(d["contextTier"]), []byte("null")) {
		return fmt.Errorf("Copilot model/remote authority changed")
	}
	if raw, ok := d["managedModelControls"]; ok {
		m, err := object(raw)
		if err != nil || onlyKeys(m, "model", "modelMatchesSelection", "autoTier", "autoTierMatchesSelection", "effort", "contextTier", "fusionSelected") != nil || equalField(m, "model", "none") != nil || equalField(m, "autoTier", "none") != nil || equalField(m, "effort", "none") != nil || equalField(m, "contextTier", "none") != nil || !boolField(m, "modelMatchesSelection", false) || !boolField(m, "autoTierMatchesSelection", false) || !boolField(m, "fusionSelected", false) {
			return fmt.Errorf("Copilot managed model routing is unsupported")
		}
	}
	c, err := object(d["context"])
	if err != nil || onlyKeys(c, "cwd") != nil {
		return fmt.Errorf("Copilot session has additional workspaces")
	}
	cwd, err := stringField(c, "cwd")
	if err != nil || !validPath(cwd) {
		return fmt.Errorf("invalid original Copilot cwd")
	}
	return nil
}
func nativeTools(raw []byte, file *fileTurn) error {
	values, err := array(raw)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	if file != nil {
		want[reportName] = false
		if len(file.skills) == 1 {
			want["skill"] = false
		}
	}
	if len(values) != len(want) {
		return fmt.Errorf("Copilot tool pool changed")
	}
	for _, raw := range values {
		o, err := object(raw)
		if err != nil || onlyKeys(o, "name", "deferred") != nil || !boolField(o, "deferred", false) {
			return fmt.Errorf("unsupported Copilot tool baseline")
		}
		name, err := stringField(o, "name")
		seen, ok := want[name]
		if err != nil || !ok || seen {
			return fmt.Errorf("Copilot gained an unapproved tool")
		}
		want[name] = true
	}
	return nil
}
func inspectJournal(ctx context.Context, raw []byte, id, model string, file *fileTurn) (journalProof, error) {
	p := journalProof{raw: bytes.Clone(raw)}
	fail := func(s string) (journalProof, error) { return p, fmt.Errorf("%s", s) }
	if len(raw) == 0 || len(raw) > maxJournal || raw[len(raw)-1] != '\n' {
		return fail("incomplete or oversized Copilot original journal")
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	ids, calls, messages, interactions := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	head, stepStart, assistant, activeTurn := "", "", "", ""
	turn := -1
	pending := -1
	stepClosed, userComplete, shutdown := false, false, false
	skillCalled, skillInvoked, skillDelivered := false, false, false
	skillInvocationID := ""
	systemSeen, baselineSeen := false, file == nil
	systemAvailable, systemCWD := false, ""
	resumed := false
	rendered := 0
	instructions := false
	initial := false
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return p, err
		}
		if len(p.events) > 100000 {
			return fail("too many Copilot events")
		}
		e, err := decodeEvent(scanner.Bytes())
		if err != nil {
			return p, err
		}
		if ids[e.id] {
			return fail("duplicate Copilot event ID")
		}
		if _, err := object(e.raw); err != nil {
			return p, err
		}
		if e.kind != "session.start" && !ids[e.parent] {
			return fail("Copilot event references a missing/forward parent")
		}
		ids[e.id] = true
		d := e.data
		auxiliary := e.kind == "session.tool_baseline" || e.kind == "session.usage_record" || e.kind == "skill.context_delivered_ref"
		if !auxiliary && e.parent != head {
			return fail("Copilot main chain contains an unexpected branch")
		}
		switch e.kind {
		case "session.start":
			if initial || e.parent != "" || profileHeader(d, id, model, true) != nil {
				return fail("unsupported Copilot original identity")
			}
			initial = true
			c, _ := object(d["context"])
			p.cwd, _ = stringField(c, "cwd")
		case "session.context_changed":
			if !initial || p.users != 0 || onlyKeys(d, "cwd") != nil {
				return fail("unsupported Copilot context change")
			}
			cwd, err := stringField(d, "cwd")
			if err != nil || cwd != p.cwd {
				return fail("Copilot initial cwd changed")
			}
		case "instruction.update":
			if instructions || p.users != 0 || onlyKeys(d, "content", "authority", "lifetime", "boundary", "fallback", "name") != nil || equalField(d, "authority", "runtime") != nil || equalField(d, "lifetime", "persistent") != nil || equalField(d, "boundary", "nextModelRequest") != nil || equalField(d, "fallback", "rebuildSystemPrompt") != nil || equalField(d, "name", "sandbox-guidance") != nil {
				return fail("unsupported Copilot runtime instruction authority")
			}
			if _, err := stringField(d, "content"); err != nil {
				return p, err
			}
			instructions = true
		case "session.resume":
			if !shutdown || onlyKeys(d, "resumeTime", "selectedModel", "contextTier", "sessionLimits", "context", "remoteSteerable", "eventsFileSizeBytes", "eventCount", "alreadyInUse", "sessionWasActive", "managedModelControls", "responsesReasoningKept") != nil || profileHeader(d, id, model, false) != nil || !boolField(d, "sessionWasActive", false) || !boolField(d, "responsesReasoningKept", false) || !bytes.Equal(bytes.TrimSpace(d["sessionLimits"]), []byte("null")) {
				return fail("unsupported Copilot resume state")
			}
			c, _ := object(d["context"])
			p.cwd, _ = stringField(c, "cwd")
			if p.cwd != systemCWD {
				systemAvailable = false
			}
			shutdown = false
			turn = -1
			resumed = true
		case "user.message":
			if !instructions || shutdown || p.users > 0 && !userComplete || onlyKeys(d, "content", "hasSubmittedTask", "transformedContent", "messageId", "supportedNativeDocumentMimeTypes", "delivery", "interactionId", "turnId", "parentAgentTaskId") != nil || !boolField(d, "hasSubmittedTask", true) || stringsEqual(d["supportedNativeDocumentMimeTypes"]) != nil || equalField(d, "delivery", "idle") != nil {
				return fail("unsupported Copilot user turn")
			}
			message, err := stringField(d, "messageId")
			interaction, iErr := stringField(d, "interactionId")
			input, inErr := stringField(d, "content")
			if err != nil || message == "" || messages[message] || iErr != nil || interaction == "" || interactions[interaction] || inErr != nil || strings.TrimSpace(input) == "" {
				return fail("Copilot user identity is missing/duplicated")
			}
			messages[message], interactions[interaction] = true, true
			if err := transformedPrompt(d, input); err != nil {
				return p, err
			}
			p.message, p.interaction, p.input = message, interaction, input
			p.inheritedSystem = resumed && systemAvailable
			resumed = false
			p.text = ""
			p.calls = nil
			p.users++
			pending = -1
			rendered = 0
			stepStart, assistant, activeTurn = "", "", ""
			userComplete, stepClosed = false, false
			systemSeen = false
		case "system.message":
			if p.users == 0 || userComplete || systemSeen || stepStart != "" || onlyKeys(d, "role", "content", "metadata", "interactionId") != nil || equalField(d, "interactionId", p.interaction) != nil {
				return fail("unsupported Copilot system context")
			}
			if _, err := stringField(d, "content"); err != nil {
				return p, err
			}
			if equalField(d, "role", "system") != nil || systemMetadata(d["metadata"]) != nil {
				return fail("Copilot system prompt restore metadata changed its fixed profile")
			}
			systemSeen = true
			systemAvailable, systemCWD = true, p.cwd
			p.inheritedSystem = false
		case "assistant.turn_start":
			if p.users == 0 || !systemAvailable || userComplete || pending >= 0 || stepStart != "" && !stepClosed || onlyKeys(d, "turnId", "interactionId", "agentMode") != nil || equalField(d, "interactionId", p.interaction) != nil || equalField(d, "agentMode", "interactive") != nil {
				return fail("Copilot assistant turn has invalid ordering")
			}
			turn++
			if equalField(d, "turnId", fmt.Sprint(turn)) != nil {
				return fail("Copilot model step counter changed")
			}
			stepStart, assistant, activeTurn = e.id, "", fmt.Sprint(turn)
			stepClosed = false
		case "session.tool_baseline":
			if stepStart == "" || stepClosed || assistant != "" || baselineSeen || e.parent != stepStart || onlyKeys(d, "model", "surface", "tools") != nil || !exactModel(d, model) || equalField(d, "surface", "chat:byok:none:agent=") != nil || nativeTools(d["tools"], file) != nil {
				return fail("Copilot model tool baseline changed")
			}
			baselineSeen = true
		case "session.usage_record":
			if stepStart == "" || e.parent != stepStart || onlyKeys(d, "apiCallIdFromUsageId", "usage") != nil {
				return fail("unsupported Copilot accounting branch")
			}
		case "assistant.message":
			if stepStart == "" || !baselineSeen || stepClosed || assistant != "" || e.parent != stepStart || onlyKeys(d, "messageId", "originatingMessageId", "model", "content", "toolRequests", "interactionId", "turnId", "rte", "apiCallId") != nil || equalField(d, "originatingMessageId", p.message) != nil || equalField(d, "interactionId", p.interaction) != nil || equalField(d, "turnId", activeTurn) != nil || !exactModel(d, model) || !boolField(d, "rte", false) {
				return fail("Copilot assistant is outside its current business turn")
			}
			message, err := stringField(d, "messageId")
			if err != nil || message == "" || messages[message] {
				return fail("duplicate Copilot assistant message ID")
			}
			messages[message] = true
			content, err := stringField(d, "content")
			if err != nil {
				return p, err
			}
			toolRequests, err := array(d["toolRequests"])
			if err != nil {
				return p, err
			}
			if len(toolRequests) > 1 {
				return fail("Copilot supports only one approved tool per model step")
			}
			if len(toolRequests) == 0 {
				if strings.TrimSpace(content) == "" {
					return fail("Copilot returned no final text")
				}
				p.text = content
			} else {
				if file == nil || content != "" {
					return fail("Copilot text turn/mixed response invoked tools")
				}
				call, err := object(toolRequests[0])
				if err != nil || onlyKeys(call, "toolCallId", "name", "arguments", "type", "intentionSummary", "toolTitle", "mcpServerName", "mcpToolName") != nil || equalField(call, "type", "function") != nil {
					return fail("unsupported Copilot tool request")
				}
				callID, err := stringField(call, "toolCallId")
				name, nErr := stringField(call, "name")
				if err != nil || callID == "" || calls[callID] || nErr != nil {
					return fail("invalid/duplicate Copilot tool call identity")
				}
				if _, err := object(call["arguments"]); err != nil {
					return p, err
				}
				switch name {
				case reportName:
					if equalField(call, "toolTitle", "render") != nil || equalField(call, "mcpServerName", "report") != nil || equalField(call, "mcpToolName", "render") != nil {
						return fail("Copilot report call changed its MCP identity")
					}
					if rendered != 0 || len(file.skills) == 1 && !skillDelivered {
						return fail("Copilot report duplicated or precedes its assigned Skill context")
					}
					rendered++
				case "skill":
					if len(file.skills) != 1 || skillCalled || onlySkill(call["arguments"], file) != nil {
						return fail("Copilot selected an unassigned or repeated Skill")
					}
					skillCalled = true
				default:
					return fail("Copilot called an unapproved tool")
				}
				calls[callID] = true
				p.calls = append(p.calls, nativeCall{id: callID, name: name, args: call["arguments"]})
				pending = len(p.calls) - 1
			}
			assistant = e.id
		case "tool.execution_start":
			if pending < 0 || assistant == "" || e.parent != assistant || onlyKeys(d, "toolCallId", "toolName", "arguments", "turnId", "model", "toolTitle", "mcpServerName", "mcpConfigServerName", "mcpTransport", "mcpConfigSource", "mcpToolName") != nil || equalField(d, "toolCallId", p.calls[pending].id) != nil || equalField(d, "toolName", p.calls[pending].name) != nil || !sameJSON(d["arguments"], p.calls[pending].args) || equalField(d, "turnId", activeTurn) != nil || !exactModel(d, model) || p.calls[pending].start != "" {
				return fail("unmatched/duplicate Copilot tool start")
			}
			if p.calls[pending].name == reportName {
				for key, want := range map[string]string{"toolTitle": "render", "mcpServerName": "report", "mcpConfigServerName": "report", "mcpTransport": "stdio", "mcpConfigSource": "user", "mcpToolName": "render"} {
					if equalField(d, key, want) != nil {
						return fail("Copilot report start changed its assigned MCP binding")
					}
				}
			}
			p.calls[pending].start = e.id
		case "tool.execution_complete":
			if pending < 0 || e.parent != p.calls[pending].start || onlyKeys(d, "toolCallId", "model", "interactionId", "turnId", "rte", "success", "result", "error", "toolTelemetry") != nil || equalField(d, "toolCallId", p.calls[pending].id) != nil || equalField(d, "interactionId", p.interaction) != nil || equalField(d, "turnId", activeTurn) != nil || !exactModel(d, model) || !boolField(d, "rte", false) || !boolField(d, "success", true) {
				return fail("Copilot tool failed even if its terminal exit may succeed")
			}
			if _, ok := d["error"]; ok {
				return fail("Copilot tool has an error")
			}
			durable, err := object(d["result"])
			if err != nil || onlyKeys(durable, "content") != nil {
				return fail("unsupported Copilot durable tool result")
			}
			content, err := stringField(durable, "content")
			if err != nil || content == "" {
				return fail("Copilot durable tool result has no text")
			}
			if p.calls[pending].name == "skill" && content != "Skill \""+file.skills[0].Name+"\" loaded successfully. Follow the instructions in the skill context." {
				return fail("Copilot Skill tool result changed")
			}
			p.calls[pending].output = d["result"]
			p.calls[pending].complete = e.id
			p.calls[pending].returned = true
			pending = -1
		case "skill.invoked":
			if file == nil || len(file.skills) != 1 || !skillCalled || skillInvoked || len(p.calls) == 0 || p.calls[len(p.calls)-1].name != "skill" || e.parent != p.calls[len(p.calls)-1].complete || onlyKeys(d, "name", "path", "content", "allowedTools", "source", "pluginName", "pluginVersion", "description", "trigger", "model", "invokedAtTurn") != nil || equalField(d, "name", file.skills[0].Name) != nil || equalField(d, "content", file.skillBody) != nil || stringsEqual(d["allowedTools"]) != nil || equalField(d, "source", "plugin") != nil || equalField(d, "pluginName", pluginName) != nil || equalField(d, "pluginVersion", pluginVersion) != nil || equalField(d, "description", file.skillDescription) != nil || equalField(d, "trigger", "agent-invoked") != nil || !exactModel(d, model) {
				return fail("Copilot Skill activation differs from the original assigned pin")
			}
			path, err := stringField(d, "path")
			if err != nil || !validPath(path) || !strings.HasSuffix(path, "/pinned-plugin/skills/"+file.skills[0].Name+"/SKILL.md") {
				return fail("invalid original Copilot Skill path")
			}
			p.skillPath = path
			skillInvoked = true
			skillInvocationID = e.id
		case "skill.context_delivered_ref":
			if file == nil || len(file.skills) != 1 || !skillInvoked || skillDelivered || e.parent != skillInvocationID || head != skillInvocationID || onlyKeys(d, "interactionId", "source", "contentId", "prefix", "suffix") != nil || equalField(d, "interactionId", p.interaction) != nil || equalField(d, "source", "skill-"+file.skills[0].Name) != nil || equalField(d, "contentId", fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(file.skillBody)))) != nil {
				return fail("Copilot Skill context reference is unbound")
			}
			prefix, err := stringField(d, "prefix")
			if err != nil || prefix != skillContextPrefix(file, filepath.Dir(p.skillPath)) || equalField(d, "suffix", "\n</skill-context>") != nil {
				return fail("Copilot Skill context wrapper changed")
			}
			skillDelivered = true
		case "assistant.turn_end":
			if stepStart == "" || stepClosed || assistant == "" || pending >= 0 || onlyKeys(d, "turnId") != nil || equalField(d, "turnId", activeTurn) != nil {
				return fail("Copilot assistant did not complete its current step")
			}
			stepClosed = true
			if p.text != "" {
				if file != nil && (rendered != 1 || len(file.skills) == 1 && !skillDelivered) {
					return fail("Copilot current turn omitted approved report/Skill work")
				}
				userComplete = true
			}
		case "session.usage_checkpoint":
			if !userComplete || pending >= 0 || onlyKeys(d, "totalNanoAiu", "totalPremiumRequests", "modelCacheState", "promptCacheBreakState") != nil {
				return fail("unsupported Copilot accounting checkpoint")
			}
		case "session.shutdown":
			if !userComplete || pending >= 0 || shutdown || onlyKeys(d, "accountingSnapshot", "agentInvocationCounts", "providerModelMetrics", "usageAccountingWatermarks", "shutdownType", "totalPremiumRequests", "totalNanoAiu", "totalApiDurationMs", "sessionStartTime", "eventsFileSizeBytes", "codeChanges", "modelMetrics", "agentMetrics", "currentModel", "currentTokens", "systemTokens", "conversationTokens", "toolDefinitionsTokens") != nil || equalField(d, "shutdownType", "routine") != nil || equalField(d, "currentModel", model) != nil {
				return fail("Copilot session stopped before successful completion")
			}
			invocations, err := object(d["agentInvocationCounts"])
			if err != nil || len(invocations) != 0 {
				return fail("Copilot ran an unassigned agent")
			}
			changes, err := object(d["codeChanges"])
			if err != nil || onlyKeys(changes, "linesAdded", "linesRemoved", "filesModified") != nil || !intField(changes, "linesAdded", 0) || !intField(changes, "linesRemoved", 0) || stringsEqual(changes["filesModified"]) != nil {
				return fail("Copilot performed builtin file edits outside approved MCP")
			}
			shutdown = true
		default:
			return fail("unsupported Copilot durable control event " + e.kind)
		}
		if !auxiliary {
			head = e.id
		}
		p.events = append(p.events, e)
	}
	if scanner.Err() != nil || !initial || !instructions || !userComplete || !shutdown || pending >= 0 {
		return fail("Copilot durable session is incomplete")
	}
	return p, nil
}
func onlySkill(raw []byte, file *fileTurn) error {
	o, err := object(raw)
	if err != nil || onlyKeys(o, "skill") != nil || equalField(o, "skill", file.skills[0].Name) != nil {
		return fmt.Errorf("invalid assigned Copilot Skill call")
	}
	return nil
}
func verifyJournal(after, before journalProof, trace resultTrace, prompt, cwd string, continuation bool, file *fileTurn) error {
	if after.input != prompt || after.text != trace.text || after.cwd != cwd || (!continuation && after.users != 1) || (continuation && (after.users != before.users+1 || len(after.raw) <= len(before.raw) || !bytes.HasPrefix(after.raw, before.raw))) {
		return fmt.Errorf("Copilot did not append the exact assigned complete turn")
	}
	if after.message != trace.message || after.interaction != trace.interaction || len(after.calls) != len(trace.calls) {
		return fmt.Errorf("Copilot print/durable current identity differs")
	}
	for i, c := range after.calls {
		o := trace.calls[i]
		if c.id != o.id || c.name != o.name || !sameJSON(c.args, o.args) || !sameJSON(c.output, o.output) || !c.returned || !o.returned {
			return fmt.Errorf("Copilot print/durable tool proof differs")
		}
	}
	var current []eventRecord
	active := false
	for _, e := range after.events {
		if e.kind == "user.message" {
			active = equalField(e.data, "messageId", after.message) == nil
		}
		if active && isCoreEvent(e.kind) {
			current = append(current, e)
		}
	}
	if len(current) != len(trace.core) {
		return fmt.Errorf("Copilot stdout/durable current event counts differ")
	}
	for i, e := range current {
		other := trace.core[i]
		if e.kind != other.kind || e.id != other.id || !currentParentMatches(e, other, after, trace, current[0].id) || !sameEventData(e, other) {
			return fmt.Errorf("Copilot stdout/durable current event identity or content differs")
		}
	}
	return nil
}

func currentParentMatches(durable, printed eventRecord, after journalProof, trace resultTrace, userEvent string) bool {
	if durable.parent == printed.parent {
		return true
	}
	// Fixed 1.0.117 can omit a repeated system record on a same-cwd resume.
	// Its first printed turn_start then has an unpersisted parent while the
	// original durable writer links that same event directly to the new user.
	// Only that printed parent is nonauthoritative: the durable graph, event
	// identity, current user, full data and all other parents remain exact.
	if !after.inheritedSystem || durable.kind != "assistant.turn_start" || equalField(durable.data, "turnId", "0") != nil || durable.parent != userEvent || durable.timestamp != printed.timestamp || printed.parent == "" || trace.eventIDs[printed.parent] {
		return false
	}
	for _, event := range after.events {
		if event.id == printed.parent {
			return false
		}
	}
	return true
}

func isCoreEvent(kind string) bool {
	switch kind {
	case "user.message", "assistant.turn_start", "assistant.message", "tool.execution_start", "tool.execution_complete", "assistant.turn_end":
		return true
	}
	return false
}
func sameEventData(a, b eventRecord) bool {
	if a.kind != "tool.execution_complete" {
		return sameJSON(marshalRaw(a.data), marshalRaw(b.data))
	}
	left, right := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for k, v := range a.data {
		left[k] = v
	}
	for k, v := range b.data {
		right[k] = v
	}
	result, err := printedToolResult(right["result"], hasMCPBlocks(right["result"]))
	if err != nil {
		return false
	}
	right["result"] = result
	return sameJSON(marshalRaw(left), marshalRaw(right))
}
func marshalRaw(v any) []byte { raw, _ := json.Marshal(v); return raw }
func hasMCPBlocks(raw []byte) bool {
	o, err := object(raw)
	if err != nil {
		return false
	}
	_, ok := o["contents"]
	return ok
}
func transformedPrompt(d map[string]json.RawMessage, input string) error {
	transformed, err := stringField(d, "transformedContent")
	if err != nil {
		return err
	}
	const begin = "<current_datetime>"
	const end = "</current_datetime>\n\n"
	if !strings.HasPrefix(transformed, begin) {
		return fmt.Errorf("Copilot transformed question omitted its native date wrapper")
	}
	parts := strings.SplitN(strings.TrimPrefix(transformed, begin), end, 2)
	if len(parts) != 2 || parts[1] != input {
		return fmt.Errorf("Copilot transformed question differs from original business input")
	}
	if _, err := time.Parse(time.RFC3339Nano, parts[0]); err != nil {
		return fmt.Errorf("invalid Copilot prompt date wrapper")
	}
	return nil
}
