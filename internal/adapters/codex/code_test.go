package codex

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func codeUnitFixture(t *testing.T, n string) ([]byte, []byte, codeFormat) {
	return codeUnitFixtureAt(t, "code-synthetic", n)
}
func codeUnitFixtureAt(t *testing.T, corpus, n string) ([]byte, []byte, codeFormat) {
	t.Helper()
	root := filepath.Join("testdata", corpus)
	raw, e := os.ReadFile(filepath.Join(root, n+".jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	stdout, e := os.ReadFile(filepath.Join(root, n+".stdout.jsonl"))
	if e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(filepath.Join(root, "provenance.json"))
	var p struct {
		Profile codeFormat `json:"profile"`
	}
	if e = json.Unmarshal(b, &p); e != nil {
		t.Fatal(e)
	}
	return raw, stdout, p.Profile
}
func codeUnitRows(raw []byte) []map[string]any {
	var rows []map[string]any
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
		var row map[string]any
		json.Unmarshal(line, &row)
		rows = append(rows, row)
	}
	return rows
}
func codeUnitEncode(rows []map[string]any) []byte {
	var out bytes.Buffer
	for _, row := range rows {
		out.Write(mustCodeJSON(row))
		out.WriteByte('\n')
	}
	return out.Bytes()
}
func codeUnitPayload(row map[string]any) map[string]any { return row["payload"].(map[string]any) }

func TestCodeSyntheticCompleteGraph(t *testing.T) {
	var before codeJournal
	for _, name := range []string{"round-0", "round-1", "round-2"} {
		raw, stdout, format := codeUnitFixture(t, name)
		trace, e := parseCodeStdout(stdout)
		if e != nil {
			t.Fatal(e)
		}
		proof, e := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
		if e != nil {
			t.Fatal(name, e)
		}
		last := proof.Turns[len(proof.Turns)-1]
		if e = verifyCodeJournal(proof, before, trace, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")); e != nil {
			t.Fatal(name, e)
		}
		if _, e = parseCodeJournal(t.Context(), raw, trace.ID, "gpt-5.5", "operator"); e == nil {
			t.Fatal("production accepted a synthetic instruction hash profile")
		}
		before = proof
	}
}
func TestCodeLedgerRejectsNativeControlChanges(t *testing.T) {
	raw, stdout, format := codeUnitFixture(t, "round-0")
	trace, _ := parseCodeStdout(stdout)
	mutations := map[string]func([]map[string]any){
		"native-profile": func(r []map[string]any) {
			codeUnitPayload(r[0])["base_instructions"].(map[string]any)["text"] = "other"
		},
		"unknown-row": func(r []map[string]any) { r[4]["type"] = "history_rewind" },
		"ordinal":     func(r []map[string]any) { r[4]["ordinal"] = 1 },
		"retained-incomplete": func(r []map[string]any) {
			for _, o := range r {
				m, _ := o["metadata"].(map[string]any)
				if s, ok := m["retained_source"].(map[string]any); ok {
					s["complete"] = false
					return
				}
			}
		},
		"sampled-history": func(r []map[string]any) {
			for _, o := range r {
				p := codeUnitPayload(o)
				if p["type"] == "function_call" {
					o["metadata"].(map[string]any)["sampled_through_sequence"] = 0
					return
				}
			}
		},
		"foreign-turn": func(r []map[string]any) {
			for _, o := range r {
				p := codeUnitPayload(o)
				if p["type"] == "function_call" {
					p["internal_chat_message_metadata_passthrough"].(map[string]any)["turn_id"] = "00000000-0000-4000-8000-000000000000"
					return
				}
			}
		},
		"unknown-tool": func(r []map[string]any) {
			for _, o := range r {
				p := codeUnitPayload(o)
				if p["type"] == "function_call" {
					p["name"] = "write_stdin"
					return
				}
			}
		},
		"failed-patch": func(r []map[string]any) {
			for _, o := range r {
				p := codeUnitPayload(o)
				item, _ := p["item"].(map[string]any)
				if item["type"] == "FileChange" {
					item["status"] = "failed"
					return
				}
			}
		},
		"outside-cwd": func(r []map[string]any) {
			for _, o := range r {
				p := codeUnitPayload(o)
				item, _ := p["item"].(map[string]any)
				if item["type"] == "CommandExecution" {
					item["cwd"] = "file:///host"
					return
				}
			}
		},
		"result-call-id": func(r []map[string]any) {
			for _, o := range r {
				p := codeUnitPayload(o)
				if p["type"] == "function_call_output" {
					p["call_id"] = "unmatched"
					return
				}
			}
		},
		"duplicate-response-id": func(r []map[string]any) {
			first := ""
			for _, o := range r {
				if o["type"] == "response_item" {
					p := codeUnitPayload(o)
					if first == "" {
						first = p["id"].(string)
					} else {
						p["id"] = first
						return
					}
				}
			}
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			rows := codeUnitRows(raw)
			mutate(rows)
			if _, e := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), trace.ID, "gpt-5.5", "operator", format); e == nil {
				t.Fatal("changed native evidence accepted")
			}
		})
	}
	raw2, out2, f2 := codeUnitFixture(t, "round-1")
	tr2, _ := parseCodeStdout(out2)
	rows := codeUnitRows(raw2)
	for _, o := range rows {
		p := codeUnitPayload(o)
		if o["type"] == "world_state" && p["full"] == false {
			p["state"].(map[string]any)["permissions"] = map[string]any{}
			break
		}
	}
	if _, e := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), tr2.ID, "gpt-5.5", "operator", f2); e == nil {
		t.Fatal("unobserved world-state permission patch accepted")
	}
}
func TestCodeCurrentQuestionPrefixAndStdoutAreBound(t *testing.T) {
	raw, out, f := codeUnitFixture(t, "round-1")
	trace, _ := parseCodeStdout(out)
	after, e := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", f)
	if e != nil {
		t.Fatal(e)
	}
	old, _, _ := codeUnitFixture(t, "round-0")
	before, e := parseCodeJournalWithFormat(t.Context(), old, trace.ID, "gpt-5.5", "operator", f)
	if e != nil {
		t.Fatal(e)
	}
	last := after.Turns[len(after.Turns)-1]
	if verifyCodeJournal(after, before, trace, "invented question", last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")) == nil {
		t.Fatal("question not bound")
	}
	mutated := before
	mutated.Raw = []byte("different original bytes\n")
	if verifyCodeJournal(after, mutated, trace, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")) == nil {
		t.Fatal("old prefix not bound")
	}
	trace.Actions[0].Output = codeDigest([]byte("invented output"))
	if verifyCodeJournal(after, before, trace, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")) == nil {
		t.Fatal("stdout execution result not bound")
	}
}

