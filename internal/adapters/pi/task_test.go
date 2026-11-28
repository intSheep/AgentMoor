package pi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func successfulStream(t *testing.T, id, cwd, text string) string {
	t.Helper()
	message, err := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{
		"role": "assistant", "stopReason": "stop", "content": []any{map[string]string{"type": "text", "text": text}}}})
	if err != nil {
		t.Fatal(err)
	}
	return headerJSON(t, id, cwd) + "{\"type\":\"agent_start\"}\n" + string(message) + "\n{\"type\":\"agent_end\",\"willRetry\":false}\n{\"type\":\"agent_settled\",\"aborted\":false}\n"
}

func TestTextResultRequiresSuccessfulSettledAssignedSession(t *testing.T) {
	const id, cwd = "assigned-id", "/assigned/workspace"
	good := successfulStream(t, id, cwd, "authoritative final text")
	text, err := textResult([]byte(good), id, cwd)
	if err != nil || text != "authoritative final text" {
		t.Fatal("rejected a complete successful turn", text, err)
	}
	for name, raw := range map[string]string{
		"wrong-id":       strings.Replace(good, id, "other-id", 1),
		"wrong-cwd":      strings.Replace(good, cwd, "/other/workspace", 1),
		"missing-header": strings.SplitN(good, "\n", 2)[1],
		"missing-start":  strings.Replace(good, "{\"type\":\"agent_start\"}\n", "", 1),
		"duplicate":      headerJSON(t, id, cwd) + good,
		"truncated":      strings.Replace(good, "{\"type\":\"agent_settled\",\"aborted\":false}\n", "", 1),
		"abort":          strings.Replace(good, "\"aborted\":false", "\"aborted\":true", 1),
		"missing-abort":  strings.Replace(good, ",\"aborted\":false", "", 1),
		"retrying":       strings.Replace(good, "\"willRetry\":false", "\"willRetry\":true", 1),
		"missing-retry":  strings.Replace(good, ",\"willRetry\":false", "", 1),
		"provider-error": strings.Replace(good, "\"stopReason\":\"stop\"", "\"stopReason\":\"error\"", 1),
		"tool-response":  strings.Replace(good, "\"stopReason\":\"stop\"", "\"stopReason\":\"toolUse\"", 1),
		"late-event":     good + "{\"type\":\"agent_start\"}\n",
		"runtime-error":  strings.Replace(good, "{\"type\":\"agent_end\"", "{\"type\":\"error\"}\n{\"type\":\"agent_end\"", 1),
		"bad-json":       good + "{",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := textResult([]byte(raw), id, cwd); err == nil {
				t.Fatal("accepted an uncompleted or mismatched turn")
			}
		})
	}
	first := strings.TrimSuffix(good, "{\"type\":\"agent_settled\",\"aborted\":false}\n")
	first = strings.Replace(first, "\"willRetry\":false", "\"willRetry\":true", 1)
	next := successfulStream(t, id, cwd, "retry result")
	next = strings.SplitN(next, "\n", 2)[1]
	if got, err := textResult([]byte(first+next), id, cwd); err != nil || got != "retry result" {
		t.Fatal("did not wait for the final successful retry", got, err)
	}
}

func TestTextResultAcceptsNativeSystemStringAndUserBlocks(t *testing.T) {
	const id, cwd = "assigned-id", "/assigned/workspace"
	raw := successfulStream(t, id, cwd, "authoritative reply")
	// Real Pi 1.7.0 emits a system string (with structured prompt sections),
	// then user blocks. Neither has the assistant's content-array contract.
	native := "{\"type\":\"message_start\",\"message\":{\"role\":\"system\",\"content\":\"\",\"sections\":{\"cwd\":\"assigned workspace\"}}}\n" +
		"{\"type\":\"message_end\",\"message\":{\"role\":\"system\",\"content\":\"\",\"sections\":{\"cwd\":\"assigned workspace\"}}}\n" +
		"{\"type\":\"message_end\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"synthetic prompt\"}]}}\n"
	raw = strings.Replace(raw, "{\"type\":\"agent_start\"}\n", "{\"type\":\"agent_start\"}\n"+native, 1)
	if got, err := textResult([]byte(raw), id, cwd); err != nil || got != "authoritative reply" {
		t.Fatal("rejected native system/user events", got, err)
	}
}

