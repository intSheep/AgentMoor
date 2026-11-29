package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "native-1.19.6", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func capturedFile(skill bool, round int) *fileTurn {
	f := &fileTurn{}
	if skill {
		f.skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: "/synthetic/opencode/skill-" + string(rune('0'+round)) + "/home/pins/pinned-report/SKILL.md"}}
	}
	return f
}

func exportFixture(t *testing.T, name string) nativeExport {
	t.Helper()
	object, err := jsonObject(fixture(t, name))
	if err != nil {
		t.Fatal(err)
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(object["messages"], &messages); err != nil {
		t.Fatal(err)
	}
	return nativeExport{messages: messages}
}

func TestRealFileAndSkillEventsMatchRawExportsAcrossTwoRestores(t *testing.T) {
	for _, mode := range []string{"file", "skill"} {
		var previous nativeExport
		var session string
		for round, operation := range []string{"produce", "revise", "audit"} {
			name := mode + "-" + string(rune('0'+round)) + "-"
			trace, err := parseNativeTurn(fixture(t, name+"stdout.jsonl"), session, capturedFile(mode == "skill", round))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if trace.text != "done" {
				t.Fatal("lost final native answer")
			}
			current := exportFixture(t, name+"export.json")
			prompt := "Run " + operation + " synthetic report using "
			if mode == "skill" {
				prompt += "skill-native pinned-report and then "
			}
			prompt += "report_render."
			if err := verifyExport(current, previous, trace, []byte(prompt), "/synthetic/opencode/"+mode+"-"+string(rune('0'+round))+"/work", true); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			session, previous = trace.id, current
		}
	}
}

func TestFileTurnRejectsIncompleteOrAmbiguousNativeEvents(t *testing.T) {
	raw := string(fixture(t, "skill-0-stdout.jsonl"))
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	mutate := func(index int, change func(map[string]any)) string {
		var e map[string]any
		if err := json.Unmarshal([]byte(lines[index]), &e); err != nil {
			t.Fatal(err)
		}
		change(e)
		value, _ := json.Marshal(e)
		copy := append([]string(nil), lines...)
		copy[index] = string(value)
		return strings.Join(copy, "\n") + "\n"
	}
	part := func(e map[string]any) map[string]any { return e["part"].(map[string]any) }
	state := func(e map[string]any) map[string]any { return part(e)["state"].(map[string]any) }
	cases := map[string]string{
		"truncated EOF":           raw[:len(raw)-1],
		"missing terminal":        strings.Join(lines[:len(lines)-1], "\n") + "\n",
		"length":                  strings.Replace(raw, `"reason":"stop"`, `"reason":"length"`, 1),
		"tool error":              mutate(1, func(e map[string]any) { state(e)["status"] = "error" }),
		"truncated tool result":   mutate(1, func(e map[string]any) { state(e)["metadata"].(map[string]any)["truncated"] = true }),
		"wrong skill directory":   mutate(1, func(e map[string]any) { state(e)["metadata"].(map[string]any)["dir"] = "/other/pinned-report" }),
		"unknown skill":           mutate(1, func(e map[string]any) { state(e)["input"].(map[string]any)["name"] = "other" }),
		"extra skill argument":    mutate(1, func(e map[string]any) { state(e)["input"].(map[string]any)["path"] = "/other" }),
		"foreign session":         mutate(4, func(e map[string]any) { e["sessionID"] = "ses_foreign" }),
		"part message mismatch":   mutate(4, func(e map[string]any) { part(e)["messageID"] = "msg_foreign" }),
		"unexpected tool":         mutate(4, func(e map[string]any) { part(e)["tool"] = "bash" }),
		"negative duration":       mutate(4, func(e map[string]any) { state(e)["time"].(map[string]any)["end"] = float64(1) }),
		"null arguments":          mutate(4, func(e map[string]any) { state(e)["input"] = nil }),
		"error despite completed": mutate(4, func(e map[string]any) { state(e)["error"] = "failed" }),
		"duplicate part": mutate(4, func(e map[string]any) {
			var first map[string]any
			json.Unmarshal([]byte(lines[1]), &first)
			part(e)["id"] = part(first)["id"]
		}),
		"duplicate call": mutate(4, func(e map[string]any) {
			var first map[string]any
			json.Unmarshal([]byte(lines[1]), &first)
			part(e)["callID"] = part(first)["callID"]
		}),
		"case ambiguous routing":  strings.Replace(raw, `"type":"step_start"`, `"Type":"step_start","type":"step_start"`, 1),
		"exact duplicate routing": strings.Replace(raw, `"type":"step_start"`, `"type":"step_start","type":"step_start"`, 1),
		"post-terminal":           raw + lines[0] + "\n",
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseNativeTurn([]byte(events), "", capturedFile(true, 0)); err == nil {
				t.Fatal("accepted unsupported native result")
			}
		})
	}
	if _, err := parseNativeTurn(fixture(t, "file-0-stdout.jsonl"), "", capturedFile(true, 0)); err == nil {
		t.Fatal("accepted file success without loading its pin")
	}
	if _, err := parseNativeTurn([]byte(raw), "", nil); err == nil {
		t.Fatal("text turn accepted tools")
	}
}