func TestCodeTreeGuardsAndSourceChanges(t *testing.T) {
	a := map[string]codeFile{"src/main.py": {0600, []byte("before\n")}, "tests/test_original.py": {0600, []byte("original\n")}}
	same := map[string]codeFile{}
	for n, f := range a {
		same[n] = f
	}
	if codeSourceChanged(a, same) {
		t.Fatal("unchanged source changed")
	}
	same["tests/new.py"] = codeFile{0600, []byte("new test")}
	if codeSourceChanged(a, same) {
		t.Fatal("test-only change is source edit")
	}
	same["src/new.py"] = codeFile{0600, nil}
	if !codeSourceChanged(a, same) {
		t.Fatal("new-only module rejected")
	}
	delete(same, "src/new.py")
	f := same["src/main.py"]
	f.Mode = 0644
	same["src/main.py"] = f
	if !codeSourceChanged(a, same) {
		t.Fatal("mode change missing")
	}
	delete(same, "src/main.py")
	if !codeSourceChanged(a, same) {
		t.Fatal("source deletion missing")
	}
	if !codeTestsUnchanged(a, same) {
		t.Fatal("unchanged old tests rejected")
	}
	delete(same, "tests/test_original.py")
	if codeTestsUnchanged(a, same) {
		t.Fatal("test deletion accepted")
	}
	root := t.TempDir()
	for _, name := range []string{".git", ".codex", ".env"} {
		for _, dir := range []bool{false, true} {
			path := filepath.Join(root, name)
			if dir {
				os.Mkdir(path, 0700)
			} else {
				os.WriteFile(path, []byte("poison"), 0600)
			}
			if _, e := codeWorkspace(t.Context(), root, ".result"); e == nil {
				t.Fatal("native/environment config accepted", name, dir)
			}
			os.RemoveAll(path)
		}
	}
}
func TestCodePatchEmptyAndModeOnlyAndDelivery(t *testing.T) {
	before := map[string]codeFile{"src/main.py": {0600, []byte("before\n")}}
	after := map[string]codeFile{"src/main.py": {0644, []byte("after")}, "src/empty.py": {0600, nil}}
	patch, e := codePatch(before, after)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(patch, []byte("new file mode 100600\n")) || !bytes.Contains(patch, []byte("old mode 100600\nnew mode 100644\n")) || !bytes.Contains(patch, []byte("\\ No newline at end of file\n")) {
		t.Fatal("patch lost mode/empty/no-LF facts")
	}
	if bytes.Contains(patch, []byte("@@ -0,0 +0,0 @@")) {
		t.Fatal("invalid empty hunk emitted")
	}
	root := t.TempDir()
	r := codeReceipt{Schema: "codex-code-receipt.v1", Outcome: "succeeded"}
	if e = writeCodeDelivery(root, "delivery.tar", r, patch, []byte("out"), []byte("err")); e != nil {
		t.Fatal(e)
	}
	f, e := os.Open(filepath.Join(root, "delivery.tar"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	slots := map[string]bool{}
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if slots[h.Name] || h.Typeflag != tar.TypeReg {
			t.Fatal("invalid delivery member")
		}
		slots[h.Name] = true
	}
	if len(slots) != 4 || !slots["changes.patch"] || !slots["tests.json"] || !slots["tests.stdout"] || !slots["tests.stderr"] {
		t.Fatal(slots)
	}
}
func TestCodePreflightHasBoundedSafeDiagnostics(t *testing.T) {
	root := t.TempDir()
	home, work := filepath.Join(root, "home"), filepath.Join(root, "work")
	os.Mkdir(home, 0700)
	os.Mkdir(work, 0700)
	env := task.Environment{Executable: "/bin/sh", Home: home, Workspace: work, Model: &task.ModelConfig{Protocol: task.ModelResponses, BaseURL: "http://127.0.0.1:1/v1", APIKey: "synthetic", Model: "unsupported-model", MaxOutputTokens: 1024}, Code: &task.CodeConfig{CheckArgv: []string{"/bin/sh", "-c", "exit 0"}, MaxOutputBytes: 1024}}
	_, err := New().ExecuteCode(context.Background(), env, task.Spec{Mode: task.CodeTurn, Instruction: "repair", Output: "delivery.tar"}, ".fresh", "", nil)
	f, ok := err.(*task.CodeFailure)
	if !ok || f.Validate() != nil {
		t.Fatal("preflight lost typed diagnostics", err)
	}
	var r codeReceipt
	json.Unmarshal(f.Receipt, &r)
	if r.Phase != "preflight" || r.Reason != "unsupported_model_profile" || r.Native != nil || strings.Contains(string(f.Receipt), root) {
		t.Fatal("preflight leaked path or pretended native execution", string(f.Receipt))
	}
}

func TestCodeCurrentBuiltinRootAndCanonicalPatch(t *testing.T) {
	raw, out, f := codeUnitFixture(t, "round-0")
	trace, _ := parseCodeStdout(out)
	changed := bytes.ReplaceAll(raw, []byte("/synthetic/home-0/.codex/skills/.system"), []byte("/foreign/.codex/skills/.system"))
	proof, e := parseCodeJournalWithFormat(t.Context(), changed, trace.ID, "gpt-5.5", "operator", f)
	if e != nil {
		t.Fatal("coherent historical root should remain parseable", e)
	}
	if verifyCodeJournal(proof, codeJournal{}, trace, proof.Turns[0].Prompt, proof.Turns[0].CWD, "/synthetic/home-0") == nil {
		t.Fatal("current root borrowed foreign HOME")
	}
	rows := codeUnitRows(raw)
	for _, row := range rows {
		p := codeUnitPayload(row)
		item, _ := p["item"].(map[string]any)
		if item["type"] == "FileChange" {
			changes := item["changes"].(map[string]any)
			for path, value := range changes {
				delete(changes, path)
				changes[strings.Replace(path, "/src/", "/src/../src/", 1)] = value
			}
			break
		}
	}
	if _, e := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), trace.ID, "gpt-5.5", "operator", f); e == nil {
		t.Fatal("noncanonical patch accepted after Rel normalization")
	}
}

