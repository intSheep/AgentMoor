package pi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

// These native event shapes were checked against the fixed Pi 1.7.0 executable
// using read -> report MCP -> final answer, not against an invented tool stream.
func fileStream(t *testing.T, id, cwd string) string {
	t.Helper()
	rows := []any{
		map[string]any{"type": "agent_start"},
		map[string]any{"type": "message_end", "message": map[string]any{"role": "system", "content": ""}},
	}
	for _, call := range []struct{ id, name string }{{"call-read", "read"}, {"call-render", "mcp__report__render"}} {
		details := map[string]string{}
		if call.name == "mcp__report__render" {
			details = map[string]string{"server": "report", "tool": "render"}
		}
		rows = append(rows,
			map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "toolUse", "content": []any{map[string]any{"type": "toolCall", "id": call.id, "name": call.name, "arguments": map[string]string{"path": "synthetic"}}}}},
			map[string]any{"type": "tool_execution_start", "toolCallId": call.id, "toolName": call.name, "args": map[string]string{"path": "synthetic"}},
			map[string]any{"type": "tool_execution_update", "toolCallId": call.id, "toolName": call.name, "args": map[string]string{"path": "synthetic"}, "partialResult": map[string]any{"content": []any{}}},
			map[string]any{"type": "tool_execution_end", "toolCallId": call.id, "toolName": call.name, "isError": false, "durationMs": 2, "result": map[string]any{"details": details, "content": []any{map[string]string{"type": "text", "text": "written"}}}},
			map[string]any{"type": "message_end", "message": map[string]any{"role": "toolResult", "toolCallId": call.id, "toolName": call.name, "isError": false, "details": details, "content": []any{map[string]string{"type": "text", "text": "written"}}}},
		)
	}
	rows = append(rows,
		map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "stopReason": "stop", "content": []any{map[string]string{"type": "text", "text": "file completed"}}}},
		map[string]any{"type": "agent_end", "willRetry": false},
		map[string]any{"type": "agent_settled", "aborted": false},
	)
	var out strings.Builder
	out.WriteString(headerJSON(t, id, cwd))
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
		out.WriteByte('\n')
	}
	return out.String()
}

