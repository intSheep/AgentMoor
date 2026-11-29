package codex

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCodeExecObservedDefaultsAndSameWorkspace(t *testing.T) {
	raw, stdout, format := codeUnitFixtureAt(t, "code-exec-synthetic", "round-0")
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
	if err != nil {
		t.Fatal(err)
	}
	last := proof.Turns[0]
	if err = verifyCodeJournal(proof, codeJournal{}, trace, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")); err != nil {
		t.Fatal(err)
	}
	first, _ := codeObject(last.Actions[0].arguments)
	second, _ := codeObject(last.Actions[1].arguments)
	if len(first) != 1 || first["cmd"] == nil || last.DefaultShell != "/bin/zsh" || last.Actions[0].Argv[0] != last.DefaultShell || last.Actions[0].Argv[1] != "-lc" || !codeEqual(second, "workdir", last.CWD) {
		t.Fatal("fixture did not preserve the observed native defaults/same-workspace arguments")
	}
}

func TestCodeExecOptionalFieldsRemainClosed(t *testing.T) {
	raw, stdout, format := codeUnitFixtureAt(t, "code-exec-synthetic", "round-0")
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format); err != nil {
		t.Fatal("invalid baseline", err)
	}
	cases := map[string]map[string]any{
		"cmd-null":           {"cmd": nil},
		"cmd-number":         {"cmd": 7},
		"shell-null":         {"shell": nil},
		"shell-unknown":      {"shell": "/bin/sh"},
		"shell-relative":     {"shell": "zsh"},
		"login-null":         {"login": nil},
		"login-string":       {"login": "true"},
		"login-number":       {"login": 0},
		"login-mismatch":     {"login": false},
		"tokens-null":        {"max_output_tokens": nil},
		"tokens-string":      {"max_output_tokens": "4000"},
		"tokens-fraction":    {"max_output_tokens": 1.5},
		"tokens-zero":        {"max_output_tokens": 0},
		"tokens-over-budget": {"max_output_tokens": 8193},
		"yield-null":         {"yield_time_ms": nil},
		"yield-string":       {"yield_time_ms": "1000"},
		"yield-fraction":     {"yield_time_ms": 1.5},
		"yield-zero":         {"yield_time_ms": 0},
		"yield-too-long":     {"yield_time_ms": 10001},
		"workdir-null":       {"workdir": nil},
		"workdir-number":     {"workdir": 1},
		"workdir-outside":    {"workdir": "/synthetic/foreign"},
		"workdir-subdir":     {"workdir": "/synthetic/code-exec/logical-work/src"},
		"workdir-relative":   {"workdir": "."},
		"unknown-argument":   {"timeout": 10},
	}
	for name, fields := range cases {
		t.Run(name, func(t *testing.T) {
			rows := codeUnitRows(raw)
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["type"] == "function_call" {
					var args map[string]any
					if err := json.Unmarshal([]byte(p["arguments"].(string)), &args); err != nil {
						t.Fatal(err)
					}
					for key, value := range fields {
						args[key] = value
					}
					p["arguments"] = string(mustCodeJSON(args))
					break
				}
			}
			if _, err := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), trace.ID, "gpt-5.5", "operator", format); err == nil {
				t.Fatal("accepted invalid optional exec argument")
			}
		})
	}
	for _, field := range []string{"missing-cmd", "default-shell-mismatch", "default-login-mismatch"} {
		t.Run(field, func(t *testing.T) {
			rows := codeUnitRows(raw)
			for _, row := range rows {
				p := codeUnitPayload(row)
				if field == "missing-cmd" && p["type"] == "function_call" {
					p["arguments"] = "{}"
					break
				}
				item, _ := p["item"].(map[string]any)
				if item["type"] == "CommandExecution" {
					argv := item["command"].([]any)
					if field == "default-shell-mismatch" {
						argv[0] = "/bin/bash"
					} else if field == "default-login-mismatch" {
						argv[1] = "-c"
					}
					break
				}
			}
			if _, err := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), trace.ID, "gpt-5.5", "operator", format); err == nil {
				t.Fatal("accepted missing cmd or command not bound to actual defaults")
			}
		})
	}
}
