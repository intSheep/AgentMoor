package codex

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type codeMessageProjection struct {
	ID, Phase, Text string
}

func codeShellMatches(actual, requested, world string) bool {
	// The fixed Linux CLI records the canonical bash path even when its
	// validated world or explicit tool arguments use /bin/bash. Keep the
	// original argv for the separate durable/stdout equality check.
	return actual == requested || actual == "/usr/bin/bash" && requested == "/bin/bash" && world == "/bin/bash"
}

func codeCompletedItem(t *codeTurn, raw []byte) error {
	bad := func() error { return fmt.Errorf("incomplete, failed or mismatched code item") }
	p, e := codeObject(raw)
	if e != nil {
		return e
	}
	kind, _ := codeString(p, "type")
	if kind == "Reasoning" {
		return codeReasoningItem(t, p)
	}
	if kind == "UserMessage" {
		if t.userItem || t.Prompt == "" || !codeKeys(p, "type", "id", "content") {
			return bad()
		}
		parts, e := codeArray(p["content"])
		if e != nil || len(parts) != 1 {
			return bad()
		}
		part, e := codeObject(parts[0])
		if e != nil || !codeKeys(part, "type", "text", "text_elements") || !codeEqual(part, "type", "text") || !codeEqual(part, "text", t.Prompt) || !codeSame(part["text_elements"], []byte(`[]`)) {
			return bad()
		}
		t.userItem = true
		return nil
	}
	if kind == "AgentMessage" {
		if !t.context || !t.userItem || t.Text != "" || t.projectedText != "" || t.projection != nil || !codeKeys(p, "type", "id", "content", "phase") {
			return bad()
		}
		phase := ""
		if p["phase"] != nil {
			phase, e = codeString(p, "phase")
			if e != nil || phase != "commentary" && phase != "final_answer" {
				return bad()
			}
		}
		// Only the observed commentary phase can precede native tools. A final
		// projection closes tool execution before its response_item arrives.
		if phase != "commentary" && len(t.Actions) == 0 {
			return bad()
		}
		for _, a := range t.Actions {
			if !a.item || !a.returned {
				return bad()
			}
		}
		for _, r := range t.Reasoning {
			if !r.complete {
				return bad()
			}
		}
		id, e := codeString(p, "id")
		if e != nil || id == "" {
			return bad()
		}
		parts, e := codeArray(p["content"])
		if e != nil || len(parts) != 1 {
			return bad()
		}
		part, e := codeObject(parts[0])
		if e != nil || !codeKeys(part, "type", "text") || !codeEqual(part, "type", "Text") {
			return bad()
		}
		text, e := codeString(part, "text")
		if e != nil || strings.TrimSpace(text) == "" {
			return bad()
		}
		t.projection = &codeMessageProjection{ID: id, Phase: phase, Text: text}
		if phase != "commentary" {
			t.projectedText = text
		}
		t.Views = append(t.Views, codeOutputView{Kind: "agent_message", Text: text, At: len(t.Actions)})
		return nil
	}
	if len(t.Actions) == 0 {
		return bad()
	}
	a := &t.Actions[len(t.Actions)-1]
	if a.item || a.returned || !codeEqual(p, "id", a.CallID) {
		return bad()
	}
	if kind == "CommandExecution" && a.Kind == "exec" {
		if !codeKeys(p, "type", "id", "process_id", "command", "cwd", "parsed_cmd", "source", "status", "aggregated_output", "exit_code", "duration") || !codeEqual(p, "source", "unified_exec_startup") {
			return bad()
		}
		var argv []string
		if json.Unmarshal(p["command"], &argv) != nil || len(argv) != 3 {
			return bad()
		}
		args, e := codeObject(a.arguments)
		if e != nil || !codeKeys(args, "cmd", "login", "shell", "max_output_tokens", "yield_time_ms", "workdir") || !codeEqual(args, "cmd", argv[2]) {
			return bad()
		}
		shell := t.DefaultShell
		if args["shell"] != nil {
			if !codeEqual(args, "shell", "/bin/bash") {
				return bad()
			}
			shell = "/bin/bash"
		}
		login := true
		if value := args["login"]; value != nil {
			if !codeSame(value, []byte(`true`)) && !codeSame(value, []byte(`false`)) {
				return bad()
			}
			login = codeSame(value, []byte(`true`))
		}
		option := "-c"
		if login {
			option = "-lc"
		}
		if (shell != "/bin/bash" && shell != "/bin/zsh") || !codeShellMatches(argv[0], shell, t.DefaultShell) || argv[1] != option {
			return bad()
		}
		for name, max := range map[string]int64{"max_output_tokens": 8192, "yield_time_ms": 10000} {
			if args[name] != nil {
				n, e := codeInt(args, name)
				if e != nil || n < 1 || n > max {
					return bad()
				}
			}
		}
		cwd, e := codeString(p, "cwd")
		if e != nil {
			return bad()
		}
		cwd, e = codeCommandPath(cwd)
		if e != nil || cwd != t.CWD {
			return bad()
		}
		if value, ok := args["workdir"]; ok {
			var w string
			if json.Unmarshal(value, &w) != nil || w != t.CWD {
				return bad()
			}
		}
		exit, e := codeInt(p, "exit_code")
		if e != nil || exit < 0 || exit > 255 {
			return bad()
		}
		status, _ := codeString(p, "status")
		if exit == 0 && status != "completed" || exit != 0 && status != "failed" {
			return bad()
		}
		out, e := codeString(p, "aggregated_output")
		if e != nil {
			return bad()
		}
		duration, e := codeObject(p["duration"])
		if e != nil || !codeKeys(duration, "secs", "nanos") {
			return bad()
		}
		secs, e := codeInt(duration, "secs")
		nanos, ee := codeInt(duration, "nanos")
		if e != nil || ee != nil || secs < 0 || nanos < 0 || nanos >= 1e9 {
			return bad()
		}
		a.Argv = argv
		a.ExitCode = int(exit)
		a.Status = status
		a.output = out
		a.Output = codeDigest([]byte(out))
		a.item = true
		return nil
	}
	if kind == "FileChange" && a.Kind == "patch" {
		if !codeKeys(p, "type", "id", "changes", "status", "stdout", "stderr") || !codeEqual(p, "status", "completed") || !codeEqual(p, "stderr", "") {
			return bad()
		}
		changes, e := codeObject(p["changes"])
		if e != nil || len(changes) == 0 {
			return bad()
		}
		for path, raw := range changes {
			if codePath(path) && !codeOutside(t.CWD, path) && path != t.CWD {
				rel, e := filepath.Rel(t.CWD, path)
				if e != nil || rel == "." || strings.HasPrefix(rel, "../") {
					return bad()
				}
				change, e := codeObject(raw)
				if e != nil || !codeKeys(change, "type", "unified_diff", "move_path", "content") {
					return bad()
				}
				typ, _ := codeString(change, "type")
				if typ != "add" && typ != "update" && typ != "delete" {
					return bad()
				}
				if move := change["move_path"]; move != nil && !codeSame(move, []byte(`null`)) {
					return bad()
				}
				if !strings.Contains(a.patch, " File: "+filepath.ToSlash(rel)+"\n") {
					return bad()
				}
				a.Changes = append(a.Changes, filepath.ToSlash(rel))
			} else {
				return bad()
			}
		}
		sort.Strings(a.Changes)
		a.output, _ = codeString(p, "stdout")
		a.Output = codeDigest([]byte(a.output))
		a.Status = "completed"
		a.item = true
		return nil
	}
	return bad()
}