func TestCodeSameWorkspaceRequiresValidatedEffectiveEnvironment(t *testing.T) {
	raw, out, f := codeUnitFixture(t, "round-1")
	rows := codeUnitRows(raw)
	turn := 0
	dropSequence := float64(0)
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		p := codeUnitPayload(row)
		if p["type"] == "task_started" {
			turn++
		}
		if turn == 2 && row["type"] == "response_item" && p["role"] == "user" {
			meta := p["internal_chat_message_metadata_passthrough"].(map[string]any)
			kinds := meta["content_item_kinds"].([]any)
			if kinds[0] == "environments.environment_context" {
				dropSequence = row["metadata"].(map[string]any)["history_sequence"].(float64)
				continue
			}
		}
		if turn == 2 && row["type"] == "world_state" {
			delete(p["state"].(map[string]any), "environments")
		}
		filtered = append(filtered, row)
	}
	for i, row := range filtered {
		row["ordinal"] = i
		if m, ok := row["metadata"].(map[string]any); ok {
			if m["history_sequence"].(float64) > dropSequence {
				m["history_sequence"] = m["history_sequence"].(float64) - 1
			}
			if m["sampled_through_sequence"].(float64) >= dropSequence {
				m["sampled_through_sequence"] = m["sampled_through_sequence"].(float64) - 1
			}
		}
	}
	changedCWD := codeUnitEncode(filtered)
	trace, _ := parseCodeStdout(out)
	if _, e := parseCodeJournalWithFormat(t.Context(), changedCWD, trace.ID, "gpt-5.5", "operator", f); e == nil {
		t.Fatal("changed cwd inherited old environment")
	}
	stable := bytes.ReplaceAll(changedCWD, []byte("/synthetic/work-1"), []byte("/synthetic/work-0"))
	proof, e := parseCodeJournalWithFormat(t.Context(), stable, trace.ID, "gpt-5.5", "operator", f)
	if e != nil {
		t.Fatal("same cwd could not reuse original validated environment", e)
	}
	if !proof.Turns[1].context || proof.Turns[1].envContext {
		t.Fatal("did not characterize inherited effective environment")
	}
}