func TestFileResultRequiresExecutedRenderRecordedResultAndSettledAnswer(t *testing.T) {
	const id, cwd = "assigned-id", "/assigned/workspace"
	good := fileStream(t, id, cwd)
	if text, err := fileResult([]byte(good), id, cwd); err != nil || text != "file completed" {
		t.Fatal("rejected native successful file lifecycle", text, err)
	}
	removeLine := func(match string) string {
		var out strings.Builder
		for _, line := range strings.SplitAfter(good, "\n") {
			if !strings.Contains(line, match) {
				out.WriteString(line)
			}
		}
		return out.String()
	}
	for name, raw := range map[string]string{
		"no-render":                   strings.ReplaceAll(good, "mcp__report__render", "read"),
		"unknown-tool":                strings.ReplaceAll(good, "mcp__report__render", "bash"),
		"wrong-session":               strings.Replace(good, id, "other-id", 1),
		"wrong-workspace":             strings.Replace(good, cwd, "/other/workspace", 1),
		"failed-tool":                 strings.Replace(good, `"isError":false`, `"isError":true`, 1),
		"missing-error-status":        strings.Replace(good, `"isError":false,`, "", 1),
		"null-error-status":           strings.Replace(good, `"isError":false`, `"isError":null`, 1),
		"not-executed":                strings.Replace(good, `"durationMs":2,`, "", 1),
		"null-duration":               strings.Replace(good, `"durationMs":2`, `"durationMs":null`, 1),
		"duplicate-routing-key":       strings.Replace(good, `"isError":false`, `"isError":true,"isError":false`, 1),
		"case-confused-field":         strings.Replace(good, `"toolName":`, `"ToolName":`, 1),
		"mismatched-actual-arguments": strings.Replace(good, `"args":{"path":"synthetic"}`, `"args":{"path":"other"}`, 1),
		"wrong-render-server":         strings.Replace(good, `"server":"report"`, `"server":"other"`, 1),
		"nested-tool-error":           strings.Replace(good, `"result":{`, `"result":{"isError":true,`, 1),
		"durable-tool-error":          strings.Replace(good, `"isError":false,"role":"toolResult"`, `"isError":true,"role":"toolResult"`, 1),
		"invalid-utf8":                strings.Replace(good, "file completed", string([]byte{0xff}), 1),
		"no-start":                    removeLine(`"type":"tool_execution_start"`),
		"no-end":                      removeLine(`"type":"tool_execution_end"`),
		"no-durable-tool-result":      removeLine(`"role":"toolResult"`),
		"no-final-answer":             strings.Replace(good, `"stopReason":"stop"`, `"stopReason":"error"`, 1),
		"retrying":                    strings.Replace(good, `"willRetry":false`, `"willRetry":true`, 1),
		"cancelled":                   strings.Replace(good, `"aborted":false`, `"aborted":true`, 1),
		"truncated":                   removeLine(`"type":"agent_settled"`),
		"missing-lf":                  strings.TrimSuffix(good, "\n"),
		"event-after-settled":         good + "{\"type\":\"agent_start\"}\n",
		"unknown-event":               strings.Replace(good, `"type":"agent_end"`, `"type":"unknown_event"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := fileResult([]byte(raw), id, cwd); err == nil {
				t.Fatal("accepted unsupported file lifecycle")
			}
		})
	}
	if _, err := textResult([]byte(good), id, cwd); err == nil {
		t.Fatal("trusted text mode accepted native tool execution")
	}
}

func TestFileTurnUsesTypedModelAndExplicitPrivateNativeResources(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, home := filepath.Join(base, "work"), filepath.Join(base, "home")
	for _, directory := range []string{work, home} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	env := task.Environment{Home: home, Workspace: work}
	skillDir, err := New().SkillDirectory(env, "pinned-report")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skillDir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(manifest, []byte("---\nname: pinned-report\ndescription: original native skill\n---\noriginal-body\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: manifest}}
	tool := filepath.Join(base, "report tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	env.Model = &task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: "https://gateway.example/v1", APIKey: "delegated-capability", Model: "fixed-model", CAFile: "/fixed/public-ca.pem", FileTool: tool, MaxOutputTokens: 1234}
	env.Executable = filepath.Join(base, "fake-pi")
	stream := fileStream(t, "assigned-id", work)
	// Print a real-shaped stream with the ID allocated by the adapter. Preserve
	// a native transcript so the adapter must locate the same original identity.
	script := "#!/bin/sh\nset -eu\nprintf '%s\\n' \"$@\" > \"$HOME/args\"\n/usr/bin/env > \"$HOME/env\"\n/bin/cat > \"$HOME/prompt\"\nid= history=\nwhile [ \"$#\" -gt 0 ]; do\n case \"$1\" in\n --session-id) id=\"$2\"; shift 2 ;;\n --session-dir) history=\"$2\"; shift 2 ;;\n *) shift ;;\n esac\ndone\n/bin/mkdir \"$history\"\nprintf '{\"type\":\"session\",\"version\":3,\"id\":\"%s\",\"cwd\":\"%s\"}\\n' \"$id\" \"$(pwd -P)\" > \"$history/native.jsonl\"\n/bin/cat <<'EVENTS' | /usr/bin/sed \"s/assigned-id/$id/g\"\n" + stream + "EVENTS\n"
	if err := os.WriteFile(env.Executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "PI_MODEL", "PI_FILE_TOOL", "NODE_EXTRA_CA_CERTS", "AGENTMOOR_TOKEN", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(key, "must-not-be-used")
	}
	spec := task.Spec{Mode: task.FileTurn, Instruction: "render from the allocation", Input: "input stays in workspace", Output: "report.json"}
	result, err := New().ExecuteFile(t.Context(), env, spec, ".result-worker-assigned", "", nil)
	if err != nil || result.Text != "file completed" || !nativeID(result.SessionID) {
		t.Fatal("file execution failed", result, err)
	}
	read := func(name string) []byte {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(home, name))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	args := strings.Split(strings.TrimSpace(string(read("args"))), "\n")
	for _, pair := range [][2]string{{"--tools", "read,mcp__report__render"}, {"--extension", "builtin:mcp"}, {"--skill", manifest}} {
		found := false
		for i := 0; i+1 < len(args); i++ {
			found = found || (args[i] == pair[0] && args[i+1] == pair[1])
		}
		if !found {
			t.Error("missing explicit native resource", pair, args)
		}
	}
	for _, flag := range []string{"--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files", "--no-approve", "--offline"} {
		if !slices.Contains(args, flag) {
			t.Error("missing startup restriction", flag)
		}
	}
	for _, forbidden := range []string{"--no-tools", "--no-mcp", spec.Instruction, env.Model.APIKey} {
		if slices.Contains(args, forbidden) {
			t.Error("invalid file argument", forbidden)
		}
	}
	if prompt := read("prompt"); !bytes.HasPrefix(prompt, []byte(spec.Instruction)) || !bytes.Contains(prompt, []byte(manifest)) || bytes.Contains(prompt, []byte("original-body")) || bytes.Contains(prompt, []byte(spec.Input)) {
		t.Fatal("prompt did not select original native skills by their private paths")
	}
	vars := string(read("env"))
	for _, expected := range []string{"OPENAI_API_KEY=delegated-capability\n", "NODE_EXTRA_CA_CERTS=/fixed/public-ca.pem\n", "HOME=" + home + "\n"} {
		if !strings.Contains(vars, expected) {
			t.Error("missing typed native environment", expected)
		}
	}
	if strings.Contains(vars, "must-not-be-used") {
		t.Fatal("inherited environment overrode the fixed guest configuration")
	}
	config := read(".pi/agent/models.json")
	if !bytes.Contains(config, []byte(`"maxTokens":1234`)) || !bytes.Contains(config, []byte(`"apiKey":"$OPENAI_API_KEY"`)) || bytes.Contains(config, []byte("delegated-capability")) {
		t.Fatal("native model settings leaked key or ignored token bound")
	}
	var mcp struct {
		Servers map[string]struct {
			Command, CWD, Exposure string
			Env, ToolExposure      map[string]string
			Timeout                int
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(read(".pi/agent/mcp.json"), &mcp); err != nil {
		t.Fatal(err)
	}
	report := mcp.Servers["report"]
	canonicalTool, _ := filepath.EvalSymlinks(tool)
	if len(mcp.Servers) != 1 || report.Timeout != 901 || report.Command != canonicalTool || report.CWD != work || report.Exposure != "hidden" || len(report.ToolExposure) != 1 || report.ToolExposure["render"] != "direct" || report.Env["REPORT_RESULT"] != ".result-worker-assigned" || report.Env["REPORT_PREVIOUS"] != "out/report.json" || !strings.Contains(report.Env["AGENTMOOR_SKILLS"], manifest) {
		t.Fatal("native MCP widened or changed the allocated report tool", mcp)
	}
}
