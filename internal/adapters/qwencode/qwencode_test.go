package qwencode

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func unitFixture(t *testing.T, name string) ([]byte, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "native-stdout", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var first map[string]json.RawMessage
	json.Unmarshal(bytes.SplitN(b, []byte("\n"), 2)[0], &first)
	id, _ := stringField(first, "session_id")
	return b, id
}
func unitFile(skill bool) *fileTurn {
	f := &fileTurn{}
	if skill {
		f.skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: "/run/guest/home/.qwen/extensions/agentmoor-pins/skills/pinned-report/SKILL.md"}}
		f.skillBody = "original package instructions"
	}
	return f
}
func unitRows(raw []byte) []map[string]any {
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
		var v map[string]any
		json.Unmarshal(line, &v)
		out = append(out, v)
	}
	return out
}
func unitEncode(rows []map[string]any) []byte {
	var b bytes.Buffer
	for _, row := range rows {
		v, _ := json.Marshal(row)
		b.Write(v)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func TestDerivedNativeStdout(t *testing.T) {
	for _, kind := range []string{"file", "skill", "text"} {
		for n := range 3 {
			t.Run(kind+string(rune('0'+n)), func(t *testing.T) {
				raw, id := unitFixture(t, kind+"-"+string(rune('0'+n)))
				var f *fileTurn
				if kind != "text" {
					f = unitFile(kind == "skill")
				}
				trace, err := parseResult(raw, id, "/run/agentmoor/controller", "gpt-4.1", f)
				if err != nil || trace.text == "" {
					t.Fatal(err)
				}
				want := 1
				if f != nil {
					want = 3
				}
				if len(trace.semantics) != want {
					t.Fatal("missing current native semantics")
				}
			})
		}
	}
	for _, kind := range []string{"tool-error", "undeclared"} {
		raw, id := unitFixture(t, kind)
		if _, err := parseResult(raw, id, "/run/agentmoor/controller", "gpt-4.1", unitFile(false)); err == nil {
			t.Fatal("native CLI0/error-to-done admitted", kind)
		}
	}
}

func TestStdoutRejectsCurrentTurnAndCatalogueChanges(t *testing.T) {
	raw, id := unitFixture(t, "file-0")
	cases := map[string]func([]map[string]any) []map[string]any{
		"extra-tool": func(r []map[string]any) []map[string]any {
			r[0]["tools"] = []string{reportName, "run_shell_command"}
			return r
		},
		"extra-extension": func(r []map[string]any) []map[string]any {
			r[0]["slash_commands"] = []string{"other:foreign"}
			return r
		},
		"foreign-model": func(r []map[string]any) []map[string]any {
			r[2]["message"].(map[string]any)["model"] = "other"
			return r
		},
		"child": func(r []map[string]any) []map[string]any { r[2]["parent_tool_use_id"] = "child"; return r },
		"failed-tool": func(r []map[string]any) []map[string]any {
			r[3]["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["is_error"] = true
			return r
		},
		"mismatched-result": func(r []map[string]any) []map[string]any {
			r[3]["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["tool_use_id"] = "other-call"
			return r
		},
		"duplicate-id":         func(r []map[string]any) []map[string]any { r[3]["uuid"] = r[2]["uuid"]; return r },
		"missing-tool-result":  func(r []map[string]any) []map[string]any { return append(r[:3], r[4:]...) },
		"repeated-tool":        func(r []map[string]any) []map[string]any { return append(append(r[:4:4], r[2]), r[4:]...) },
		"only-done":            func(r []map[string]any) []map[string]any { return []map[string]any{r[0], r[len(r)-1]} },
		"wrong-terminal-text":  func(r []map[string]any) []map[string]any { r[len(r)-1]["result"] = "invented"; return r },
		"wrong-terminal-count": func(r []map[string]any) []map[string]any { r[len(r)-1]["num_turns"] = 1; return r },
		"permission-denied": func(r []map[string]any) []map[string]any {
			r[len(r)-1]["permission_denials"] = []string{"report"}
			return r
		},
		"after-terminal": func(r []map[string]any) []map[string]any { return append(r, r[1]) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseResult(unitEncode(mutate(unitRows(raw))), id, "/run/agentmoor/controller", "gpt-4.1", unitFile(false)); err == nil {
				t.Fatal("admitted mutation")
			}
		})
	}
	bad := bytes.Replace(raw, []byte(`"type":"system"`), []byte(`"type":"system","type":"system"`), 1)
	if bytes.Equal(bad, raw) {
		bad = bytes.Replace(raw, []byte(`"type": "system"`), []byte(`"type":"system","type":"system"`), 1)
	}
	if _, err := parseResult(bad, id, "/run/agentmoor/controller", "gpt-4.1", unitFile(false)); err == nil {
		t.Fatal("duplicate native key accepted")
	}
}

func TestVerifyBindsOriginalPrefixQuestionAndSemanticResults(t *testing.T) {
	raw, id := unitFixture(t, "file-0")
	trace, err := parseResult(raw, id, "/run/agentmoor/controller", "gpt-4.1", unitFile(false))
	if err != nil {
		t.Fatal(err)
	}
	old := journalTurn{input: "original CSV\n\n", text: "original confirmation"}
	current := journalTurn{input: "followup\n\n", text: trace.text, semantics: trace.semantics}
	before := journalProof{raw: []byte("original raw\n"), turns: []journalTurn{old}}
	after := journalProof{raw: []byte("original raw\nnew raw\n"), turns: []journalTurn{old, current}}
	if err := verifyJournal(after, before, trace, "followup", true, unitFile(false)); err != nil {
		t.Fatal(err)
	}
	tests := map[string]func(*journalProof, *resultTrace){
		"rewrite-old-bytes": func(a *journalProof, _ *resultTrace) { a.raw = []byte("rewritten raw\nnew raw\n") },
		"only-old-turn":     func(a *journalProof, _ *resultTrace) { a.turns = a.turns[:1] },
		"extra-turn":        func(a *journalProof, _ *resultTrace) { a.turns = append(a.turns, current) },
		"wrong-question":    func(a *journalProof, _ *resultTrace) { a.turns[1].input = "different\n\n" },
		"broad-trim":        func(a *journalProof, _ *resultTrace) { a.turns[1].input = "followup\n" },
		"wrong-output":      func(_ *journalProof, tr *resultTrace) { tr.semantics[1].text = "invented durable content" },
		"wrong-args": func(_ *journalProof, tr *resultTrace) {
			tr.semantics[0].args = json.RawMessage(`{"operation":"other"}`)
		},
		"wrong-call-id": func(_ *journalProof, tr *resultTrace) { tr.semantics[0].id = "other" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			a := after
			a.turns = append([]journalTurn(nil), after.turns...)
			tr := trace
			tr.semantics = append([]semantic(nil), trace.semantics...)
			mutate(&a, &tr)
			if verifyJournal(a, before, tr, "followup", true, unitFile(false)) == nil {
				t.Fatal("changed original history or current semantic proof admitted")
			}
		})
	}
}

func unitSkillInput(f *fileTurn, id, base, args string) string {
	q := "/" + pluginName + ":" + f.skills[0].Name + " " + args
	p := ".qwen/tmp/s-" + id + "/qwen-skill-args-" + pluginName + "_" + f.skills[0].Name + ".txt"
	return "Base directory for this skill: " + base + "\nImportant: ALWAYS resolve absolute paths from this base directory when working with skills.\n\n" + nativeTrim(f.skillBody) + "\n\n\n" + q + skillArgumentsNote(p, args)
}
func TestSkillExpansionBindsCurrentBaseAndOriginalBytes(t *testing.T) {
	f := unitFile(true)
	id := "11111111-1111-4111-8111-111111111111"
	base := filepath.Dir(f.skills[0].Manifest)
	args := `{"instruction":"original <arguments> with quote ' preserved"}`
	input := unitSkillInput(f, id, base, args)
	question := "/" + pluginName + ":" + f.skills[0].Name + " " + args
	if q, err := originalSkillQuestion(input, id, f); err != nil || q != question {
		t.Fatal(q, err)
	}
	trace := resultTrace{session: id, text: "done", semantics: []semantic{{kind: "text", text: "done"}}}
	after := journalProof{raw: []byte("current\n"), turns: []journalTurn{{input: input, text: "done", semantics: trace.semantics}}}
	if err := verifyJournal(after, journalProof{}, trace, question, false, f); err != nil {
		t.Fatal(err)
	}
	other := unitSkillInput(f, id, "/run/old-home/.qwen/extensions/agentmoor-pins/skills/pinned-report", args)
	if _, err := originalSkillQuestion(other, id, f); err != nil {
		t.Fatal("historical HOME migration should preserve its original expansion", err)
	}
	after.turns[0].input = other
	if verifyJournal(after, journalProof{}, trace, question, false, f) == nil {
		t.Fatal("current turn borrowed a historical/foreign skill base")
	}
	for _, bad := range []string{strings.Replace(input, f.skillBody, "invented instructions", 1), strings.Replace(input, "<skill-args>"+args, "<skill-args>different", 1), strings.Replace(input, "s-"+id, "s-foreign", 1), strings.TrimSuffix(input, "\n"), input + "\n"} {
		if _, err := originalSkillQuestion(bad, id, f); err == nil {
			t.Fatal("altered native Skill context admitted")
		}
	}
}

func TestExplicitPrivateControllerAndModelEnvironment(t *testing.T) {
	root := canonicalTemp(t)
	home, work, control := filepath.Join(root, "home"), filepath.Join(root, "work"), filepath.Join(root, "controller")
	for _, p := range []string{home, work, control} {
		os.Mkdir(p, 0700)
	}
	env := task.Environment{Home: home, Workspace: work, ControlDir: control}
	if _, err := privateAllocation(env); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*task.Environment){func(e *task.Environment) { e.ControlDir = "" }, func(e *task.Environment) { e.ControlDir = home }, func(e *task.Environment) { e.ControlDir = "relative" }, func(e *task.Environment) { e.Workspace = home }} {
		e := env
		change(&e)
		if _, err := privateAllocation(e); err == nil {
			t.Fatal("invalid allocation accepted")
		}
	}
	nested := filepath.Join(home, "controller")
	os.Mkdir(nested, 0700)
	e := env
	e.ControlDir = nested
	if _, err := privateAllocation(e); err == nil {
		t.Fatal("HOME/controller fallback accepted")
	}
	os.WriteFile(filepath.Join(control, "poison"), []byte("unassigned"), 0600)
	if _, err := privateAllocation(env); err == nil {
		t.Fatal("nonempty controller accepted")
	}
	os.Remove(filepath.Join(control, "poison"))
	os.Chmod(control, 0755)
	if _, err := privateAllocation(env); err == nil {
		t.Fatal("public controller accepted")
	}
	os.Chmod(control, 0700)
	t.Setenv("GITHUB_TOKEN", "host-secret")
	t.Setenv("OPENAI_API_KEY", "host-model-secret")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/host/key")
	m := task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: "https://model.example/v1", Model: "gpt-4.1", APIKey: "delegated-run-cap", MaxOutputTokens: 768}
	env.Model = &m
	if _, err := modelSettings(env); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(modelEnvironment(env, m), "\n")
	for _, name := range []string{"host-secret", "host-model-secret", "GOOGLE_APPLICATION_CREDENTIALS=", "GITHUB_TOKEN="} {
		if strings.Contains(joined, name) {
			t.Fatal("host environment leaked", name)
		}
	}
	if !strings.Contains(joined, "OPENAI_API_KEY=delegated-run-cap") || !strings.Contains(joined, "QWEN_CODE_MAX_OUTPUT_TOKENS=768") {
		t.Fatal("typed caller model budget/cap missing")
	}
	m.Protocol = task.ModelResponses
	if _, err := modelSettings(env); err == nil {
		t.Fatal("wrong wire protocol accepted")
	}
}

