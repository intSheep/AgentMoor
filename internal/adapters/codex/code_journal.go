package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

type codeAction struct {
	CallID         string      `json:"call_id"`
	Kind           string      `json:"kind"`
	Argv           []string    `json:"argv,omitempty"`
	CWD            string      `json:"cwd"`
	ExitCode       int         `json:"exit_code"`
	Status         string      `json:"status"`
	Output         codeContent `json:"output"`
	Changes        []string    `json:"changes,omitempty"`
	output         string
	arguments      json.RawMessage
	patch          string
	item, returned bool
}
type codeTurn struct {
	environmentChanged                                           bool
	Reasoning                                                    []codeReasoning
	reasonReady                                                  bool
	Views                                                        []codeOutputView
	projection                                                   *codeMessageProjection
	ID, CWD, Prompt, Text, environment, projectedText, SkillRoot string
	DefaultShell                                                 string
	Actions                                                      []codeAction
	done, context, userItem, envContext, skillContext            bool
}
type codeJournal struct {
	Raw   []byte
	ID    string
	Turns []codeTurn
}

func codeKeys(o map[string]json.RawMessage, known ...string) bool {
	for k := range o {
		found := false
		for _, key := range known {
			found = found || k == key
		}
		if !found {
			return false
		}
	}
	return true
}
func codeEqual(o map[string]json.RawMessage, k, want string) bool {
	v, e := codeString(o, k)
	return e == nil && v == want
}
func codeArray(raw []byte) ([]json.RawMessage, error) {
	var a []json.RawMessage
	if len(raw) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &a) != nil {
		return nil, fmt.Errorf("code array required")
	}
	return a, nil
}
func codeSame(a, b []byte) bool {
	var x, y any
	aa := json.NewDecoder(bytes.NewReader(a))
	aa.UseNumber()
	bb := json.NewDecoder(bytes.NewReader(b))
	bb.UseNumber()
	return aa.Decode(&x) == nil && bb.Decode(&y) == nil && reflect.DeepEqual(x, y)
}
func codeInt(o map[string]json.RawMessage, k string) (int64, error) {
	var n int64
	if json.Unmarshal(o[k], &n) != nil {
		return 0, fmt.Errorf("invalid code integer %s", k)
	}
	return n, nil
}
func codePath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsAny(p, "\x00\r\n")
}
func readCodeSession(ctx context.Context, dir, id string) ([]byte, error) {
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	var raw []byte
	count := 0
	e = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		count++
		if count > 16 {
			return fmt.Errorf("code session has extra native entries")
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(d.Name(), "rollout-") || !strings.HasSuffix(d.Name(), "-"+id+".jsonl") || raw != nil {
			return fmt.Errorf("code requires only its original selected rollout")
		}
		b, err := codeRead(root, name, 8<<20)
		if err != nil {
			return err
		}
		raw = b
		return nil
	})
	if e != nil || len(raw) == 0 {
		return nil, fmt.Errorf("code original rollout unavailable: %w", e)
	}
	return raw, nil
}

func parseCodeJournal(ctx context.Context, raw []byte, id, model, provider string) (codeJournal, error) {
	return parseCodeJournalWithFormat(ctx, raw, id, model, provider, fixedCodeFormat())
}

