package gemini

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/task"
)

// This optional fixture exercises the typed text path itself. The older
// native_roundtrip's nil Model configuration cannot establish this coverage.
func TestNativeTypedTextTLSRoundTrips(t *testing.T) {
	exe := os.Getenv("AGENTMOOR_GEMINI_NATIVE")
	if exe == "" {
		t.Skip("set AGENTMOOR_GEMINI_NATIVE to fixed Gemini 0.70.0")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("native executable must be absolute")
	}
	root := t.TempDir()
	versionHome := filepath.Join(root, "version")
	os.Mkdir(versionHome, 0700)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	version := exec.CommandContext(ctx, exe, "--version")
	version.Dir = versionHome
	version.Env = []string{"HOME=" + versionHome, "GEMINI_CLI_HOME=" + versionHome, "GEMINI_CLI_NO_RELAUNCH=1", "PATH=" + os.Getenv("PATH")}
	rawVersion, err := version.Output()
	if err != nil || strings.TrimSpace(string(rawVersion)) != "0.70.0" {
		t.Fatal("wrong native version", err)
	}
	evidence := os.Getenv("AGENTMOOR_GEMINI_EVIDENCE_DIR")
	if evidence != "" {
		if !filepath.IsAbs(evidence) {
			t.Fatal("evidence directory must be absolute")
		}
		evidence = filepath.Join(evidence, "text")
		if err := os.MkdirAll(evidence, 0700); err != nil {
			t.Fatal(err)
		}
		python, err := exec.LookPath("python3")
		if err != nil {
			t.Fatal(err)
		}
		probe := exec.Command(python, "-I", "-c", "import sys; print(sys.executable)")
		resolved, err := probe.Output()
		if err != nil {
			t.Fatal(err)
		}
		python = strings.TrimSpace(string(resolved))
		wrapper := filepath.Join(root, "capture-native")
		program := "#!" + python + "\nimport os,sys,pathlib,subprocess\np=subprocess.run([" + fmt.Sprintf("%q", exe) + "]+sys.argv[1:],input=sys.stdin.buffer.read(),capture_output=True)\nbase=pathlib.Path(" + fmt.Sprintf("%q", evidence) + ")/pathlib.Path.cwd().parent.name\nlabel='metadata' if '--list-sessions' in sys.argv else 'task'\nfor name,data in [('stdout.jsonl',p.stdout),('stderr.txt',p.stderr)]:\n if os.environ.get('GEMINI_API_KEY'):data=data.replace(os.environ['GEMINI_API_KEY'].encode(),b'[redacted-delegated-token]')\n base.with_name(base.name+'-'+label+'-'+name).write_bytes(data)\nsys.stdout.buffer.write(p.stdout);sys.stderr.buffer.write(p.stderr);sys.exit(p.returncode)\n"
		nativeWrite(t, wrapper, []byte(program), 0700)
		exe = wrapper
	}
	ca, certificate := publicTestCA(t)
	caPath := filepath.Join(root, "public-root.pem")
	nativeWrite(t, caPath, ca, 0600)
	capability := "sbx1." + strings.ReplaceAll(uuid.NewString(), "-", "") + "ABCDEFGHIJK"
	var mu sync.Mutex
	requests := 0
	var fixtureFailure error
	noncePattern := regexp.MustCompile(`confirmation token ([a-f0-9]{32})`)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		index := requests
		requests++
		raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		body, decodeErr := decodeObject(raw)
		fail := func(message string) {
			fixtureFailure = fmt.Errorf("%s", message)
			http.Error(w, "synthetic typed text wire rejected", 400)
		}
		if err != nil || decodeErr != nil || r.URL.RequestURI() != "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse" || len(r.Header.Values("X-Goog-Api-Key")) != 1 || r.Header.Get("X-Goog-Api-Key") != capability || r.Header.Get("Authorization") != "" || bytes.Contains(raw, []byte("TEXT_WORKSPACE_POISON_")) {
			fail("wrong native typed text envelope")
			return
		}
		// This exact no-tool shape is emitted by 0.70.0, even though there is
		// no tool authority. Keep it visible to future gateway compatibility.
		if !same(body["tools"], []any{object{"functionDeclarations": []any{}}}) {
			fail("native typed text opened tools")
			return
		}
		if mapValue(body["generationConfig"])["maxOutputTokens"] != json.Number("2048") {
			fail("typed text output budget changed")
			return
		}
		var original task.Spec
		var latest string
		var prior []object
		hasToolResult := false
		users := 0
		for _, value := range arrayValue(body["contents"]) {
			message := mapValue(value)
			for _, value := range arrayValue(message["parts"]) {
				part := mapValue(value)
				if part["functionResponse"] != nil {
					hasToolResult = true
				}
				text := stringValue(part["text"])
				if message["role"] == "user" && text != "" && !strings.HasPrefix(text, "<session_context>") {
					var spec task.Spec
					if json.Unmarshal([]byte(text), &spec) == nil && strings.HasPrefix(spec.Instruction, "Sum the original region,amount_cents CSV") {
						if original.Instruction != "" {
							fail("duplicate original CSV prompt")
							return
						}
						original = spec
					}
					latest = text
					users++
				} else if message["role"] == "model" && text != "" {
					var reply object
					if json.Unmarshal([]byte(text), &reply) != nil {
						fail("old model answer missing from current wire")
						return
					}
					prior = append(prior, reply)
				}
			}
		}
		negative := strings.Contains(latest, "NEGATIVE_UNDECLARED_TOOL")
		var parts []any
		if negative {
			if !hasToolResult {
				parts = []any{object{"functionCall": object{"id": "call_rejected_" + uuid.NewString(), "name": "run_shell_command", "args": object{"command": "printf forbidden"}}}}
			} else {
				parts = []any{object{"text": "done"}}
			}
		} else {
			if original.Instruction == "" || users != len(prior)+1 || hasToolResult {
				fail("original CSV or exact old answer history missing")
				return
			}
			rows, err := csv.NewReader(strings.NewReader(original.Input)).ReadAll()
			if err != nil || len(rows) != 4 || !same(rows[0], []string{"region", "amount_cents"}) {
				fail("original wire CSV malformed")
				return
			}
			totals := map[string]int64{}
			for _, row := range rows[1:] {
				if len(row) != 2 {
					fail("CSV shape")
					return
				}
				n, err := strconv.ParseInt(row[1], 10, 64)
				if err != nil {
					fail("CSV integer")
					return
				}
				totals[row[0]] += n
			}
			for _, old := range prior {
				if !same(old["totals_cents"], totals) {
					fail("prior native business answer changed")
					return
				}
			}
			if len(prior) > 0 && !strings.Contains(latest, "previous confirmation "+stringValue(prior[len(prior)-1]["confirmation"])) {
				fail("latest question lost previous confirmation")
				return
			}
			match := noncePattern.FindStringSubmatch(latest)
			if match == nil {
				fail("current new confirmation missing")
				return
			}
			answer, _ := json.Marshal(object{"totals_cents": totals, "confirmation": match[1]})
			parts = []any{object{"text": string(answer)}}
		}
		value := object{"modelVersion": "gemini-2.5-flash", "candidates": []any{object{"index": 0, "content": object{"role": "model", "parts": parts}, "finishReason": "STOP"}}, "usageMetadata": object{"promptTokenCount": 100, "candidatesTokenCount": 10, "totalTokenCount": 110}}
		encoded, _ := json.Marshal(value)
		sse := append(append([]byte("data: "), encoded...), []byte("\n\n")...)
		if evidence != "" {
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("request-%02d.body.json", index)), raw, 0600)
			meta, _ := json.Marshal(object{"path": r.URL.RequestURI(), "header_names": func() []string {
				var names []string
				for name := range r.Header {
					names = append(names, name)
				}
				return names
			}(), "sole_delegated_key_equal": true, "authorization_absent": true, "response_sse_sha256": fmt.Sprintf("%x", sha256.Sum256(sse))})
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("request-%02d.meta.json", index)), meta, 0600)
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("response-%02d.sse", index)), sse, 0600)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(sse)))
		w.Write(sse)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	model := &task.ModelConfig{Protocol: task.ModelGenerateContent, BaseURL: server.URL, Model: "gemini-2.5-flash", APIKey: capability, MaxOutputTokens: 2048, CAFile: caPath}
	number := func() int64 {
		n, err := rand.Int(rand.Reader, big.NewInt(10000))
		if err != nil {
			t.Fatal(err)
		}
		return n.Int64() + 100
	}
	east, west := number(), number()
	input := fmt.Sprintf("region,amount_cents\neast,%d\nwest,%d\neast,-7\n", east, west)
	totals := object{"east": east - 7, "west": west}
	var history []byte
	var session, name, previousNonce string
	for round := range 3 {
		home, work := filepath.Join(root, fmt.Sprintf("text-%d-home", round)), filepath.Join(root, fmt.Sprintf("text-%d-work", round))
		os.Mkdir(home, 0700)
		os.Mkdir(work, 0700)
		nativeWrite(t, filepath.Join(work, "GEMINI.md"), []byte("TEXT_WORKSPACE_POISON_"+uuid.NewString()), 0600)
		nativeWrite(t, filepath.Join(work, ".gemini", "settings.json"), []byte("invalid workspace settings"), 0600)
		nonce := strings.ReplaceAll(uuid.NewString(), "-", "")
		question := "Using the original CSV and previous confirmation " + previousNonce + ", return totals with confirmation token " + nonce
		env := task.Environment{Executable: exe, Home: home, Workspace: work, Model: model}
		turnCtx, stop := context.WithTimeout(t.Context(), 30*time.Second)
		var execution task.Execution
		var err error
		if round == 0 {
			execution, err = New().ExecuteTask(turnCtx, env, task.Spec{Instruction: "Sum the original region,amount_cents CSV and return confirmation token " + nonce, Input: input, Output: "reply.json"})
		} else {
			execution, err = New().ContinueTask(turnCtx, env, session, question, fileRestore{raw: history, name: name})
		}
		stop()
		if err != nil {
			mu.Lock()
			failure := fixtureFailure
			mu.Unlock()
			t.Fatal(round, err, failure)
		}
		var answer object
		if json.Unmarshal([]byte(execution.Text), &answer) != nil || answer["confirmation"] != nonce || !same(answer["totals_cents"], totals) {
			t.Fatal("typed text independent CSV/nonce answer mismatch")
		}
		if round == 0 {
			session = execution.SessionID
		} else if execution.SessionID != session {
			t.Fatal("typed text original UUID changed")
		}
		var current []byte
		name, current, _, err = assignedJournal(execution.HistoryDir, session)
		if err != nil || !bytes.HasPrefix(current, history) {
			t.Fatal("typed text original raw prefix changed", err)
		}
		history = current
		previousNonce = nonce
		if evidence != "" {
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("round-%d-native.jsonl", round)), history, 0600)
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("round-%d-answer.json", round)), []byte(execution.Text), 0600)
		}
		for _, path := range []string{home, work} {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("typed text allocation not physically deleted")
			}
		}
		t.Logf("typed text round=%d session=%s original_csv_and_answer_history=true raw_prefix=true fresh_nonce=true private_home_controller_workspace_destroyed=true", round, session)
	}
	home, work := filepath.Join(root, "text-negative-home"), filepath.Join(root, "text-negative-work")
	os.Mkdir(home, 0700)
	os.Mkdir(work, 0700)
	negativeCtx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	_, err = New().ExecuteTask(negativeCtx, task.Environment{Executable: exe, Home: home, Workspace: work, Model: model}, task.Spec{Instruction: "NEGATIVE_UNDECLARED_TOOL", Output: "reply.json"})
	stop()
	if err == nil || !strings.Contains(err.Error(), "unexpected or repeated Gemini tool call") {
		t.Fatal("typed text did not reject the actual undeclared native call", err)
	}
	mu.Lock()
	beforePins := requests
	failure := fixtureFailure
	mu.Unlock()
	if failure != nil || beforePins != 5 {
		t.Fatal(failure)
	}
	_, pinErr := New().ExecuteTask(t.Context(), task.Environment{Executable: exe, Home: t.TempDir(), Workspace: t.TempDir(), Model: model, Skills: []task.LoadedSkill{{Name: "pinned-report"}}}, task.Spec{Instruction: "text must not load pins", Output: "reply.json"})
	mu.Lock()
	afterPins := requests
	mu.Unlock()
	if pinErr == nil || afterPins != beforePins {
		t.Fatal("typed text pin reached native model")
	}
	t.Logf("typed text undeclared native tool rejected; pins rejected before HTTP; actual_model_requests=%d", afterPins)
}
