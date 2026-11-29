package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/task"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "native-2.1.330", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func objects(t *testing.T, raw []byte) []object {
	t.Helper()
	var values []object
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
		value, err := decodeObject(line)
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	return values
}

func encodeRows(t *testing.T, rows []object) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func initIdentity(t *testing.T, raw []byte) (string, string, string) {
	t.Helper()
	for _, event := range objects(t, raw) {
		if event["subtype"] == "init" {
			return stringValue(event["session_id"]), stringValue(event["cwd"]), stringValue(event["model"])
		}
	}
	t.Fatal("missing captured init")
	return "", "", ""
}

func fixtureFile(work string, skill bool) *fileTurn {
	f := &fileTurn{result: "report.txt"}
	if skill {
		f.skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(filepath.Dir(work), "home", "pinned-plugin", "skills", "pinned-report", "SKILL.md")}}
	}
	return f
}

func capturedPrompt(rows []object, old int, skill bool) []byte {
	for _, row := range rows[old:] {
		if row["type"] != "user" {
			continue
		}
		text := stringValue(mapValue(row["message"])["content"])
		if !skill && text != "" {
			return []byte(text)
		}
		if skill && strings.Contains(text, "<command-args>") {
			args := strings.SplitN(strings.SplitN(text, "<command-args>", 2)[1], "</command-args>", 2)[0]
			return []byte("/agentmoor-pins:pinned-report " + args)
		}
	}
	return nil
}

func TestCapturedNativeSixRounds(t *testing.T) {
	for _, name := range []string{"file", "skill"} {
		t.Run(name, func(t *testing.T) {
			var previous []byte
			for round := range 3 {
				stdout := fixture(t, fmt.Sprintf("%s-%d-stdout.jsonl", name, round))
				raw := fixture(t, fmt.Sprintf("%s-%d-native.jsonl", name, round))
				id, work, model := initIdentity(t, stdout)
				file := fixtureFile(work, name == "skill")
				trace, err := parseTurn(stdout, id, work, model, file)
				if err != nil {
					t.Fatal(round, err)
				}
				rows, err := validateTranscript(raw, id)
				if err != nil {
					t.Fatal(round, err)
				}
				prompt := capturedPrompt(rows, bytes.Count(previous, []byte{'\n'}), name == "skill")
				if err := verifyTranscript(raw, rows, previous, trace, work, prompt, file); err != nil {
					t.Fatal(round, err)
				}
				previous = raw
			}
		})
	}
}

func TestNativeToolErrorCannotBeHiddenBySuccessfulTerminal(t *testing.T) {
	raw := fixture(t, "tool-error-stdout.jsonl")
	id, work, model := initIdentity(t, raw)
	last := objects(t, raw)
	if last[len(last)-1]["is_error"] != false || last[len(last)-1]["subtype"] != "success" {
		t.Fatal("negative capture lost the native false-success condition")
	}
	if _, err := parseTurn(raw, id, work, model, fixtureFile(work, false)); err == nil {
		t.Fatal("accepted real MCP failure hidden by final success")
	}
}

func TestRejectMalformedNativeEvents(t *testing.T) {
	tests := map[string]func([]object) []object{
		"wrong session": func(e []object) []object { e[len(e)-1]["session_id"] = uuid.NewString(); return e },
		"foreign subagent envelope": func(e []object) []object {
			for _, row := range e {
				if row["type"] == "assistant" || row["type"] == "user" {
					row["parent_tool_use_id"] = "foreign-parent"
				}
			}
			return e
		},
		"wrong terminal":       func(e []object) []object { e[len(e)-1]["stop_reason"] = "max_tokens"; return e },
		"interrupted terminal": func(e []object) []object { e[len(e)-1]["terminal_reason"] = "interrupted"; return e },
		"permission denied": func(e []object) []object {
			e[len(e)-1]["permission_denials"] = []any{object{"tool_name": "mcp__report__render"}}
			return e
		},
		"text mismatch":  func(e []object) []object { e[len(e)-1]["result"] = "invented"; return e },
		"trailing event": func(e []object) []object { return append(e, e[0]) },
		"missing result": func(e []object) []object { return e[:len(e)-1] },
		"extra tool": func(e []object) []object {
			for _, row := range e {
				if row["subtype"] == "init" {
					row["tools"] = []any{"mcp__report__render", "Bash"}
				}
			}
			return e
		},
		"foreign call": func(e []object) []object {
			for _, row := range e {
				if row["type"] == "assistant" {
					for _, v := range arrayValue(mapValue(row["message"])["content"]) {
						b := mapValue(v)
						if b["type"] == "tool_use" {
							b["name"] = "Bash"
						}
					}
				}
			}
			return e
		},
		"unmatched result": func(e []object) []object {
			for _, row := range e {
				if row["type"] == "user" {
					mapValue(arrayValue(mapValue(row["message"])["content"])[0])["tool_use_id"] = "foreign"
				}
			}
			return e
		},
		"omitted result": func(e []object) []object {
			var out []object
			for _, row := range e {
				if row["type"] != "user" {
					out = append(out, row)
				}
			}
			return out
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			raw := fixture(t, "file-0-stdout.jsonl")
			id, work, model := initIdentity(t, raw)
			if _, err := parseTurn(encodeRows(t, mutate(objects(t, raw))), id, work, model, fixtureFile(work, false)); err == nil {
				t.Fatal("accepted malformed events")
			}
		})
	}
}

