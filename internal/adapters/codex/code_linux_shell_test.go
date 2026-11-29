package codex

import (
	"encoding/json"
	"strings"
	"testing"
)

func codeLinuxShellFixture(t *testing.T) ([]byte, []byte, codeFormat) {
	t.Helper()
	return codeUnitFixtureAt(t, "code-linux-synthetic", "round-0")
}

func TestCodeLinuxObservedBashPathPreservesActualArgv(t *testing.T) {
	raw, stdout, format := codeLinuxShellFixture(t)
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
	if err != nil {
		t.Fatal(err)
	}
	last := proof.Turns[0]
	if err = verifyCodeJournal(proof, codeJournal{}, trace, last.Prompt, last.CWD, "/synthetic/code-linux/home-0"); err != nil {
		t.Fatal(err)
	}
	var executions []codeAction
	for _, action := range last.Actions {
		if action.Kind == "exec" {
			executions = append(executions, action)
			if action.Argv[0] != "/usr/bin/bash" {
				t.Fatal("actual argv was normalized in the receipt")
			}
		}
	}
	if len(executions) != 3 || last.DefaultShell != "/bin/bash" || executions[0].Argv[1] != "-lc" || executions[1].Argv[1] != "-c" || executions[1].ExitCode != 1 || executions[2].ExitCode != 0 {
		t.Fatal("fixture did not retain native defaults and repair after test failure")
	}
	if _, err = parseCodeJournal(t.Context(), raw, trace.ID, "gpt-5.5", "operator"); err == nil {
		t.Fatal("production accepted synthetic bundled instruction hashes")
	}
}

func TestCodeLinuxBashAliasCannotChangeWorldOrArguments(t *testing.T) {
	raw, stdout, format := codeLinuxShellFixture(t)
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format); err != nil {
		t.Fatal("invalid baseline", err)
	}
	for _, scenario := range []string{"unknown-path", "uncaptured-usr-zsh", "noncanonical-path", "wrong-login", "wrong-command", "explicit-usr-shell", "zsh-world-with-explicit-bash"} {
		t.Run(scenario, func(t *testing.T) {
			rows := codeUnitRows(raw)
			for _, row := range rows {
				p := codeUnitPayload(row)
				if scenario == "zsh-world-with-explicit-bash" {
					if row["type"] == "world_state" {
						state := p["state"].(map[string]any)
						if environments, ok := state["environments"].(map[string]any); ok {
							environments["environments"].(map[string]any)["local"].(map[string]any)["shell"] = "zsh"
						}
					}
					if row["type"] == "response_item" && p["role"] == "user" {
						for _, part := range p["content"].([]any) {
							o := part.(map[string]any)
							o["text"] = strings.ReplaceAll(o["text"].(string), "<shell>bash</shell>", "<shell>zsh</shell>")
						}
					}
				}
				if p["type"] == "function_call" && (scenario == "explicit-usr-shell" || scenario == "zsh-world-with-explicit-bash") {
					var args map[string]any
					if err := json.Unmarshal([]byte(p["arguments"].(string)), &args); err != nil {
						t.Fatal(err)
					}
					args["shell"] = "/bin/bash"
					if scenario == "explicit-usr-shell" {
						args["shell"] = "/usr/bin/bash"
					}
					p["arguments"] = string(mustCodeJSON(args))
					if scenario == "explicit-usr-shell" {
						break
					}
				}
				item, _ := p["item"].(map[string]any)
				if item["type"] != "CommandExecution" || scenario == "zsh-world-with-explicit-bash" {
					continue
				}
				argv := item["command"].([]any)
				switch scenario {
				case "unknown-path":
					argv[0] = "/host/bash"
				case "uncaptured-usr-zsh":
					argv[0] = "/usr/bin/zsh"
				case "noncanonical-path":
					argv[0] = "/usr/bin/../bin/bash"
				case "wrong-login":
					argv[1] = "-c"
				case "wrong-command":
					argv[2] = "printf forged"
				}
				break
			}
			if _, err := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), trace.ID, "gpt-5.5", "operator", format); err == nil {
				t.Fatal("accepted unobserved shell path, world or arguments")
			}
		})
	}
}

func TestCodeLinuxBashAliasStillRequiresExactStdoutArgv(t *testing.T) {
	raw, stdout, format := codeLinuxShellFixture(t)
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
	if err != nil {
		t.Fatal(err)
	}
	changed := []byte(strings.ReplaceAll(string(stdout), "/usr/bin/bash", "/bin/bash"))
	trace, err = parseCodeStdout(changed)
	if err != nil {
		t.Fatal("valid display-only alias control", err)
	}
	last := proof.Turns[0]
	if err = verifyCodeJournal(proof, codeJournal{}, trace, last.Prompt, last.CWD, "/synthetic/code-linux/home-0"); err == nil {
		t.Fatal("stdout alias hid different actual argv from durable evidence")
	}
}