func TestExportRejectsTerminalAndOriginalHistoryChanges(t *testing.T) {
	raw := fixture(t, "skill-1-stdout.jsonl")
	trace, err := parseNativeTurn(raw, "", capturedFile(true, 1))
	if err != nil {
		t.Fatal(err)
	}
	previous := exportFixture(t, "skill-0-export.json")
	current := exportFixture(t, "skill-1-export.json")
	for _, name := range []string{"old text", "new tool argument", "terminal error", "terminal incomplete", "missing message"} {
		t.Run(name, func(t *testing.T) {
			copy := nativeExport{messages: append([]json.RawMessage(nil), current.messages...)}
			index := len(copy.messages) - 1
			if name == "missing message" {
				copy.messages = copy.messages[:index]
			} else {
				if name == "old text" {
					index = 0
				}
				if name == "new tool argument" {
					index--
				}
				var message map[string]any
				json.Unmarshal(copy.messages[index], &message)
				switch name {
				case "old text":
					message["parts"].([]any)[0].(map[string]any)["text"] = "rewritten original"
				case "new tool argument":
					message["parts"].([]any)[1].(map[string]any)["state"].(map[string]any)["input"].(map[string]any)["policy"] = "changed"
				case "terminal error":
					message["info"].(map[string]any)["error"] = map[string]string{"name": "failed"}
				case "terminal incomplete":
					message["info"].(map[string]any)["time"].(map[string]any)["completed"] = 0
				}
				copy.messages[index], _ = json.Marshal(message)
			}
			if err := verifyExport(copy, previous, trace, []byte("Run revise synthetic report using skill-native pinned-report and then report_render."), "/synthetic/opencode/skill-1/work", true); err == nil {
				t.Fatal("accepted modified native export")
			}
		})
	}
}

func TestPrivateSkillDirectoryRejectsAmbiguousAndForeignPackages(t *testing.T) {
	home := t.TempDir()
	env := task.Environment{Home: home}
	path, err := New().SkillDirectory(env, "pinned-report")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(path, "SKILL.md")
	os.WriteFile(manifest, []byte("synthetic"), 0600)
	env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: manifest}}
	if _, err := loadedSkills(env); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(filepath.Join(path, "nested"), 0700)
	os.WriteFile(filepath.Join(path, "nested", "SKILL.md"), []byte("other"), 0600)
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted recursive shadow skill")
	}
	for _, name := range []string{"../escape", "Upper", "a/b", ""} {
		if _, err := New().SkillDirectory(env, name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(t.TempDir(), "SKILL.md")}}
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted foreign manifest")
	}
}

func TestRawExportRequiresAssignedIdentityDirectoryAndVersion(t *testing.T) {
	raw := fixture(t, "file-0-export.json")
	object, err := jsonObject(raw)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := jsonObject(object["info"])
	id, work := field(info, "id"), field(info, "directory")
	path := filepath.Join(t.TempDir(), "export.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readExport(path, id, work); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, value string }{{"id", "ses_foreign"}, {"directory", "/foreign/work"}, {"version", "1.19.7"}} {
		copyInfo := map[string]json.RawMessage{}
		for key, value := range info {
			copyInfo[key] = value
		}
		copyInfo[change.name], _ = json.Marshal(change.value)
		copyObject := map[string]json.RawMessage{}
		for key, value := range object {
			copyObject[key] = value
		}
		copyObject["info"], _ = json.Marshal(copyInfo)
		changed, _ := json.Marshal(copyObject)
		os.WriteFile(path, changed, 0600)
		if _, err := readExport(path, id, work); err == nil {
			t.Fatalf("accepted changed %s", change.name)
		}
	}
}

func TestFileToolCannotComeFromHostFallbackOrWritableAllocation(t *testing.T) {
	home, work, tools := t.TempDir(), t.TempDir(), t.TempDir()
	tool := filepath.Join(tools, "render")
	os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0700)
	t.Setenv("OPENCODE_FILE_TOOL", tool)
	env := task.Environment{Home: home, Workspace: work, Executable: filepath.Join(tools, "must-not-run"), Model: &task.ModelConfig{}}
	spec := task.Spec{Mode: task.FileTurn, Instruction: "Synthetic report.", Output: "report.json"}
	if _, err := New().ExecuteFile(t.Context(), env, spec, "fresh.json", "", nil); err == nil {
		t.Fatal("typed missing file tool borrowed trusted host environment")
	}
	inside := filepath.Join(work, "render")
	os.WriteFile(inside, []byte("#!/bin/sh\nexit 0\n"), 0700)
	env.Model.FileTool = inside
	if _, err := New().ExecuteFile(t.Context(), env, spec, "fresh.json", "", nil); err == nil {
		t.Fatal("executed restored workspace tool")
	}
}