func TestSessionRestoreAndNativeSidecarBoundaries(t *testing.T) {
	root := canonicalTemp(t)
	control := "/run/guest/controller"
	id := "11111111-1111-4111-8111-111111111111"
	selected := filepath.Join(projectSlug(control), "chats", id+".jsonl")
	raw := []byte(`{"sessionId":"` + id + `","cwd":"` + control + `","version":"0.29.0"}` + "\n")
	nativeWrite(t, filepath.Join(root, selected), raw, 0600)
	if _, _, err := assignedSession(t.Context(), root, id, control); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".title.json", ".prompt-time.json"} {
		nativeWrite(t, filepath.Join(root, strings.TrimSuffix(selected, ".jsonl")+suffix), []byte("{}"), 0600)
	}
	if _, _, err := completedSession(t.Context(), root, id, control); err != nil {
		t.Fatal(err)
	}
	if _, _, err := assignedSession(t.Context(), root, id, control); err == nil {
		t.Fatal("sidecar restored as authoritative session")
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	found, err := sessions(context.Background(), opened)
	if err != nil || len(found) != 1 || len(found[0].Entries) != 1 || found[0].Entries[0].Name != selected {
		t.Fatal("sidecars changed exported original tree", found, err)
	}
	for _, suffix := range []string{".title.json", ".prompt-time.json"} {
		os.Remove(filepath.Join(root, strings.TrimSuffix(selected, ".jsonl")+suffix))
	}
	for _, name := range []string{strings.TrimSuffix(selected, ".jsonl") + ".other.json", filepath.Join(projectSlug(control), "chats", "22222222-2222-4222-8222-222222222222.title.json")} {
		nativeWrite(t, filepath.Join(root, name), []byte("{}"), 0600)
		if _, _, err := completedSession(t.Context(), root, id, control); err == nil {
			t.Fatal("unknown/foreign sidecar accepted")
		}
		os.Remove(filepath.Join(root, name))
	}
	sidecar := filepath.Join(root, strings.TrimSuffix(selected, ".jsonl")+".title.json")
	if err := os.Symlink(filepath.Join(root, selected), sidecar); err != nil {
		t.Fatal(err)
	}
	if _, _, err := completedSession(t.Context(), root, id, control); err == nil {
		t.Fatal("sidecar symlink accepted")
	}
	os.Remove(sidecar)
	nativeWrite(t, sidecar, bytes.Repeat([]byte("x"), (1<<20)+1), 0600)
	if _, _, err := completedSession(t.Context(), root, id, control); err == nil {
		t.Fatal("oversized sidecar accepted")
	}
	if projectSlug("/路径/😀") != "------" {
		t.Fatal("JS UTF16 project slug changed", projectSlug("/路径/😀"))
	}
}

