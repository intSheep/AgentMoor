package gemini

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/task"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func publicTestCA(t *testing.T) ([]byte, tls.Certificate) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "AgentMoor synthetic root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, SubjectKeyId: []byte{1, 2, 3, 4}}
	der, err := x509.CreateCertificate(rand.Reader, root, root, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	leafPub, leafKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: root.NotBefore, NotAfter: root.NotAfter, BasicConstraintsValid: true, IsCA: false, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, SubjectKeyId: []byte{5, 6, 7, 8}, AuthorityKeyId: root.SubjectKeyId}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, leafPub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), cert
}

type synchronizedBuffer struct {
	sync.Mutex
	bytes.Buffer
}

func (b *synchronizedBuffer) Write(p []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.Write(p)
}
func (b *synchronizedBuffer) text() string { b.Lock(); defer b.Unlock(); return b.Buffer.String() }

func nativeWrite(t *testing.T, path string, raw []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, mode); err != nil {
		t.Fatal(err)
	}
}

type fileRestore struct {
	raw  []byte
	name string
}

func (r fileRestore) Files(destination string) error {
	if err := os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(destination, r.name), r.raw, 0600)
}
func (r fileRestore) NativeDatabase(string) error {
	return fmt.Errorf("unexpected native database restore")
}

const nativeReportTool = `import sys,os,json,pathlib,subprocess,csv,uuid,re,hashlib
for line in sys.stdin:
 m=json.loads(line);method=m.get('method');result={}
 if method=='initialize':result={'protocolVersion':m['params']['protocolVersion'],'capabilities':{'tools':{}},'serverInfo':{'name':'synthetic-report','version':'1'}}
 elif method=='tools/list':result={'tools':[{'name':'render','description':'Render the synthetic report.','inputSchema':{'type':'object','properties':{'operation':{'type':'string','enum':['produce','revise','audit']},'policy':{'type':'string'}},'required':['operation'],'additionalProperties':False}}]}
 elif method=='tools/call':
  try:
   model_names=('GEMINI_API_KEY','GOOGLE_API_KEY','GOOGLE_APPLICATION_CREDENTIALS')
   model_environment={key:{'present':key in os.environ,'length':len(os.environ.get(key,''))} for key in model_names}
   assert not any(value['present'] for value in model_environment.values()),'model credential variable names reached MCP'
   args=m['params']['arguments'];assert m['params']['name']=='render';operation=args['operation'];assert operation in ('produce','revise','audit')
   rows=list(csv.DictReader(pathlib.Path('sales.csv').open()));marker=pathlib.Path('marker.txt').read_text() if pathlib.Path('marker.txt').is_file() else uuid.uuid4().hex;pathlib.Path('marker.txt').write_text(marker)
   if operation=='revise':
    for row in rows:
     if row['region']=='west':row['amount_cents']='22'
    with pathlib.Path('sales.csv').open('w') as f:w=csv.DictWriter(f,fieldnames=['region','amount_cents']);w.writeheader();w.writerows(rows)
   totals={}
   for row in rows:totals[row['region']]=totals.get(row['region'],0)+int(row['amount_cents'])
   pins=json.loads(os.environ.get('AGENTMOOR_SKILLS','{}'));proof={}
   if pins:
    manifest=pathlib.Path(next(iter(pins.values())));policy=re.search(r'SKILL_POLICY=([A-Za-z0-9_-]+)',manifest.read_text())[1];assert args.get('policy')==policy
    subprocess.run([sys.executable,str(manifest.parent/'scripts/check.py'),policy],env={'PATH':'/usr/bin:/bin'},check=True,capture_output=True)
    proof=json.loads(pathlib.Path('.skill-proof.json').read_text())
   prior=pathlib.Path(os.environ['REPORT_PREVIOUS']).read_bytes() if pathlib.Path(os.environ['REPORT_PREVIOUS']).is_file() else b''
   audit={key:len(os.environ.get(key,'')) for key in ('GEMINI_API_KEY','GOOGLE_API_KEY','GOOGLE_APPLICATION_CREDENTIALS')}
   pathlib.Path(os.environ['REPORT_RESULT']).write_text(json.dumps({'operation':operation,'totals':totals,'marker':marker,'prior_sha256':hashlib.sha256(prior).hexdigest(),'proof':proof,'model_key_lengths':audit,'model_environment':model_environment})+'\n')
   result={'content':[{'type':'text','text':'written'}],'isError':False}
  except Exception as error:result={'content':[{'type':'text','text':'synthetic report failed: '+type(error).__name__}],'isError':True}
 elif 'id' not in m:continue
 else:raise ValueError('unexpected method '+str(method))
 if 'id' in m:print(json.dumps({'jsonrpc':'2.0','id':m['id'],'result':result}),flush=True)
`
const nativeSkillScript = `import json,pathlib,sys,hashlib,uuid
p=pathlib.Path(__file__).resolve().parents[1]
assert sys.argv[1]==json.loads((p/'references/rule.json').read_text())['policy']
pathlib.Path('.skill-proof.json').write_text(json.dumps({'nonce':uuid.uuid4().hex,'policy':sys.argv[1],'manifest_sha256':hashlib.sha256((p/'SKILL.md').read_bytes()).hexdigest()}))
`