func parseCodeJournalWithFormat(ctx context.Context, raw []byte, id, model, provider string, format codeFormat) (codeJournal, error) {
	bad := func(reason string) (codeJournal, error) {
		return codeJournal{}, fmt.Errorf("Codex code journal: %s", reason)
	}
	if len(raw) == 0 || len(raw) > 8<<20 || raw[len(raw)-1] != '\n' {
		return bad("incomplete original bytes")
	}
	proof := codeJournal{Raw: bytes.Clone(raw), ID: id}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	rows := 0
	var history, sampled, inputOrder int64
	seen := map[string]bool{}
	calls := map[string]bool{}
	permission := false
	var state map[string]json.RawMessage
	current := func() *codeTurn {
		if len(proof.Turns) == 0 {
			return nil
		}
		return &proof.Turns[len(proof.Turns)-1]
	}
	for scanner.Scan() {
		if ctx.Err() != nil {
			return proof, ctx.Err()
		}
		rows++
		line := scanner.Bytes()
		if codeUnique(line) != nil {
			return bad("duplicate or malformed native JSON")
		}
		o, e := codeObject(line)
		if e != nil || !codeKeys(o, "timestamp", "type", "payload", "ordinal", "metadata") {
			return bad("unknown outer record")
		}
		ordinal, oe := codeInt(o, "ordinal")
		if oe != nil || ordinal != int64(rows-1) {
			return bad("original ordinal rewound or skipped")
		}
		stamp, e := codeString(o, "timestamp")
		if e != nil {
			return bad("missing timestamp")
		}
		if _, e = time.Parse(time.RFC3339Nano, stamp); e != nil {
			return bad("invalid timestamp")
		}
		kind, e := codeString(o, "type")
		if e != nil {
			return bad("missing row kind")
		}
		p, e := codeObject(o["payload"])
		if e != nil {
			return bad("missing native payload")
		}
		if rows == 1 && kind != "session_meta" {
			return bad("original header missing")
		}
		switch kind {
		case "session_meta":
			if rows != 1 || !codeKeys(p, "account_scoped", "session_id", "id", "timestamp", "cwd", "runtime_workspace_roots", "originator", "cli_version", "source", "thread_source", "model_provider", "base_instructions", "history_mode", "context_window") || !codeEqual(p, "id", id) || !codeEqual(p, "session_id", id) || !codeEqual(p, "cli_version", "0.171.0-alpha.13") || !codeEqual(p, "originator", "codex_exec") || !codeEqual(p, "source", "exec") || !codeEqual(p, "thread_source", "user") || !codeEqual(p, "model_provider", provider) {
				return bad("native identity or profile changed")
			}
			window, e := codeObject(p["context_window"])
			windowID, _ := codeString(window, "window_id")
			if e != nil || !codeKeys(window, "window_id") || !sessionfile.UUID(windowID) || !codeSame(p["account_scoped"], []byte(`true`)) || !codeEqual(p, "history_mode", "paginated") {
				return bad("unsupported native history mode or window")
			}
			cwd, _ := codeString(p, "cwd")
			if !codePath(cwd) || !codeSame(p["runtime_workspace_roots"], mustCodeJSON([]string{cwd})) {
				return bad("invalid original workspace")
			}
			b, e := codeObject(p["base_instructions"])
			if e != nil || !codeKeys(b, "text", "provenance") {
				return bad("unknown base instructions")
			}
			text, _ := codeString(b, "text")
			if !codeSame(b["provenance"], mustCodeJSON(map[string]string{"type": "model", "model": model})) {
				return bad("unverified base-instruction provenance")
			}
			if codeDigest([]byte(text)).SHA256 != format.Base {
				return bad("unverified native base instructions")
			}
		case "event_msg":
			subtype, _ := codeString(p, "type")
			if subtype == "task_started" {
				if !codeKeys(p, "type", "turn_attribution", "turn_id", "root_turn_id", "started_at", "model_context_window", "collaboration_mode_kind") || current() != nil && !current().done {
					return bad("extra or unfinished turn")
				}
				tid, _ := codeString(p, "turn_id")
				if !sessionfile.UUID(tid) || seen[tid] || !codeEqual(p, "root_turn_id", tid) {
					return bad("foreign or duplicate turn")
				}
				at, e := codeObject(p["turn_attribution"])
				if e != nil || !codeKeys(at, "turn_id", "turn_trigger", "parent_turn_id", "initiating_agent_path", "root_turn_id") || !codeEqual(at, "turn_id", tid) || !codeEqual(at, "root_turn_id", tid) || !codeEqual(at, "turn_trigger", "exec") || !bytes.Equal(at["parent_turn_id"], []byte("null")) || !bytes.Equal(at["initiating_agent_path"], []byte("null")) {
					return bad("unapproved child turn")
				}
				seen[tid] = true
				proof.Turns = append(proof.Turns, codeTurn{ID: tid})
				continue
			}
			t := current()
			if t == nil {
				return bad("event outside a turn")
			}
			switch subtype {
			case "thread_settings_applied":
				if !codeEqual(p, "thread_id", id) || !codeKeys(p, "type", "thread_id", "thread_settings") || checkCodeSettings(p["thread_settings"], model, provider, t) != nil {
					return bad("native settings changed")
				}
			case "item_completed":
				if t.done || !codeKeys(p, "type", "thread_id", "turn_id", "item", "started_at_ms", "completed_at_ms") || !codeEqual(p, "thread_id", id) || !codeEqual(p, "turn_id", t.ID) {
					return bad("foreign completed item")
				}
				start, e := codeInt(p, "started_at_ms")
				end, ee := codeInt(p, "completed_at_ms")
				if e != nil || ee != nil || start < 0 || end < start {
					return bad("invalid item timing")
				}
				if e = codeCompletedItem(t, p["item"]); e != nil {
					return bad(e.Error())
				}
			case "task_complete":
				if t.done || t.reasonReady || !t.context || !t.userItem || t.Prompt == "" || t.Text == "" || len(t.Actions) == 0 || !codeKeys(p, "type", "root_turn_id", "turn_id", "last_agent_message", "started_at", "completed_at", "duration_ms", "time_to_first_token_ms") || !codeEqual(p, "turn_id", t.ID) || !codeEqual(p, "root_turn_id", t.ID) || !codeEqual(p, "last_agent_message", t.Text) {
					return bad("incomplete current terminal")
				}
				for _, a := range t.Actions {
					if !a.item || !a.returned {
						return bad("unfinished native tool")
					}
				}
				t.done = true
			case "token_count":
				if !codeKeys(p, "type", "info", "rate_limits") {
					return bad("unsupported token metadata")
				}
			default:
				return bad("unsupported native control " + subtype)
			}
		case "turn_context":
			t := current()
			if t == nil || t.context || t.done || !codeKeys(p, "turn_id", "root_turn_id", "disabled_plugin_ids", "cwd", "approval_policy", "approvals_reviewer", "permission_profile", "model", "comp_hash", "collaboration_mode", "multi_agent_version", "realtime_active", "summary", "sandbox_policy") || !codeEqual(p, "turn_id", t.ID) || !codeEqual(p, "root_turn_id", t.ID) || !codeEqual(p, "model", model) || !codeEqual(p, "approval_policy", "never") || !codeEqual(p, "approvals_reviewer", "user") || !codeEqual(p, "multi_agent_version", "disabled") || !codeSame(p["permission_profile"], []byte(`{"type":"disabled"}`)) || !codeSame(p["sandbox_policy"], []byte(`{"type":"danger-full-access"}`)) || !codeSame(p["disabled_plugin_ids"], []byte(`[]`)) || !codeSame(p["realtime_active"], []byte(`false`)) {
				return bad("code native permission or model changed")
			}
			cwd, _ := codeString(p, "cwd")
			if !codePath(cwd) || !permission || !t.skillContext || checkCodeWorldWithFormat(state, cwd, model, format) != nil {
				return bad("unverified effective native context")
			}
			if t.envContext {
				if t.environment != codeExpectedEnvironment(state, cwd) {
					return bad("native environment projection differs from effective context")
				}
			} else {
				if len(proof.Turns) < 2 || t.environmentChanged {
					return bad("native environment context missing")
				}
				previous := proof.Turns[len(proof.Turns)-2]
				if !previous.done || !previous.context || previous.CWD != cwd {
					return bad("cannot inherit environment after changing native workspace")
				}
			}
			host, _ := codeObject(state["host_skills"])
			body, _ := codeString(host, "body")
			worldRoot, re := codeInstructionRoot(body)
			if re != nil || worldRoot != t.SkillRoot {
				return bad("native builtin roots differ between effective and printed context")
			}
			t.CWD = cwd
			environments, _ := codeObject(state["environments"])
			locals, _ := codeObject(environments["environments"])
			local, _ := codeObject(locals["local"])
			shell, _ := codeString(local, "shell")
			// checkCodeWorldWithFormat already closed this value to bash/zsh.
			t.DefaultShell = "/bin/" + shell
			t.context = true
		case "world_state":
			if current() == nil || current().done || current().context || !codeKeys(p, "full", "state") {
				return bad("misplaced world state")
			}
			s, e := codeObject(p["state"])
			if e != nil {
				return bad("unknown world state")
			}
			if _, changed := s["environments"]; changed {
				current().environmentChanged = true
			}
			if codeSame(p["full"], []byte("true")) {
				if state != nil {
					return bad("replaced original effective context")
				}
				state = s
			} else if codeSame(p["full"], []byte("false")) && state != nil {
				if !codeKeys(s, "environments", "host_skills") {
					return bad("unsupported native context patch")
				}
				if mergeCodeWorld(state, s) != nil {
					return bad("unsupported native context delta")
				}
			} else {
				return bad("invalid native context transition")
			}
		case "response_item":
			t := current()
			if t == nil || t.done {
				return bad("response outside current live turn")
			}
			responseID, _ := codeString(p, "id")
			if responseID == "" || seen[responseID] {
				return bad("native response identity duplicated or absent")
			}
			seen[responseID] = true
			if checkCodeMetadata(o["metadata"], p, t, &history, &sampled, &inputOrder, seen) != nil {
				return bad("invalid effective native history metadata")
			}
			meta, e := codeObject(p["internal_chat_message_metadata_passthrough"])
			if e != nil || !codeEqual(meta, "turn_id", t.ID) {
				return bad("response lost turn identity")
			}
			sub, _ := codeString(p, "type")
			switch sub {
			case "message":
				if e = codeMessageWithFormat(t, p, meta, &permission, format); e != nil {
					return bad(e.Error())
				}
			case "reasoning":
				if e = codeReasoningResponse(t, p); e != nil {
					return bad(e.Error())
				}
			case "function_call", "custom_tool_call":
				if !t.context || !t.userItem || t.Text != "" || t.projectedText != "" || t.projection != nil || len(t.Actions) > 0 && (!t.Actions[len(t.Actions)-1].item || !t.Actions[len(t.Actions)-1].returned) {
					return bad("native tool ordering changed")
				}
				cid, _ := codeString(p, "call_id")
				if cid == "" || calls[cid] || !codeEqual(p, "status", "completed") {
					return bad("native call duplicated or incomplete")
				}
				t.reasonReady = false
				calls[cid] = true
				a := codeAction{CallID: cid, CWD: "."}
				if sub == "function_call" {
					if !codeKeys(p, "type", "status", "id", "name", "arguments", "call_id", "internal_chat_message_metadata_passthrough") || !codeEqual(p, "name", "exec_command") {
						return bad("unapproved code tool")
					}
					args, _ := codeString(p, "arguments")
					if codeUnique([]byte(args)) != nil {
						return bad("invalid exec arguments")
					}
					a.arguments = json.RawMessage(args)
					a.Kind = "exec"
				} else {
					if !codeKeys(p, "type", "status", "id", "name", "input", "call_id", "internal_chat_message_metadata_passthrough") || !codeEqual(p, "name", "apply_patch") {
						return bad("unapproved custom code tool")
					}
					a.Kind = "patch"
					a.patch, _ = codeString(p, "input")
					if !strings.HasPrefix(a.patch, "*** Begin Patch\n") || !strings.HasSuffix(a.patch, "*** End Patch\n") {
						return bad("incomplete native patch")
					}
				}
				t.Actions = append(t.Actions, a)
			case "function_call_output", "custom_tool_call_output":
				if len(t.Actions) == 0 {
					return bad("orphan tool result")
				}
				a := &t.Actions[len(t.Actions)-1]
				if a.returned || !a.item || !codeKeys(p, "type", "id", "call_id", "output", "internal_chat_message_metadata_passthrough") || !codeEqual(p, "call_id", a.CallID) || (sub == "function_call_output") != (a.Kind == "exec") {
					return bad("mismatched native tool result")
				}
				result, _ := codeString(p, "output")
				if checkCodeToolOutput(*a, result) != nil {
					return bad("native structured/output evidence differs")
				}
				a.returned = true
			default:
				return bad("unsupported response item " + sub)
			}
		case "token_usage_record":
			t := current()
			if t == nil || !codeKeys(p, "thread_id", "turn_id", "session_id", "root_turn_id", "response_id", "usage", "turn_token_usage", "thread_token_usage") || !codeEqual(p, "thread_id", id) || !codeEqual(p, "session_id", id) || !codeEqual(p, "turn_id", t.ID) || !codeEqual(p, "root_turn_id", t.ID) {
				return bad("foreign usage evidence")
			}
		default:
			return bad("unsupported journal row " + kind)
		}
	}
	if scanner.Err() != nil || current() == nil || !current().done {
		return bad("missing complete turn")
	}
	return proof, nil
}
func mustCodeJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func verifyCodeJournal(after, before codeJournal, trace codeTrace, prompt, work, home string) error {
	if len(after.Turns) == 0 || before.Raw == nil && len(after.Turns) != 1 || before.Raw != nil && (len(after.Turns) != len(before.Turns)+1 || len(after.Raw) <= len(before.Raw) || !bytes.HasPrefix(after.Raw, before.Raw)) {
		return fmt.Errorf("code did not append exactly one turn to original bytes")
	}
	t := after.Turns[len(after.Turns)-1]
	if t.SkillRoot != filepath.Join(home, ".codex", "skills", ".system") {
		return fmt.Errorf("current native builtin skill root differs from assigned HOME")
	}
	if t.CWD != work || t.Prompt != prompt || t.Text != trace.Text || after.ID != trace.ID || len(t.Actions) != len(trace.Actions) {
		return fmt.Errorf("code current native question or result differs")
	}
	for _, r := range t.Reasoning {
		if !r.complete {
			return fmt.Errorf("incomplete native reasoning")
		}
	}
	if !reflect.DeepEqual(t.Views, trace.Views) {
		return fmt.Errorf("native message/reasoning stdout order or text differs")
	}
	for i, a := range t.Actions {
		b := trace.Actions[i]
		if a.Kind == "patch" {
			normalized := make([]string, 0, len(b.Changes))
			for _, p := range b.Changes {
				if !strings.HasPrefix(p, work+string(filepath.Separator)) {
					return fmt.Errorf("stdout patch escaped current workspace")
				}
				normalized = append(normalized, filepath.ToSlash(strings.TrimPrefix(p, work+string(filepath.Separator))))
			}
			b.Changes = normalized
			// stdout file_change has no output field; its paths/status are compared here.
		}
		if a.Kind != b.Kind || a.Status != b.Status || a.ExitCode != b.ExitCode || (a.Kind == "exec" && a.Output != b.Output) || !reflect.DeepEqual(a.Changes, b.Changes) || (a.Kind == "exec" && !reflect.DeepEqual(a.Argv, b.Argv)) {
			return fmt.Errorf("code stdout differs from original durable execution")
		}
	}
	return nil
}
func codeCommandPath(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "file" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || !codePath(u.Path) {
		return "", fmt.Errorf("invalid native command cwd")
	}
	return u.Path, nil
}