var codeExecOutput = regexp.MustCompile(`(?s)^Chunk ID: [a-z0-9]+\nWall time: [0-9.]+ seconds\nProcess exited with code ([0-9]+)\nOriginal token count: [0-9]+\nOutput:\n(.*)$`)
var codePatchOutput = regexp.MustCompile(`(?s)^Exit code: 0\nWall time: [0-9.]+ seconds\nOutput:\n(.*)$`)

func checkCodeToolOutput(a codeAction, value string) error {
	if a.Kind == "exec" {
		m := codeExecOutput.FindStringSubmatch(value)
		if len(m) == 3 {
			n, _ := strconv.Atoi(m[1])
			if n == a.ExitCode && m[2] == a.output {
				return nil
			}
		}
	} else {
		m := codePatchOutput.FindStringSubmatch(value)
		if len(m) == 2 && m[1] == a.output {
			return nil
		}
	}
	return fmt.Errorf("code tool result differs from its actual structured item")
}
func codeWords(s string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	escaped, active := false, false
	for _, c := range s {
		if escaped {
			word.WriteRune(c)
			escaped = false
			active = true
			continue
		}
		if c == '\\' && quote != '\'' {
			escaped = true
			active = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				word.WriteRune(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			active = true
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' {
			if active {
				words = append(words, word.String())
				word.Reset()
				active = false
			}
			continue
		}
		word.WriteRune(c)
		active = true
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("unfinished native display quoting")
	}
	if active {
		words = append(words, word.String())
	}
	return words, nil
}

var _ = reflect.DeepEqual
