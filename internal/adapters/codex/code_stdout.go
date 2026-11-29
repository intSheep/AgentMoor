package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

type codeTrace struct {
	Views    []codeOutputView
	ID, Text string
	Actions  []codeAction
}

func parseCodeStdout(raw []byte) (codeTrace, error) {
	bad := func() (codeTrace, error) { return codeTrace{}, fmt.Errorf("invalid or incomplete Codex code stdout") }
	if len(raw) == 0 || len(raw) > 2<<20 || raw[len(raw)-1] != '\n' {
		return bad()
	}
	scan := bufio.NewScanner(bytes.NewReader(raw))
	scan.Buffer(make([]byte, 4096), 2<<20)
	trace := codeTrace{}
	started, done := false, false
	pending := ""
	var opening map[string]json.RawMessage
	seen := map[string]bool{}
	for scan.Scan() {
		if done || codeUnique(scan.Bytes()) != nil {
			return bad()
		}
		o, e := codeObject(scan.Bytes())
		if e != nil {
			return bad()
		}
		kind, _ := codeString(o, "type")
		switch kind {
		case "thread.started":
			if started || trace.ID != "" || !codeKeys(o, "type", "thread_id") {
				return bad()
			}
			trace.ID, _ = codeString(o, "thread_id")
			if !sessionfile.UUID(trace.ID) {
				return bad()
			}
		case "turn.started":
			if started || trace.ID == "" || !codeKeys(o, "type") {
				return bad()
			}
			started = true
		case "item.started", "item.completed":
			if !started || !codeKeys(o, "type", "item") {
				return bad()
			}
			p, e := codeObject(o["item"])
			if e != nil {
				return bad()
			}
			id, _ := codeString(p, "id")
			typ, _ := codeString(p, "type")
			if id != fmt.Sprintf("item_%d", len(seen)) {
				return bad()
			}
			if typ == "reasoning" {
				if kind != "item.completed" || pending != "" || seen[id] || !codeKeys(p, "id", "type", "text") {
					return bad()
				}
				text, e := codeString(p, "text")
				if e != nil || text == "" || len(text) > 128<<10 {
					return bad()
				}
				trace.Views = append(trace.Views, codeOutputView{Kind: "reasoning", Text: text, At: len(trace.Actions)})
				seen[id] = true
				continue
			}
			if typ == "agent_message" {
				if kind != "item.completed" || pending != "" || seen[id] || !codeKeys(p, "id", "type", "text") {
					return bad()
				}
				trace.Text, _ = codeString(p, "text")
				if strings.TrimSpace(trace.Text) == "" {
					return bad()
				}
				trace.Views = append(trace.Views, codeOutputView{Kind: "agent_message", Text: trace.Text, At: len(trace.Actions)})
				seen[id] = true
				continue
			}
			if typ != "command_execution" && typ != "file_change" {
				return bad()
			}
			if kind == "item.started" {
				if pending != "" || seen[id] || !codeEqual(p, "status", "in_progress") {
					return bad()
				}
				pending = id
				opening = p
				continue
			}
			if pending != id || seen[id] || !codeEqual(opening, "type", typ) {
				return bad()
			}
			a := codeAction{CWD: ".", Status: "completed"}
			if typ == "command_execution" {
				if !codeKeys(p, "id", "type", "command", "aggregated_output", "exit_code", "status") || !codeKeys(opening, "id", "type", "command", "aggregated_output", "exit_code", "status") || !codeEqual(opening, "aggregated_output", "") || !codeSame(opening["exit_code"], []byte(`null`)) || !codeSame(opening["command"], p["command"]) {
					return bad()
				}
				cmd, _ := codeString(p, "command")
				a.Argv, e = codeWords(cmd)
				if e != nil || len(a.Argv) != 3 || (a.Argv[0] != "/bin/bash" && a.Argv[0] != "/bin/zsh" && a.Argv[0] != "/usr/bin/bash") || (a.Argv[1] != "-c" && a.Argv[1] != "-lc") {
					return bad()
				}
				n, e := codeInt(p, "exit_code")
				if e != nil || n < 0 || n > 255 {
					return bad()
				}
				a.ExitCode = int(n)
				a.Status, _ = codeString(p, "status")
				if n == 0 && a.Status != "completed" || n != 0 && a.Status != "failed" {
					return bad()
				}
				out, e := codeString(p, "aggregated_output")
				if e != nil {
					return bad()
				}
				a.Kind = "exec"
				a.Output = codeDigest([]byte(out))
			} else {
				if !codeKeys(p, "id", "type", "changes", "status") || !codeKeys(opening, "id", "type", "changes", "status") || !codeEqual(p, "status", "completed") || !codeSame(p["changes"], opening["changes"]) {
					return bad()
				}
				changes, e := codeArray(p["changes"])
				if e != nil || len(changes) == 0 {
					return bad()
				}
				for _, v := range changes {
					change, e := codeObject(v)
					if e != nil || !codeKeys(change, "path", "kind") {
						return bad()
					}
					path, e := codeString(change, "path")
					kind, _ := codeString(change, "kind")
					if e != nil || !codePath(path) || (kind != "add" && kind != "update" && kind != "delete") {
						return bad()
					}
					a.Changes = append(a.Changes, path)
				}
				sort.Strings(a.Changes)
				a.Kind = "patch"
			}
			trace.Actions = append(trace.Actions, a)
			seen[id] = true
			pending = ""
			opening = nil
		case "turn.completed":
			if !started || pending != "" || trace.Text == "" || len(trace.Views) == 0 || trace.Views[len(trace.Views)-1].Kind != "agent_message" || trace.Views[len(trace.Views)-1].At != len(trace.Actions) || !codeKeys(o, "type", "usage") {
				return bad()
			}
			done = true
		default:
			return bad()
		}
	}
	if scan.Err() != nil || !done || len(trace.Actions) == 0 {
		return bad()
	}
	return trace, nil
}

var _ = reflect.DeepEqual