func TestOriginalNativeHistoryRejectsDuplicateForeignAndTruncatedRows(t *testing.T) {
	tests := map[string]func([]object) []object{
		"duplicate message": func(r []object) []object {
			for _, x := range r {
				if x["type"] == "assistant" {
					return append(r, x)
				}
			}
			return r
		},
		"foreign session": func(r []object) []object { r[0]["sessionId"] = uuid.NewString(); return r },
		"foreign parent": func(r []object) []object {
			for _, x := range r {
				if x["type"] == "user" {
					x["parentUuid"] = uuid.NewString()
					break
				}
			}
			return r
		},
		"foreign version": func(r []object) []object {
			for _, x := range r {
				if x["type"] == "user" {
					x["version"] = "2.1.329"
					break
				}
			}
			return r
		},
		"duplicate call": func(r []object) []object {
			for _, x := range r {
				if x["type"] == "assistant" {
					for _, v := range arrayValue(mapValue(x["message"])["content"]) {
						if mapValue(v)["type"] == "tool_use" {
							x["uuid"] = uuid.NewString()
							return append(r, x)
						}
					}
				}
			}
			return r
		},
		"metadata only": func(r []object) []object { return r[:1] },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			stdout := fixture(t, "file-0-stdout.jsonl")
			id, _, _ := initIdentity(t, stdout)
			if _, err := validateTranscript(encodeRows(t, mutate(objects(t, fixture(t, "file-0-native.jsonl")))), id); err == nil {
				t.Fatal("accepted invalid original native history")
			}
		})
	}
	for _, raw := range [][]byte{nil, []byte(`{"type":"user"}`), []byte("{\"type\":\"user\",\"type\":\"assistant\"}\n")} {
		if _, err := validateTranscript(raw, uuid.NewString()); err == nil {
			t.Fatal("accepted incomplete or duplicate JSON")
		}
	}
}

func TestNativeHistoryPrefixAndCurrentMessageMustRemainUnchanged(t *testing.T) {
	stdout := fixture(t, "file-1-stdout.jsonl")
	raw := fixture(t, "file-1-native.jsonl")
	previous := fixture(t, "file-0-native.jsonl")
	id, work, model := initIdentity(t, stdout)
	file := fixtureFile(work, false)
	trace, err := parseTurn(stdout, id, work, model, file)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := validateTranscript(raw, id)
	if err != nil {
		t.Fatal(err)
	}
	prompt := capturedPrompt(rows, bytes.Count(previous, []byte{'\n'}), false)
	for _, changed := range [][]byte{bytes.Replace(raw, []byte(`"type":"atis-latch"`), []byte(`"type":"queue-operation"`), 1), raw[len(bytes.SplitN(raw, []byte{'\n'}, 2)[0])+1:]} {
		if err := verifyTranscript(changed, rows, previous, trace, work, prompt, file); err == nil {
			t.Fatal("accepted rewritten or lost original native bytes")
		}
	}
	for _, row := range rows {
		if m := mapValue(row["message"]); m != nil && trace.messages[stringValue(row["uuid"])] != nil {
			m["content"] = []any{object{"type": "text", "text": "forged persisted message"}}
			break
		}
	}
	if err := verifyTranscript(raw, rows, previous, trace, work, prompt, file); err == nil {
		t.Fatal("accepted stdout differing from current native message")
	}
}

func TestNativeTranscriptReadRejectsSymlinksAndOversizeWithoutChangingSource(t *testing.T) {
	dir := t.TempDir()
	id := uuid.NewString()
	source := filepath.Join(dir, "source")
	if err := os.WriteFile(source, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, id+".jsonl")
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readTranscript(link, id); err == nil {
		t.Fatal("accepted symlink")
	}
	path := filepath.Join(dir, "large.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxTranscriptBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := readTranscript(path, id); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("size error = %v", err)
	}
	info, _ := os.Stat(path)
	if info.Size() != maxTranscriptBytes+1 {
		t.Fatal("truncated original source")
	}
}

func TestUnreportedNativeAssistantAndSideBranchesAreRejected(t *testing.T) {
	for _, sidechain := range []bool{false, true} {
		t.Run(fmt.Sprintf("sidechain=%t", sidechain), func(t *testing.T) {
			stdout := fixture(t, "file-0-stdout.jsonl")
			id, work, model := initIdentity(t, stdout)
			file := fixtureFile(work, false)
			trace, err := parseTurn(stdout, id, work, model, file)
			if err != nil {
				t.Fatal(err)
			}
			original := fixture(t, "file-0-native.jsonl")
			rows := objects(t, original)
			var parent string
			for _, row := range rows {
				if row["uuid"] != nil {
					parent = stringValue(row["uuid"])
				}
			}
			extra := object{"type": "assistant", "sessionId": id, "cwd": work, "version": "2.1.330", "uuid": uuid.NewString(), "parentUuid": parent, "isSidechain": sidechain, "message": object{"role": "assistant", "model": model, "content": []any{object{"type": "text", "text": "Foreign branch"}}}}
			rows = append(rows, extra)
			raw := encodeRows(t, rows)
			if err := verifyTranscript(raw, rows, nil, trace, work, capturedPrompt(rows, 0, false), file); err == nil {
				t.Fatal("accepted native assistant absent from stdout")
			}
		})
	}
	raw := fixture(t, "file-0-native.jsonl")
	stdout := fixture(t, "file-0-stdout.jsonl")
	id, work, model := initIdentity(t, stdout)
	file := fixtureFile(work, false)
	trace, err := parseTurn(stdout, id, work, model, file)
	if err != nil {
		t.Fatal(err)
	}
	rows := objects(t, raw)
	var first string
	for _, row := range rows {
		if row["uuid"] != nil {
			if first == "" {
				first = stringValue(row["uuid"])
			} else if row["type"] == "assistant" {
				row["parentUuid"] = first
			}
		}
	}
	if err := verifyTranscript(encodeRows(t, rows), rows, nil, trace, work, capturedPrompt(rows, 0, false), file); err == nil {
		t.Fatal("accepted a non-tip parent in the main transcript")
	}
}