const fakePi = `#!/bin/sh
set -eu
[ -z "${AGENTMOOR_TOKEN:-}" ] && [ -z "${AGENTMOOR_POSTGRES_DSN:-}" ] && [ -z "${AWS_SECRET_ACCESS_KEY:-}" ] && [ -z "${KUBECONFIG:-}" ] || exit 70
[ "${OPENAI_API_KEY:-}" = '!synthetic-key-is-data' ] || exit 71
printf '%s\n' "$@" > "$HOME/args"
id= agent= history= session=
while [ "$#" -gt 0 ]; do
 case "$1" in
  --session-id) id="$2"; shift 2 ;;
  --agent-dir) agent="$2"; shift 2 ;;
  --session-dir) history="$2"; shift 2 ;;
  --session) session="$2"; shift 2 ;;
  *) shift ;;
 esac
done
[ "$agent" = "$PI_CODING_AGENT_DIR" ] && [ "$PI_OFFLINE" = 1 ] || exit 72
/bin/cat > "$HOME/prompt"
cwd=$(pwd -P)
if [ -n "$session" ]; then
 [ -z "$id" ] && [ -f "$session" ] || exit 73
 id=$(/usr/bin/sed -n '1s/.*"id":"\([^"]*\)".*/\1/p' "$session")
else
 /bin/mkdir "$history"
 session="$history/original-filename.jsonl"
 printf '{"type":"session","version":3,"id":"%s","cwd":"%s"}\n' "$id" "$cwd" > "$session"
fi
printf '{"type":"message","opaque":"new native bytes"}\n' >> "$session"
printf '{"type":"session","version":3,"id":"%s","cwd":"%s"}\n' "$id" "$cwd"
printf '{"type":"agent_start"}\n{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"synthetic Pi output"}]}}\n{"type":"agent_end","willRetry":false}\n{"type":"agent_settled","aborted":false}\n'
`

type pinnedRestore struct{ raw []byte }

func (r pinnedRestore) Files(dir string) error {
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pinned-original.jsonl"), r.raw, 0600)
}

func (pinnedRestore) NativeDatabase(string) error {
	return fmt.Errorf("not a native database mechanism")
}

func TestTextTurnKeepsPrivateConfigurationPromptAndPinnedHistory(t *testing.T) {
	for _, name := range []string{"AGENTMOOR_TOKEN", "AGENTMOOR_POSTGRES_DSN", "AWS_SECRET_ACCESS_KEY", "KUBECONFIG"} {
		t.Setenv(name, "must-not-reach-Pi")
	}
	t.Setenv("OPENAI_API_KEY", "!synthetic-key-is-data")
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:12345/v1")
	t.Setenv("PI_MODEL", "synthetic-model")
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "pi")
	if err := os.WriteFile(exe, []byte(fakePi), 0700); err != nil {
		t.Fatal(err)
	}
	firstHome := t.TempDir()
	spec := task.Spec{Instruction: "private prompt", Input: "synthetic input", Output: "answer.txt"}
	result, err := New().ExecuteTask(t.Context(), task.Environment{Executable: exe, Workspace: work, Home: firstHome}, spec)
	if err != nil || result.Text != "synthetic Pi output" || !nativeID(result.SessionID) || result.HistoryDir != filepath.Join(firstHome, ".pi", "agent", "sessions") {
		t.Fatal("new text turn failed", result, err)
	}
	prompt, err := os.ReadFile(filepath.Join(firstHome, "prompt"))
	if err != nil || !bytes.Equal(prompt, spec.Prompt()) {
		t.Fatal("prompt did not arrive only through stdin", err)
	}
	args, err := os.ReadFile(filepath.Join(firstHome, "args"))
	if err != nil || bytes.Contains(args, []byte(spec.Instruction)) || bytes.Contains(args, []byte("!synthetic-key-is-data")) {
		t.Fatal("prompt or model key leaked to argv", err)
	}
	for _, flag := range []string{"--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-context-files", "--no-approve", "--offline"} {
		if !strings.Contains(string(args), flag+"\n") {
			t.Fatal("missing text-only startup restriction", flag)
		}
	}
	config, err := os.ReadFile(filepath.Join(firstHome, ".pi", "agent", "models.json"))
	if err != nil || !bytes.Contains(config, []byte("$OPENAI_API_KEY")) || bytes.Contains(config, []byte("!synthetic-key-is-data")) {
		t.Fatal("model configuration did not preserve key-as-environment data", err)
	}
	raw := []byte(headerJSON(t, result.SessionID, work) + "{\"type\":\"message\",\"opaque\":true}\n")
	secondHome := t.TempDir()
	resumed, err := New().ContinueTask(t.Context(), task.Environment{Executable: exe, Workspace: work, Home: secondHome}, result.SessionID, "follow up privately", pinnedRestore{raw: raw})
	if err != nil || resumed.SessionID != result.SessionID || resumed.Text != result.Text {
		t.Fatal("did not continue the pinned native ID", resumed, err)
	}
	after, err := os.ReadFile(filepath.Join(resumed.HistoryDir, "pinned-original.jsonl"))
	if err != nil || !bytes.HasPrefix(after, raw) {
		t.Fatal("continuation did not preserve the original native transcript", err)
	}
	secondArgs, err := os.ReadFile(filepath.Join(secondHome, "args"))
	if err != nil || !bytes.Contains(secondArgs, []byte("--session\n")) || bytes.Contains(secondArgs, []byte("--session-id\n")) {
		t.Fatal("continuation selected a fresh session instead of the original file", err)
	}
}