func TestLengthFramedSkillDigestAndNonRegularResources(t *testing.T) {
	root := canonicalTemp(t)
	manifest := filepath.Join(root, "SKILL.md")
	nativeWrite(t, manifest, []byte("original pin"), 0600)
	a := filepath.Join(root, "a")
	nativeWrite(t, a, []byte("original\nz\x00420\x00split\n"), 0600)
	pins := []task.LoadedSkill{{Name: "pin", Manifest: manifest}}
	before, err := skillDigest(pins)
	if err != nil {
		t.Fatal(err)
	}
	same, _ := skillDigest(pins)
	if same != before {
		t.Fatal("unmodified package digest changed")
	}
	nativeWrite(t, a, []byte("original\n"), 0600)
	nativeWrite(t, filepath.Join(root, "z"), []byte("split\n"), 0644)
	after, err := skillDigest(pins)
	if err != nil || after == before {
		t.Fatal("different resource trees share the digest", err)
	}
	contentBefore, _ := skillDigest(pins)
	nativeWrite(t, a, []byte("changed original resource"), 0600)
	contentAfter, _ := skillDigest(pins)
	if contentBefore == contentAfter {
		t.Fatal("changed file content retained digest")
	}
	os.Remove(filepath.Join(root, "z"))
	nativeWrite(t, a, []byte("original\nz\x00420\x00split\n"), 0600)
	for _, change := range []func(){func() { os.Chmod(a, 0644) }, func() { os.Rename(a, filepath.Join(root, "renamed")) }, func() { os.Mkdir(filepath.Join(root, "nested"), 0700) }} {
		previous, _ := skillDigest(pins)
		change()
		next, err := skillDigest(pins)
		if err != nil || next == previous {
			t.Fatal("mode/name/hierarchy change retained digest", err)
		}
	}
	if err := os.Symlink(manifest, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := skillDigest(pins); err == nil {
		t.Fatal("symlink resource accepted")
	}
	os.Remove(filepath.Join(root, "link"))
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := skillDigest(pins); err == nil {
		t.Fatal("non-regular resource accepted")
	}
}

func TestJSONDoesNotCollapseLargeNativeArguments(t *testing.T) {
	if sameJSON([]byte(`{"n":9007199254740992}`), []byte(`{"n":9007199254740993}`)) {
		t.Fatal("distinct native integers collapsed")
	}
	if uniqueJSON([]byte(`{"nested":{"x":1,"x":2}}`)) == nil {
		t.Fatal("nested duplicate accepted")
	}
}