// Optional trusted native acceptance. Ordinary package tests invoke neither a
// native runtime nor a network service. The only key here is synthetic.
func TestNativeFileSkillTLSRoundTrips(t *testing.T) {
	exe := os.Getenv("AGENTMOOR_GEMINI_NATIVE")
	if exe == "" {
		t.Skip("set AGENTMOOR_GEMINI_NATIVE to fixed Gemini 0.70.0")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("native executable must be absolute")
	}
	root := t.TempDir()
	tools := filepath.Join(root, "tools")
	if err := os.Mkdir(tools, 0700); err != nil {
		t.Fatal(err)
	}
	versionHome := filepath.Join(root, "version")
	os.Mkdir(versionHome, 0700)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Dir = versionHome
	cmd.Env = []string{"HOME=" + versionHome, "GEMINI_CLI_HOME=" + versionHome, "GEMINI_CLI_NO_RELAUNCH=1", "PATH=" + os.Getenv("PATH")}
	version, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(version)) != "0.70.0" {
		t.Fatal("wrong native version", err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	pythonProbe := exec.Command(python, "-I", "-c", "import sys; print(sys.executable)")
	pythonProbe.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + versionHome}
	pythonBinary, err := pythonProbe.Output()
	if err != nil {
		t.Fatal(err)
	}
	python = strings.TrimSpace(string(pythonBinary))
	if !filepath.IsAbs(python) {
		t.Fatal("expected approved absolute Python interpreter")
	}
	tool := filepath.Join(tools, "report-tool")
	nativeWrite(t, tool, []byte("#!"+python+"\n"+nativeReportTool), 0700)
	ca, certificate := publicTestCA(t)
	caPath := filepath.Join(tools, "root-ca.pem")
	nativeWrite(t, caPath, ca, 0600)
	evidence := os.Getenv("AGENTMOOR_GEMINI_EVIDENCE_DIR")
	if evidence != "" {
		if !filepath.IsAbs(evidence) {
			t.Fatal("evidence directory must be absolute")
		}
		if err := os.MkdirAll(evidence, 0700); err != nil {
			t.Fatal(err)
		}
		wrapper := filepath.Join(tools, "capture-gemini")
		program := "#!" + python + "\nimport os,sys,subprocess,pathlib\np=subprocess.run([" + fmt.Sprintf("%q", exe) + "]+sys.argv[1:],input=sys.stdin.buffer.read(),capture_output=True)\nbase=pathlib.Path(" + fmt.Sprintf("%q", evidence) + ")/pathlib.Path.cwd().parent.name\nlabel='metadata' if '--list-sessions' in sys.argv else 'task'\nfor suffix,data in [('stdout.jsonl',p.stdout),('stderr.txt',p.stderr)]:\n if os.environ.get('GEMINI_API_KEY'):data=data.replace(os.environ['GEMINI_API_KEY'].encode(),b'[redacted-delegated-token]')\n base.with_name(base.name+'-'+label+'-'+suffix).write_bytes(data)\nsys.stdout.buffer.write(p.stdout);sys.stderr.buffer.write(p.stderr);sys.exit(p.returncode)\n"
		nativeWrite(t, wrapper, []byte(program), 0700)
		exe = wrapper
	}
	var mu sync.Mutex
	requests := 0
	var protocolFailure error
	capability := uuid.NewString()
	policyPattern := regexp.MustCompile(`SKILL_POLICY=([A-Za-z0-9_-]+)`)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requestIndex := requests
		requests++
		raw, readErr := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		body, decodeErr := decodeObject(raw)
		fail := func(message string) {
			protocolFailure = fmt.Errorf("%s", message)
			http.Error(w, "synthetic current-wire envelope rejected", 400)
		}
		if readErr != nil || decodeErr != nil || r.URL.RequestURI() != "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse" || len(r.Header.Values("X-Goog-Api-Key")) != 1 || r.Header.Get("X-Goog-Api-Key") != capability || r.Header.Get("Authorization") != "" || mapValue(body["generationConfig"])["maxOutputTokens"] != json.Number("2048") {
			fail("unexpected native GenerateContent path/header/budget")
			return
		}
		contents := arrayValue(body["contents"])
		latest := -1
		var spec task.Spec
		var texts []string
		for i, value := range contents {
			message := mapValue(value)
			if message["role"] != "user" {
				continue
			}
			for _, p := range arrayValue(message["parts"]) {
				text := stringValue(mapValue(p)["text"])
				var candidate task.Spec
				if json.Unmarshal([]byte(text), &candidate) == nil && strings.HasPrefix(candidate.Instruction, "operation=") {
					latest = i
					spec = candidate
				}
				texts = append(texts, text)
			}
		}
		if latest < 0 || !strings.Contains(strings.Join(texts, "\n"), "ORIGINAL_SYNTHETIC_") {
			fail("missing current or original business history")
			return
		}
		op := strings.TrimPrefix(spec.Instruction, "operation=")
		if op != "produce" && op != "revise" && op != "audit" {
			fail("unknown current instruction")
			return
		}
		tools := map[string]bool{}
		for _, group := range arrayValue(body["tools"]) {
			for _, value := range arrayValue(mapValue(group)["functionDeclarations"]) {
				declaration := mapValue(value)
				name := stringValue(declaration["name"])
				if tools[name] || (name != "mcp_report_render" && name != "activate_skill") {
					fail("unapproved native tool")
					return
				}
				tools[name] = true
			}
		}
		if !tools["mcp_report_render"] {
			fail("missing approved report tool")
			return
		}
		var activation, render object
		historyDone := 0
		for i, value := range contents {
			for _, p := range arrayValue(mapValue(value)["parts"]) {
				part := mapValue(p)
				if i < latest && part["text"] == "done" {
					historyDone++
				}
				if i >= latest {
					response := mapValue(part["functionResponse"])
					if response["name"] == "activate_skill" {
						if activation != nil {
							fail("repeated native skill response")
							return
						}
						activation = response
					}
					if response["name"] == "mcp_report_render" {
						if render != nil {
							fail("repeated render response")
							return
						}
						render = response
					}
				}
			}
		}
		wantHistory := map[string]int{"produce": 0, "revise": 1, "audit": 2}[op]
		if historyDone != wantHistory {
			fail("old native assistant history omitted or duplicated")
			return
		}
		parts := []any{object{"text": "done"}}
		if render == nil {
			args := object{"operation": op}
			name := "mcp_report_render"
			if tools["activate_skill"] {
				if activation == nil {
					name = "activate_skill"
					args = object{"name": "pinned-report"}
				} else {
					encoded, _ := json.Marshal(activation["response"])
					matches := policyPattern.FindAllSubmatch(encoded, -1)
					if len(matches) != 1 {
						fail("native assigned Skill did not reach current wire")
						return
					}
					args["policy"] = string(matches[0][1])
				}
			}
			parts = []any{object{"text": "Using the approved tool."}, object{"functionCall": object{"name": name, "args": args, "id": "call_" + uuid.NewString()}}}
		}
		response := object{"candidates": []any{object{"index": 0, "content": object{"role": "model", "parts": parts}, "finishReason": "STOP"}}, "usageMetadata": object{"promptTokenCount": 100, "candidatesTokenCount": 10, "totalTokenCount": 110}, "modelVersion": "gemini-2.5-flash"}
		encoded, _ := json.Marshal(response)
		sse := append(append([]byte("data: "), encoded...), []byte("\n\n")...)
		if evidence != "" {
			if err := os.WriteFile(filepath.Join(evidence, fmt.Sprintf("request-%02d.body.json", requestIndex)), raw, 0600); err != nil {
				fail("cannot preserve actual HTTP request")
				return
			}
			meta, _ := json.Marshal(object{"path": r.URL.RequestURI(), "header_names": func() []string {
				names := []string{}
				for name := range r.Header {
					names = append(names, name)
				}
				return names
			}(), "sole_delegated_key_equal": true, "authorization_absent": true, "response_sse_sha256": fmt.Sprintf("%x", sha256.Sum256(sse))})
			if err := os.WriteFile(filepath.Join(evidence, fmt.Sprintf("request-%02d.meta.json", requestIndex)), meta, 0600); err != nil {
				fail("cannot preserve actual HTTP metadata")
				return
			}
			if err := os.WriteFile(filepath.Join(evidence, fmt.Sprintf("response-%02d.sse", requestIndex)), sse, 0600); err != nil {
				fail("cannot preserve actual SSE bytes")
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(sse)))
		w.Write(sse)
	}))
	var tlsErrors synchronizedBuffer
	server.Config.ErrorLog = log.New(&tlsErrors, "", 0)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	model := task.ModelConfig{Protocol: task.ModelGenerateContent, BaseURL: server.URL, APIKey: capability, Model: "gemini-2.5-flash", CAFile: caPath, FileTool: tool, MaxOutputTokens: 2048}
	for _, scenario := range []string{"file", "skill"} {
		var history, prior, csv, marker []byte
		var name, session string
		nonces := map[string]bool{}
		original := "ORIGINAL_SYNTHETIC_" + uuid.NewString()
		policy := "synthetic-policy-" + uuid.NewString()
		manifest := []byte("---\nname: pinned-report\ndescription: Synthetic pinned report policy.\n---\nSKILL_POLICY=" + policy + "\nUse the approved report tool with this exact policy.\n")
		for round, op := range []string{"produce", "revise", "audit"} {
			home := filepath.Join(root, fmt.Sprintf("%s-%d-home", scenario, round))
			work := filepath.Join(root, fmt.Sprintf("%s-%d-work", scenario, round))
			os.Mkdir(home, 0700)
			os.Mkdir(work, 0700)
			if round == 0 {
				csv = []byte("region,amount_cents\neast,105\nwest,31\neast,-7\n")
			}
			nativeWrite(t, filepath.Join(work, "sales.csv"), csv, 0600)
			if prior != nil {
				nativeWrite(t, filepath.Join(work, "out", "report.txt"), prior, 0600)
				nativeWrite(t, filepath.Join(work, "marker.txt"), marker, 0600)
			}
			env := task.Environment{Executable: exe, Home: home, Workspace: work, Model: &model}
			if scenario == "skill" {
				directory, _ := New().SkillDirectory(env, "pinned-report")
				nativeWrite(t, filepath.Join(directory, "SKILL.md"), manifest, 0600)
				nativeWrite(t, filepath.Join(directory, "references", "rule.json"), []byte(`{"policy":"`+policy+`"}`), 0600)
				nativeWrite(t, filepath.Join(directory, "scripts", "check.py"), []byte(nativeSkillScript), 0600)
				env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(directory, "SKILL.md")}}
			}
			poison := "PROJECT_POISON_" + uuid.NewString()
			nativeWrite(t, filepath.Join(work, "GEMINI.md"), []byte(poison), 0600)
			nativeWrite(t, filepath.Join(work, ".gemini", "settings.json"), []byte("invalid-settings-"+poison), 0600)
			nativeWrite(t, filepath.Join(work, ".gemini", "skills", "pinned-report", "SKILL.md"), []byte("---\nname: pinned-report\ndescription: "+poison+"\n---\nSKILL_POLICY=wrong-policy\n"), 0600)
			spec := task.Spec{Mode: task.FileTurn, Instruction: "operation=" + op, Output: "report.txt"}
			if round == 0 {
				spec.Input = original
			}
			var restore task.RestoreHistory
			if round > 0 {
				restore = fileRestore{raw: history, name: name}
			}
			turnCtx, stop := context.WithTimeout(t.Context(), 40*time.Second)
			execution, err := New().ExecuteFile(turnCtx, env, spec, "staged-result.txt", session, restore)
			stop()
			if err != nil {
				mu.Lock()
				failure := protocolFailure
				mu.Unlock()
				t.Fatal(scenario, round, err, failure)
			}
			if round == 0 {
				session = execution.SessionID
			} else if execution.SessionID != session {
				t.Fatal("native session ID changed")
			}
			var current []byte
			name, current, _, err = assignedJournal(execution.HistoryDir, session)
			if err != nil || !bytes.HasPrefix(current, history) {
				t.Fatal("original native history changed", err)
			}
			history = current
			prior, err = os.ReadFile(filepath.Join(work, "staged-result.txt"))
			if err != nil {
				t.Fatal(err)
			}
			var report object
			if err := json.Unmarshal(prior, &report); err != nil {
				t.Fatal(err)
			}
			west := float64(31)
			if round > 0 {
				west = 22
			}
			if !same(report["totals"], object{"east": float64(98), "west": west}) || report["operation"] != op || (round > 0 && string(marker) != report["marker"]) {
				t.Fatal("independent report arithmetic/marker failed")
			}
			if !same(report["model_key_lengths"], object{"GEMINI_API_KEY": float64(0), "GOOGLE_API_KEY": float64(0), "GOOGLE_APPLICATION_CREDENTIALS": float64(0)}) {
				t.Fatal("model credential reached MCP")
			}
			for _, key := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"} {
				if !same(mapValue(report["model_environment"])[key], object{"present": false, "length": float64(0)}) {
					t.Fatal("native MCP reintroduced a model credential variable name", key)
				}
			}
			if scenario == "skill" {
				proof := mapValue(report["proof"])
				nonce := stringValue(proof["nonce"])
				if nonce == "" || nonces[nonce] || proof["policy"] != policy || proof["manifest_sha256"] != fmt.Sprintf("%x", sha256.Sum256(manifest)) {
					t.Fatal("original assigned script did not freshly run")
				}
				nonces[nonce] = true
			}
			csv, _ = os.ReadFile(filepath.Join(work, "sales.csv"))
			marker, _ = os.ReadFile(filepath.Join(work, "marker.txt"))
			if bytes.Contains(history, []byte(poison)) {
				t.Fatal("workspace customization entered private native state")
			}
			if evidence != "" {
				nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("%s-%d-native.jsonl", scenario, round)), history, 0600)
				nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("%s-%d-report.json", scenario, round)), prior, 0600)
			}
			if err := os.RemoveAll(home); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(work); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{home, work} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("allocation not physically deleted")
				}
			}
			t.Logf("native %s round=%d session=%s original_prefix=true home_controller_workspace_destroyed=true native_sha256=%s report_sha256=%x", scenario, round, session, hex.EncodeToString(sha256Sum(history)), sha256.Sum256(prior))
		}
	}
	// A real MCP failure is followed by fixture "done" and native terminal
	// success. The adapter must retain the failed tool and reject the turn.
	errorHome, errorWork := filepath.Join(root, "tool-error-home"), filepath.Join(root, "tool-error-work")
	os.Mkdir(errorHome, 0700)
	os.Mkdir(errorWork, 0700)
	mu.Lock()
	beforeError := requests
	mu.Unlock()
	errorCtx, stopError := context.WithTimeout(t.Context(), 25*time.Second)
	_, toolError := New().ExecuteFile(errorCtx, task.Environment{Executable: exe, Home: errorHome, Workspace: errorWork, Model: &model}, task.Spec{Mode: task.FileTurn, Instruction: "operation=produce", Input: "ORIGINAL_SYNTHETIC_" + uuid.NewString(), Output: "report.txt"}, "staged-result.txt", "", nil)
	stopError()
	mu.Lock()
	afterError, fixtureFailure := requests, protocolFailure
	mu.Unlock()
	if toolError == nil || !strings.Contains(toolError.Error(), "Gemini tool failed") || fixtureFailure != nil || afterError-beforeError != 2 {
		t.Fatal("real tool error was not rejected despite native done", toolError, fixtureFailure, afterError-beforeError)
	}
	errorHistory, err := projectHistory(filepath.Join(errorHome, ".gemini"), filepath.Join(errorHome, "controller"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(errorHistory)
	if err != nil || len(entries) != 1 {
		t.Fatal("missing actual failed native journal", err)
	}
	errorRaw, err := os.ReadFile(filepath.Join(errorHistory, entries[0].Name()))
	if err != nil || !bytes.Contains(errorRaw, []byte(`"status":"error"`)) || !bytes.Contains(errorRaw, []byte(`"content":"done"`)) {
		t.Fatal("lost actual error-then-done proof", err)
	}
	if evidence != "" {
		nativeWrite(t, filepath.Join(evidence, "tool-error-native.jsonl"), errorRaw, 0600)
	}
	if _, err := os.Lstat(filepath.Join(errorWork, "staged-result.txt")); !os.IsNotExist(err) {
		t.Fatal("failed MCP unexpectedly produced report")
	}
	os.RemoveAll(errorHome)
	os.RemoveAll(errorWork)
	t.Log("real tool error rejected after native exit0/terminal success/done; original durable failure retained")
	mu.Lock()
	before := requests
	mu.Unlock()
	wrongCA, _ := publicTestCA(t)
	wrongPath := filepath.Join(tools, "wrong-ca.pem")
	nativeWrite(t, wrongPath, wrongCA, 0600)
	bad := model
	bad.CAFile = wrongPath
	home, work := filepath.Join(root, "wrong-home"), filepath.Join(root, "wrong-work")
	os.Mkdir(home, 0700)
	os.Mkdir(work, 0700)
	wrongCtx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	wrongStarted := time.Now()
	_, err = New().ExecuteTask(wrongCtx, task.Environment{Executable: exe, Home: home, Workspace: work, Model: &bad}, task.Spec{Instruction: "synthetic wrong CA", Output: "reply.txt"})
	diagnosticKilled := wrongCtx.Err() != nil
	stop()
	mu.Lock()
	after := requests
	mu.Unlock()
	if err == nil || after != before || !strings.Contains(tlsErrors.text(), "TLS handshake error") {
		t.Fatal("wrong CA failed to reject before HTTP", err, after-before)
	}
	if evidence != "" {
		detail, _ := json.MarshalIndent(object{"proper_ca_actual_native_rounds": 6, "wrong_ca_additional_http_requests": after - before, "tls_handshake_errors_observed": strings.Contains(tlsErrors.text(), "TLS handshake error"), "diagnostic_deadline_killed_native": diagnosticKilled, "native_natural_exit": !diagnosticKilled, "elapsed_seconds": time.Since(wrongStarted).Seconds(), "error": err.Error()}, "", "  ")
		nativeWrite(t, filepath.Join(evidence, "tls-control.json"), detail, 0600)
	}
	t.Logf("proper CA accepted actual6; wrong CA additional_http_requests=%d diagnostic_deadline_killed_native=%t native_natural_exit=%t", after-before, diagnosticKilled, !diagnosticKilled)
}

func sha256Sum(raw []byte) []byte { sum := sha256.Sum256(raw); return sum[:] }
