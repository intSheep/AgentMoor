package qwencode

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/task"
)

func publicTestCA(t *testing.T) ([]byte, tls.Certificate) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub := &key.PublicKey
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "AgentMoor synthetic root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, SubjectKeyId: []byte{1, 2, 3, 4}}
	der, err := x509.CreateCertificate(rand.Reader, root, root, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	leafPub := &leafKey.PublicKey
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

const nativeReportTool = `import sys,os,json,pathlib,subprocess,csv,uuid,re,hashlib,time
model_names=('COPILOT_PROVIDER_API_KEY','COPILOT_PROVIDER_BEARER_TOKEN','GH_TOKEN','GITHUB_TOKEN','COPILOT_GITHUB_TOKEN','OPENAI_API_KEY','KIMI_API_KEY','MOONSHOT_API_KEY','GEMINI_API_KEY','GOOGLE_API_KEY','GOOGLE_APPLICATION_CREDENTIALS','KUBECONFIG','ANTHROPIC_API_KEY','ANTHROPIC_AUTH_TOKEN','AGENTMOOR_TOKEN','DATABASE_URL','AWS_SECRET_ACCESS_KEY')
model_environment={key:{'present':key in os.environ,'length':len(os.environ.get(key,'')),'is_delegated_capability':bool(re.fullmatch(r'sbx1\.[A-Za-z0-9_-]{43}',os.environ.get(key,'')))} for key in model_names}
assert not any(value['present']for value in model_environment.values()),'credential variable name reached MCP'
pathlib.Path('.mcp-entry-environment.json').write_text(json.dumps({'nonce':uuid.uuid4().hex,'pid':os.getpid(),'environment':model_environment})+'\n')
for line in sys.stdin:
 m=json.loads(line);method=m.get('method');result={}
 if method=='initialize':result={'protocolVersion':m['params']['protocolVersion'],'capabilities':{'tools':{}},'serverInfo':{'name':'synthetic-report','version':'1'}}
 elif method=='tools/list':result={'tools':[{'name':'render','description':'Render the synthetic report.','inputSchema':{'type':'object','properties':{'operation':{'type':'string','enum':['produce','revise','audit','hold']},'policy':{'type':'string'}},'required':['operation'],'additionalProperties':False}}]}
 elif method=='tools/call':
  try:
   args=m['params']['arguments'];assert m['params']['name']=='render';operation=args['operation'];assert operation in ('produce','revise','audit','hold')
   if operation=='hold':
    pathlib.Path('.hold-started').write_text(json.dumps({'pid':os.getpid(),'pgid':os.getpgrp()}));time.sleep(90);raise ValueError('hold was not cancelled')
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
 elif method=='prompts/list':result={'prompts':[]}
 elif method=='resources/list':result={'resources':[]}
 elif method=='resources/templates/list':result={'resourceTemplates':[]}
 elif method in ('server/discover','ping'):result={}
 elif 'id' not in m:continue
 else:raise ValueError('unexpected method '+str(method))
 if 'id' in m:print(json.dumps({'jsonrpc':'2.0','id':m['id'],'result':result}),flush=True)
`
const nativeSkillScript = `import json,pathlib,sys,hashlib,uuid
p=pathlib.Path(__file__).resolve().parents[1]
assert sys.argv[1]==json.loads((p/'references/rule.json').read_text())['policy']
pathlib.Path('.skill-proof.json').write_text(json.dumps({'nonce':uuid.uuid4().hex,'policy':sys.argv[1],'manifest_sha256':hashlib.sha256((p/'SKILL.md').read_bytes()).hexdigest()}))
`

type treeRestore map[string][]byte

type nativeEnvironmentAudit struct {
	Present bool `json:"present"`
	Length  int  `json:"length"`
	IsCap   bool `json:"is_delegated_capability"`
}

func (r treeRestore) Files(destination string) error {
	for name, raw := range r {
		path := filepath.Join(destination, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			return err
		}
	}
	return nil
}
func (treeRestore) NativeDatabase(string) error { return fmt.Errorf("unexpected database restore") }
func captureTree(t *testing.T, directory string) treeRestore {
	t.Helper()
	out := treeRestore{}
	err := filepath.WalkDir(directory, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular capture")
		}
		rel, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		out[filepath.ToSlash(rel)] = raw
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func canonicalTemp(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}
func saveJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	nativeWrite(t, path, raw, 0600)
}
func messageText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if items, ok := value.([]any); ok {
		var out strings.Builder
		for _, v := range items {
			if item, ok := v.(map[string]any); ok {
				if text, ok := item["text"].(string); ok {
					out.WriteString(text)
				}
			}
		}
		return out.String()
	}
	return ""
}

// This optional suite invokes fixed Qwen Code 0.29.0 on the trusted host. It does
// not claim Kubernetes/gVisor admission or real upstream model quality.
func TestNativeTypedNineRoundTrips(t *testing.T) {
	exe := os.Getenv("AGENTMOOR_QWEN_NATIVE")
	if exe == "" {
		t.Skip("set AGENTMOOR_QWEN_NATIVE to fixed Qwen Code 0.29.0")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("native executable must be absolute")
	}
	root := canonicalTemp(t)
	versionHome := filepath.Join(root, "version")
	os.Mkdir(versionHome, 0700)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Dir = versionHome
	cmd.Env = []string{"HOME=" + versionHome, "QWEN_HOME=" + filepath.Join(versionHome, ".qwen"), "PATH=/usr/local/bin:/usr/bin:/bin", "CI=true", "DISABLE_TELEMETRY=1"}
	version, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(version)) != "0.29.0" {
		t.Fatal("wrong native version", err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	probe := exec.Command(python, "-I", "-c", "import sys;print(sys.executable)")
	raw, err := probe.Output()
	if err != nil {
		t.Fatal(err)
	}
	python = strings.TrimSpace(string(raw))
	if !filepath.IsAbs(python) {
		t.Fatal("approved interpreter must be absolute")
	}
	tool := filepath.Join(root, "tools", "report-tool")
	nativeWrite(t, tool, []byte("#!"+python+"\n"+nativeReportTool), 0700)
	ca, certificate := publicTestCA(t)
	caPath := filepath.Join(root, "tools", "root-ca.pem")
	nativeWrite(t, caPath, ca, 0600)
	evidence := os.Getenv("AGENTMOOR_QWEN_EVIDENCE_DIR")
	if evidence != "" {
		if !filepath.IsAbs(evidence) {
			t.Fatal("evidence directory must be absolute")
		}
		if err := os.Mkdir(evidence, 0700); err != nil {
			t.Fatal("evidence must be a fresh directory", err)
		}
		wrapper := filepath.Join(root, "tools", "capture-qwen")
		program := "#!" + python + "\nimport os,sys,subprocess,pathlib,json\nb=pathlib.Path(" + strconv.Quote(evidence) + ")/pathlib.Path(os.environ['HOME']).name\ncmd={'argv':sys.argv[1:],'cwd':os.getcwd(),'exit_code':None}\nb.with_name(b.name+'-command.json').write_text(json.dumps(cmd))\nwith b.with_name(b.name+'-stdout.jsonl').open('wb')as stdout,b.with_name(b.name+'-stderr.txt').open('wb')as stderr:p=subprocess.run([" + strconv.Quote(exe) + "]+sys.argv[1:],stdout=stdout,stderr=stderr)\ncmd['exit_code']=p.returncode;b.with_name(b.name+'-command.json').write_text(json.dumps(cmd))\nsys.stdout.buffer.write(b.with_name(b.name+'-stdout.jsonl').read_bytes());sys.stderr.buffer.write(b.with_name(b.name+'-stderr.txt').read_bytes());sys.exit(p.returncode)\n"
		nativeWrite(t, wrapper, []byte(program), 0700)
		nativeWrite(t, filepath.Join(evidence, "public-root.pem"), ca, 0600)
		nativeWrite(t, filepath.Join(evidence, "public-leaf.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate[0]}), 0600)
		nativeWrite(t, filepath.Join(evidence, "version.stdout"), version, 0600)
		exe = wrapper
	}
	var mu sync.Mutex
	requests := 0
	var fixtureFailure error
	negativeMode := ""
	negativeStart := 0
	expectedBudget := 1024
	expectedScenario := "file"
	actualToolErrorSeen := false
	capability := "sbx1." + strings.Repeat("a", 43)
	roundPattern := regexp.MustCompile(`text-round=([012]) nonce=([a-f0-9]+)`)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		index := requests
		requests++
		bodyRaw, readErr := io.ReadAll(io.LimitReader(r.Body, (2<<20)+1))
		var body map[string]any
		decodeErr := json.Unmarshal(bodyRaw, &body)
		names := []string{}
		for name := range r.Header {
			names = append(names, name)
		}
		sort.Strings(names)
		metadata := map[string]any{"path": r.URL.RequestURI(), "header_names": names, "authorization_verified": r.Header.Get("Authorization") == "Bearer "+capability, "authorization_count": len(r.Header.Values("Authorization")), "other_auth_absent": len(r.Header.Values("X-Api-Key")) == 0 && len(r.Header.Values("X-Goog-Api-Key")) == 0}
		if evidence != "" {
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("request-%02d.json", index)), bodyRaw, 0600)
			saveJSON(t, filepath.Join(evidence, fmt.Sprintf("request-%02d-meta.json", index)), metadata)
		}
		reject := func(reason string) {
			if fixtureFailure == nil {
				fixtureFailure = fmt.Errorf("%s", reason)
			}
			http.Error(w, "synthetic current-wire request rejected", 400)
		}
		if readErr != nil || len(bodyRaw) > 2<<20 || decodeErr != nil || r.Method != "POST" || r.URL.RequestURI() != "/v1/chat/completions" || metadata["authorization_verified"] != true || metadata["authorization_count"] != 1 || metadata["other_auth_absent"] != true || body["model"] != "gpt-4.1" || body["max_tokens"] != float64(expectedBudget) || body["stream"] != true {
			reject("invalid Chat path/auth/model/budget")
			return
		}
		if _, ok := body["max_completion_tokens"]; ok {
			reject("duplicate token budgets")
			return
		}
		messages, ok := body["messages"].([]any)
		if !ok {
			reject("missing current native messages")
			return
		}
		tools := map[string]bool{}
		if values, ok := body["tools"].([]any); ok {
			for _, v := range values {
				item, _ := v.(map[string]any)
				fn, _ := item["function"].(map[string]any)
				name, _ := fn["name"].(string)
				if item["type"] != "function" || name == "" || tools[name] {
					reject("duplicate or invalid native tool declaration")
					return
				}
				tools[name] = true
			}
		}
		if (expectedScenario == "text" && len(tools) != 0) || (expectedScenario != "text" && !(len(tools) == 1 && tools[reportName])) {
			reject("native advertised an unapproved tool")
			return
		}
		latest := -1
		var spec task.Spec
		var originalCSV string
		var business, pastAnswers []string
		currentPolicy := ""
		for i, value := range messages {
			m, _ := value.(map[string]any)
			if m["role"] == "assistant" {
				if text := messageText(m["content"]); text != "" {
					pastAnswers = append(pastAnswers, text)
				}
			}
			if m["role"] != "user" {
				continue
			}
			for _, part := range nativeUserParts(m["content"]) {
				text, policy, err := nativeBusinessQuestion(part)
				if err != nil {
					reject("invalid actual native Skill expansion")
					return
				}
				if text == "" {
					continue
				}
				business = append(business, text)
				var candidate task.Spec
				if json.Unmarshal([]byte(text), &candidate) == nil && (strings.HasPrefix(candidate.Instruction, "operation=") || strings.HasPrefix(candidate.Instruction, "text-round=")) {
					latest, spec, currentPolicy = i, candidate, policy
					if strings.HasPrefix(candidate.Input, "region,amount_cents\n") {
						originalCSV = candidate.Input
					}
				} else if strings.HasPrefix(text, "text-round=") {
					latest, spec, currentPolicy = i, task.Spec{Instruction: text}, policy
				}
			}
		}
		history := strings.Join(business, "\n")
		if latest < 0 || !strings.Contains(history, "ORIGINAL_SYNTHETIC_") || strings.Contains(history, "UNSELECTED_WORKSPACE_CONTEXT") || strings.Contains(history, "unselected-workspace-policy") {
			reject("missing original/current business history or workspace poison loaded")
			return
		}
		var delta map[string]any
		finish := "stop"
		if len(tools) == 0 {
			match := roundPattern.FindStringSubmatch(spec.Instruction)
			if len(match) != 3 || originalCSV == "" {
				reject("text missing original CSV or current nonce")
				return
			}
			totals := map[string]int{}
			csvText := originalCSV
			for _, line := range strings.Split(strings.TrimSpace(csvText), "\n")[1:] {
				parts := strings.Split(line, ",")
				n, _ := strconv.Atoi(parts[1])
				totals[parts[0]] += n
			}
			answer := ""
			switch match[1] {
			case "0":
				answer = fmt.Sprintf("CONFIRMED east=%d west=%d nonce=%s", totals["east"], totals["west"], match[2])
			case "1":
				if !strings.Contains(strings.Join(pastAnswers, "\n"), "CONFIRMED east=98 west=31") {
					reject("missing previous original confirmation")
					return
				}
				answer = "105-7=98 nonce=" + match[2]
			case "2":
				if !strings.Contains(strings.Join(pastAnswers, "\n"), "105-7=98 nonce=") {
					reject("missing prior followup history")
					return
				}
				answer = fmt.Sprintf("98+31=%d nonce=%s", totals["east"]+totals["west"], match[2])
			}
			delta = map[string]any{"role": "assistant", "content": answer}
		} else {
			operation := ""
			expectedPrevious := 0
			for _, op := range []string{"produce", "revise", "audit", "hold"} {
				if strings.HasPrefix(spec.Instruction, "operation="+op+" ") {
					operation = op
				}
			}
			if operation == "" {
				reject("unknown report operation")
				return
			}
			if operation == "revise" {
				expectedPrevious = 1
			} else if operation == "audit" {
				expectedPrevious = 2
			}
			oldAnswers, oldCalls, oldResults := 0, 0, 0
			for _, v := range messages[:latest] {
				m, _ := v.(map[string]any)
				if m["role"] == "assistant" {
					if messageText(m["content"]) == "done" {
						oldAnswers++
					}
					if calls, ok := m["tool_calls"].([]any); ok {
						for _, v := range calls {
							call, _ := v.(map[string]any)
							fn, _ := call["function"].(map[string]any)
							if fn["name"] == reportName {
								oldCalls++
							}
						}
					}
				}
				if m["role"] == "tool" && strings.Contains(messageText(m["content"]), "written") {
					oldResults++
				}
			}
			if oldAnswers != expectedPrevious || oldCalls != expectedPrevious || oldResults != expectedPrevious {
				reject("native request lost original assistant/tool history")
				return
			}
			returned := negativeMode == "undeclared" && index > negativeStart
			if (expectedScenario == "skill") != (currentPolicy != "") {
				reject("current Skill policy was not native-expanded")
				return
			}
			for offset, v := range messages {
				m, _ := v.(map[string]any)
				if offset > latest && m["role"] == "tool" {
					value := messageText(m["content"])
					if value == "written" || strings.Contains(value, "synthetic report failed") {
						returned = true
						if strings.Contains(value, "synthetic report failed") {
							actualToolErrorSeen = true
						}
					}
				}
			}
			if returned {
				delta = map[string]any{"role": "assistant", "content": "done"}
			} else {
				name, args := reportName, map[string]any{"operation": operation}
				if currentPolicy != "" {
					args["policy"] = currentPolicy
				}
				arguments, _ := json.Marshal(args)
				delta = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_" + strings.ReplaceAll(uuid.NewString(), "-", ""), "type": "function", "function": map[string]any{"name": name, "arguments": string(arguments)}}}}
				finish = "tool_calls"
			}
		}
		if negativeMode == "undeclared" && index == negativeStart {
			delta = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_" + uuid.NewString(), "type": "function", "function": map[string]any{"name": "UnknownSyntheticTool", "arguments": "{}"}}}}
			finish = "tool_calls"
		}
		common := map[string]any{"id": "chatcmpl-" + uuid.NewString(), "object": "chat.completion.chunk", "created": 1, "model": body["model"]}
		var response bytes.Buffer
		for i, choice := range []map[string]any{{"index": 0, "delta": delta, "finish_reason": nil}, {"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			chunk := map[string]any{}
			for k, v := range common {
				chunk[k] = v
			}
			chunk["choices"] = []any{choice}
			if i == 1 {
				chunk["usage"] = map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110}
			}
			b, _ := json.Marshal(chunk)
			fmt.Fprintf(&response, "data: %s\n\n", b)
		}
		response.WriteString("data: [DONE]\n\n")
		if evidence != "" {
			nativeWrite(t, filepath.Join(evidence, fmt.Sprintf("response-%02d.sse", index)), response.Bytes(), 0600)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Content-Length", strconv.Itoa(response.Len()))
		w.Write(response.Bytes())
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	var tlsLog synchronizedBuffer
	server.Config.ErrorLog = log.New(&tlsLog, "", 0)
	server.StartTLS()
	defer server.Close()
	t.Cleanup(func() {
		if evidence != "" {
			nativeWrite(t, filepath.Join(evidence, "tls-server.log"), []byte(tlsLog.text()), 0600)
			saveJSON(t, filepath.Join(evidence, "test-outcome.json"), map[string]any{"passed": !t.Failed(), "scope": "trusted fixed Qwen CLI and synthetic model; no gVisor claim"})
		}
	})
	// Do not lend host accounts, workspace config or unrelated model keys to the
	// native CLI or its MCP child; these canaries must remain absent.
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN", "COPILOT_API_KEY", "COPILOT_PROVIDER_API_KEY", "COPILOT_PROVIDER_BASE_URL", "GOOGLE_APPLICATION_CREDENTIALS", "KUBECONFIG", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "GEMINI_API_KEY", "KIMI_API_KEY", "MOONSHOT_API_KEY", "AGENTMOOR_TOKEN", "DATABASE_URL", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(name, "synthetic-host-secret-must-not-reach-native")
	}
	for _, scenario := range []string{"file", "skill", "text"} {
		mu.Lock()
		expectedBudget = scenarioBudget(scenario)
		expectedScenario = scenario
		mu.Unlock()
		t.Run(scenario, func(t *testing.T) {
			var control string
			var previousWorkspace treeRestore
			var previousHistory treeRestore
			var previousWire []byte
			id := ""
			policy := "policy-" + strings.ReplaceAll(uuid.NewString(), "-", "")
			original := "ORIGINAL_SYNTHETIC_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			nonces := map[string]bool{}
			mcpNonces := map[string]bool{}
			for round, operation := range []string{"produce", "revise", "audit"} {
				label := fmt.Sprintf("%s-%d", scenario, round)
				control = filepath.Join(root, scenario+"-controller")
				home, work := filepath.Join(root, label+"-home"), filepath.Join(root, label+"-workspace")
				for _, p := range []string{home, work, control} {
					if err := os.Mkdir(p, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if previousWorkspace != nil {
					if err := previousWorkspace.Files(work); err != nil {
						t.Fatal(err)
					}
				} else {
					nativeWrite(t, filepath.Join(work, "sales.csv"), []byte("region,amount_cents\neast,105\nwest,31\neast,-7\n"), 0600)
					nativeWrite(t, filepath.Join(work, "AGENTS.md"), []byte("UNSELECTED_WORKSPACE_CONTEXT"), 0600)
					nativeWrite(t, filepath.Join(work, ".qwen", "settings.json"), []byte("INVALID UNSELECTED CONFIG"), 0600)
					nativeWrite(t, filepath.Join(work, "QWEN.md"), []byte("UNSELECTED_WORKSPACE_CONTEXT"), 0600)
					nativeWrite(t, filepath.Join(work, ".qwen", "skills", "pinned-report", "SKILL.md"), []byte("---\nname: pinned-report\ndescription: unselected workspace fixture\n---\nSKILL_POLICY=unselected-workspace-policy\n"), 0600)
				}
				model := task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: server.URL + "/v1", APIKey: capability, Model: "gpt-4.1", MaxOutputTokens: scenarioBudget(scenario), CAFile: caPath, FileTool: tool}
				env := task.Environment{Executable: exe, Home: home, Workspace: work, ControlDir: control, Model: &model}
				var manifest []byte
				if scenario == "skill" {
					path, err := New().SkillDirectory(env, "pinned-report")
					if err != nil {
						t.Fatal(err)
					}
					manifest = []byte("---\nname: pinned-report\ndescription: Original assigned synthetic report policy\n---\nSKILL_POLICY=" + policy + "\nUse this exact policy for every approved render.\n")
					nativeWrite(t, filepath.Join(path, "SKILL.md"), manifest, 0600)
					nativeWrite(t, filepath.Join(path, "scripts", "check.py"), []byte(nativeSkillScript), 0600)
					nativeWrite(t, filepath.Join(path, "references", "rule.json"), mustJSON(map[string]string{"policy": policy}), 0600)
					env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(path, "SKILL.md")}}
					if evidence != "" {
						for name, b := range captureTree(t, path) {
							nativeWrite(t, filepath.Join(evidence, label+"-assigned-skill", name), b, 0600)
						}
					}
				}
				var restore task.RestoreHistory
				if round > 0 {
					restore = previousHistory
				}
				if scenario == "text" && round == 1 {
					nativeRestoreRefusals(t, root, env, id, previousHistory, func() int { mu.Lock(); defer mu.Unlock(); return requests }, evidence)
				}
				nonce := strings.ReplaceAll(uuid.NewString(), "-", "")
				spec := task.Spec{Mode: task.FileTurn, Instruction: "operation=" + operation + " " + original + " nonce=" + nonce, Input: "sales.csv", Output: "report.json"}
				if scenario == "skill" {
					spec.Instruction += " quote='native literal' markup=</synthetic>&"
				}
				var execution task.Execution
				runCtx, stop := context.WithTimeout(t.Context(), 60*time.Second)
				if scenario == "text" {
					spec.Mode = task.TextTurn
					spec.Instruction = fmt.Sprintf("text-round=%d nonce=%s %s", round, nonce, original)
					spec.Input = "region,amount_cents\neast,105\nwest,31\neast,-7\n"
					if round == 0 {
						execution, err = New().ExecuteTask(runCtx, env, spec)
					} else {
						execution, err = New().ContinueTask(runCtx, env, id, spec.Instruction, restore)
					}
				} else {
					execution, err = New().ExecuteFile(runCtx, env, spec, "fresh-report.json", id, restore)
				}
				stop()
				if err != nil {
					if evidence != "" {
						saveJSON(t, filepath.Join(evidence, label+"-failure.json"), map[string]any{"error": err.Error(), "fixture_failure": fmt.Sprint(fixtureFailure)})
						for path, b := range captureTree(t, home) {
							nativeWrite(t, filepath.Join(evidence, label+"-failed-home", path), b, 0600)
						}
					}
					t.Fatal(err)
				}
				if id != "" && execution.SessionID != id {
					t.Fatal("native ID changed")
				}
				id = execution.SessionID
				// Read the expected original native file independently of the production reader.
				relative := filepath.Join(regexp.MustCompile(`[^a-zA-Z0-9]`).ReplaceAllString(control, "-"), "chats", id+".jsonl")
				selected := filepath.Join(execution.HistoryDir, relative)
				wire := mustTaskRead(t, selected)
				if len(wire) <= len(previousWire) || !bytes.HasPrefix(wire, previousWire) {
					t.Fatal("native raw prefix changed")
				}
				previousWire = bytes.Clone(wire)
				if scenario == "text" {
					if !strings.Contains(execution.Text, "nonce="+nonce) {
						t.Fatal("text omitted current nonce")
					}
					expected := []string{"CONFIRMED east=98 west=31", "105-7=98", "98+31=129"}[round]
					if !strings.Contains(execution.Text, expected) {
						t.Fatal("wrong text business answer", execution.Text)
					}
				} else {
					report := map[string]json.RawMessage{}
					if err := json.Unmarshal(mustTaskRead(t, filepath.Join(work, "fresh-report.json")), &report); err != nil {
						t.Fatal(err)
					}
					var totals map[string]int
					json.Unmarshal(report["totals"], &totals)
					west := 31
					if round > 0 {
						west = 22
					}
					if totals["east"] != 98 || totals["west"] != west {
						t.Fatal("wrong business totals", totals)
					}
					var audit map[string]nativeEnvironmentAudit
					json.Unmarshal(report["model_environment"], &audit)
					for name, v := range audit {
						if v.Present {
							t.Fatal("credential variable name reached MCP", name)
						}
					}
					if len(audit) != 17 {
						t.Fatal("missing model environment audit names", audit)
					}
					var entry struct {
						Nonce       string                            `json:"nonce"`
						PID         int                               `json:"pid"`
						Environment map[string]nativeEnvironmentAudit `json:"environment"`
					}
					if err := json.Unmarshal(mustTaskRead(t, filepath.Join(work, ".mcp-entry-environment.json")), &entry); err != nil || len(entry.Environment) != 17 || entry.PID <= 1 || len(entry.Nonce) != 32 || mcpNonces[entry.Nonce] {
						t.Fatal("missing fresh environment audit at the approved MCP tool entry", err)
					}
					if !bytes.Equal(mustJSON(entry.Environment), mustJSON(audit)) {
						t.Fatal("report environment differs from the actual tool-entry environment")
					}
					mcpNonces[entry.Nonce] = true
					if scenario == "skill" {
						var proof map[string]string
						json.Unmarshal(report["proof"], &proof)
						digest := sha256.Sum256(manifest)
						if proof["policy"] != policy || proof["manifest_sha256"] != hex.EncodeToString(digest[:]) || proof["nonce"] == "" || nonces[proof["nonce"]] {
							t.Fatal("missing fresh original Skill script proof", proof)
						}
						nonces[proof["nonce"]] = true
					}
					nativeWrite(t, filepath.Join(work, "out", "report.json"), mustTaskRead(t, filepath.Join(work, "fresh-report.json")), 0600)
					os.Remove(filepath.Join(work, "fresh-report.json"))
				}
				if bytes.Contains(wire, []byte(capability)) {
					t.Fatal("delegated capability persisted in native history")
				}
				previousHistory = treeRestore{filepath.ToSlash(relative): bytes.Clone(wire)}
				previousWorkspace = captureTree(t, work)
				if evidence != "" {
					for path, raw := range previousHistory {
						nativeWrite(t, filepath.Join(evidence, label+"-session", path), raw, 0600)
					}
					for path, raw := range previousWorkspace {
						nativeWrite(t, filepath.Join(evidence, label+"-workspace", path), raw, 0600)
					}
					saveJSON(t, filepath.Join(evidence, label+"-result.json"), map[string]any{"session_id": id, "text": execution.Text, "home": home, "workspace": work, "controller": control, "raw_prefix_preserved": true, "round": round})
				}
				for _, p := range []string{home, work, control} {
					if err := os.RemoveAll(p); err != nil {
						t.Fatal(err)
					}
					if _, err := os.Lstat(p); !os.IsNotExist(err) {
						t.Fatal("allocation not physically deleted", p)
					}
				}
			}
		})
	}
	if t.Failed() {
		return
	}
	mu.Lock()
	failure := fixtureFailure
	total := requests
	mu.Unlock()
	if failure != nil {
		t.Fatal(failure)
	}
	if total != 15 {
		t.Fatal("unexpected native model calls; expected file6 Skill6 text3", total)
	}
	// A successful exit and done are insufficient after an actual MCP error.
	for _, scenario := range []string{"tool-error", "wrong-ca", "undeclared"} {
		t.Run(scenario, func(t *testing.T) {
			home, work, control := filepath.Join(root, scenario+"-home"), filepath.Join(root, scenario+"-workspace"), filepath.Join(root, scenario+"-controller")
			for _, p := range []string{home, work, control} {
				if err := os.Mkdir(p, 0700); err != nil {
					t.Fatal(err)
				}
			}
			model := task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: server.URL + "/v1", APIKey: capability, Model: "gpt-4.1", MaxOutputTokens: scenarioBudget(scenario), CAFile: caPath, FileTool: tool}
			if scenario == "wrong-ca" {
				wrong, _ := publicTestCA(t)
				model.CAFile = filepath.Join(root, "tools", "wrong-ca.pem")
				nativeWrite(t, model.CAFile, wrong, 0600)
			}
			mu.Lock()
			before := requests
			negativeStart = before
			negativeMode = ""
			expectedBudget = 1024
			expectedScenario = "file"
			actualToolErrorSeen = false
			if scenario == "undeclared" {
				negativeMode = "undeclared"
			}
			mu.Unlock()
			env := task.Environment{Executable: exe, Home: home, Workspace: work, ControlDir: control, Model: &model}
			runCtx, stop := context.WithTimeout(t.Context(), 12*time.Second)
			_, err := New().ExecuteFile(runCtx, env, task.Spec{Mode: task.FileTurn, Instruction: "operation=produce ORIGINAL_SYNTHETIC_" + uuid.NewString(), Input: "sales.csv", Output: "report.json"}, "fresh-report.json", "", nil)
			diagnosticDeadline := runCtx.Err() != nil
			stop()
			mu.Lock()
			delta := requests - before
			errorSeen := actualToolErrorSeen
			negativeMode = ""
			mu.Unlock()
			if err == nil {
				t.Fatal("actual negative native turn was admitted")
			}
			if scenario == "wrong-ca" && delta != 0 {
				t.Fatal("wrong CA reached model HTTP", delta)
			}
			if scenario != "wrong-ca" && delta == 0 {
				t.Fatal("tool negative never reached model")
			}
			if scenario == "tool-error" && (delta != 2 || !errorSeen) {
				t.Fatal("MCP error-to-done did not exercise durable error gate", err)
			}
			var nativeCommand map[string]any
			if evidence != "" {
				if decodeErr := json.Unmarshal(mustTaskRead(t, filepath.Join(evidence, filepath.Base(home)+"-command.json")), &nativeCommand); decodeErr != nil {
					t.Fatal(decodeErr)
				}
				if scenario == "tool-error" && nativeCommand["exit_code"] != float64(0) {
					t.Fatal("tool error control did not reach native CLI0 before the adapter rejected it")
				}
			}
			if evidence != "" {
				saveJSON(t, filepath.Join(evidence, scenario+"-result.json"), map[string]any{"error": err.Error(), "diagnostic_context_deadline": diagnosticDeadline, "actual_model_http_requests": delta, "actual_tool_error_received": errorSeen, "native_command": nativeCommand, "scope": "negative native diagnostic; timeout is not natural CLI termination"})
				for path, b := range captureTree(t, home) {
					nativeWrite(t, filepath.Join(evidence, scenario+"-home", path), b, 0600)
				}
			}
			for _, p := range []string{home, work, control} {
				if err := os.RemoveAll(p); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
	t.Run("cancel-active-tool", func(t *testing.T) {
		home, work, control := filepath.Join(root, "cancel-home"), filepath.Join(root, "cancel-workspace"), filepath.Join(root, "cancel-controller")
		for _, p := range []string{home, work, control} {
			if err := os.Mkdir(p, 0700); err != nil {
				t.Fatal(err)
			}
		}
		mu.Lock()
		before := requests
		expectedBudget = 1024
		expectedScenario = "file"
		negativeMode = ""
		mu.Unlock()
		m := task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: server.URL + "/v1", APIKey: capability, Model: "gpt-4.1", MaxOutputTokens: 1024, CAFile: caPath, FileTool: tool}
		env := task.Environment{Executable: exe, Home: home, Workspace: work, ControlDir: control, Model: &m}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := New().ExecuteFile(ctx, env, task.Spec{Mode: task.FileTurn, Instruction: "operation=hold ORIGINAL_SYNTHETIC_" + uuid.NewString(), Input: "sales.csv", Output: "report.json"}, "fresh-report.json", "", nil)
			done <- err
		}()
		var active struct {
			PID  int `json:"pid"`
			PGID int `json:"pgid"`
		}
		deadline := time.Now().Add(15 * time.Second)
		for active.PID == 0 {
			if raw, err := os.ReadFile(filepath.Join(work, ".hold-started")); err == nil {
				if err := json.Unmarshal(raw, &active); err != nil {
					t.Fatal(err)
				}
				break
			}
			select {
			case err := <-done:
				t.Fatal("native exited before actual MCP hold", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("actual MCP hold was not reached")
			}
			time.Sleep(25 * time.Millisecond)
		}
		started := time.Now()
		cancel()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("cancelled native execution succeeded")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("cancel did not terminate native execution")
		}
		var remaining []string
		for limit := time.Now().Add(5 * time.Second); ; {
			remaining = activeProcessGroup(t, active.PGID)
			if len(remaining) == 0 {
				break
			}
			if time.Now().After(limit) {
				t.Fatal("cancel left owned native/MCP processes", remaining)
			}
			time.Sleep(25 * time.Millisecond)
		}
		if _, err := os.Lstat(filepath.Join(work, "fresh-report.json")); !os.IsNotExist(err) {
			t.Fatal("cancelled tool produced a report")
		}
		mu.Lock()
		calls := requests - before
		mu.Unlock()
		if calls != 1 {
			t.Fatal("unexpected model calls before actual hold cancellation", calls)
		}
		if evidence != "" {
			saveJSON(t, filepath.Join(evidence, "cancel-result.json"), map[string]any{"scope": "trusted local native/MCP process-group cancellation, not gVisor", "active_mcp": active, "elapsed_ms": time.Since(started).Milliseconds(), "remaining_owned_active_group": remaining, "model_requests": calls, "cancelled_before_report": true})
			for path, b := range captureTree(t, home) {
				nativeWrite(t, filepath.Join(evidence, "cancel-home", path), b, 0600)
			}
		}
		for _, p := range []string{home, work, control} {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
	})
	mu.Lock()
	negativeFailure := fixtureFailure
	mu.Unlock()
	if negativeFailure != nil {
		t.Fatal(negativeFailure)
	}
	if evidence != "" {
		nativeWrite(t, filepath.Join(evidence, "tls-server.log"), []byte(tlsLog.text()), 0600)
		mu.Lock()
		finalTotal := requests
		mu.Unlock()
		if !t.Failed() {
			saveJSON(t, filepath.Join(evidence, "summary.json"), map[string]any{"scope": "trusted local fixed Qwen Code0.29.0 native synthetic TLS; no gVisor claim", "successful_rounds": 9, "positive_http_sse_pairs": total, "all_http_sse_pairs": finalTotal, "negative_cases": []string{"changed-controller", "truncated", "duplicate-row", "foreign-session", "unknown-control", "tool-error", "wrong-ca", "undeclared", "cancel-active-tool"}, "all_allocations_physically_deleted": true})
		}
	}
}

func activeProcessGroup(t *testing.T, group int) []string {
	t.Helper()
	if group <= 1 {
		t.Fatal("invalid owned MCP process group", group)
	}
	raw, err := exec.Command("/bin/ps", "-axo", "pid=,pgid=,stat=,comm=").Output()
	if err != nil {
		t.Fatal(err)
	}
	var active []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		pgid, _ := strconv.Atoi(fields[1])
		if pgid == group && !strings.HasPrefix(fields[2], "Z") {
			active = append(active, line)
		}
	}
	return active
}

func mustJSON(value any) []byte {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

func scenarioBudget(s string) int {
	switch s {
	case "file":
		return 2048
	case "skill":
		return 1536
	case "text":
		return 768
	}
	return 1024
}
func mustTaskRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func nativeUserParts(value any) []string {
	if text, ok := value.(string); ok {
		return []string{text}
	}
	var out []string
	if parts, ok := value.([]any); ok {
		for _, part := range parts {
			if m, ok := part.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					out = append(out, text)
				}
			}
		}
	}
	return out
}

func nativeBusinessQuestion(text string) (string, string, error) {
	if strings.HasPrefix(text, "<system-reminder>") {
		return "", "", nil
	}
	if !strings.HasPrefix(text, "Base directory for this skill: ") {
		return strings.TrimSpace(text), "", nil
	}
	line, rest, ok := strings.Cut(text, "\n")
	if !ok || !strings.HasSuffix(line, "/.qwen/extensions/agentmoor-pins/skills/pinned-report") {
		return "", "", fmt.Errorf("wrong native skill location")
	}
	body, invocation, ok := strings.Cut(rest, "\n/agentmoor-pins:pinned-report ")
	if !ok {
		return "", "", fmt.Errorf("missing native skill invocation")
	}
	question, trailer, ok := strings.Cut(invocation, "\n\nYour invocation arguments have been written verbatim")
	if !ok || !strings.HasSuffix(trailer, "<skill-args>"+question+"</skill-args>\n") {
		return "", "", fmt.Errorf("native invocation arguments changed")
	}
	policies := regexp.MustCompile(`SKILL_POLICY=([A-Za-z0-9_-]+)`).FindAllStringSubmatch(body, -1)
	if len(policies) != 1 {
		return "", "", fmt.Errorf("missing unique actual native policy")
	}
	return question, policies[0][1], nil
}

// Exercise the production prelaunch gate with the actual first text journal,
// retaining the untouched original for the successful continuation immediately
// afterwards. None of these variants may start a CLI or send model HTTP.
func nativeRestoreRefusals(t *testing.T, root string, env task.Environment, id string, original treeRestore, requests func() int, evidence string) {
	t.Helper()
	if len(original) != 1 {
		t.Fatal("expected one actual original native journal")
	}
	var name string
	var wire []byte
	for key, raw := range original {
		name, wire = key, bytes.Clone(raw)
	}
	originalHash := sha256.Sum256(wire)
	for _, condition := range []string{"changed-controller", "truncated", "duplicate-row", "foreign-session", "unknown-control"} {
		label := "restore-" + condition
		home, work := filepath.Join(root, label+"-home"), filepath.Join(root, label+"-workspace")
		for _, path := range []string{home, work} {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}
		candidate := bytes.Clone(wire)
		control := env.ControlDir
		owned := []string{home, work}
		switch condition {
		case "changed-controller":
			control = filepath.Join(root, "changed-controller")
			if err := os.Mkdir(control, 0700); err != nil {
				t.Fatal(err)
			}
			owned = append(owned, control)
		case "truncated":
			candidate = candidate[:len(candidate)-1]
		case "duplicate-row":
			first, _, ok := bytes.Cut(wire, []byte("\n"))
			if !ok {
				t.Fatal("actual original lacks a complete row")
			}
			candidate = append(candidate, append(bytes.Clone(first), '\n')...)
		case "foreign-session", "unknown-control":
			first, rest, ok := bytes.Cut(wire, []byte("\n"))
			if !ok {
				t.Fatal("actual original lacks a complete row")
			}
			var row map[string]any
			if err := json.Unmarshal(first, &row); err != nil {
				t.Fatal(err)
			}
			if condition == "foreign-session" {
				row["sessionId"] = uuid.NewString()
			} else {
				row["unverifiedNativeControl"] = true
			}
			candidate = append(append(mustJSON(row), '\n'), rest...)
		}
		copyEnv := env
		copyEnv.Home, copyEnv.Workspace, copyEnv.ControlDir = home, work, control
		before := requests()
		_, err := New().ContinueTask(t.Context(), copyEnv, id, "text-round=1 nonce="+strings.ReplaceAll(uuid.NewString(), "-", "")+" ORIGINAL_SYNTHETIC_RESTORE_CONTROL", treeRestore{name: candidate})
		if err == nil || requests() != before {
			t.Fatalf("actual %s restore reached execution: %v", condition, err)
		}
		if evidence != "" {
			if _, commandErr := os.Lstat(filepath.Join(evidence, filepath.Base(home)+"-command.json")); !os.IsNotExist(commandErr) {
				t.Fatalf("actual %s restore started a native process", condition)
			}
			mutatedHash := sha256.Sum256(candidate)
			saveJSON(t, filepath.Join(evidence, label+"-result.json"), map[string]any{"error": err.Error(), "actual_model_http_requests": 0, "native_command_absent": true, "original_sha256": hex.EncodeToString(originalHash[:]), "restored_sha256": hex.EncodeToString(mutatedHash[:]), "original_controller": env.ControlDir, "assigned_controller": control})
			for path, raw := range captureTree(t, home) {
				nativeWrite(t, filepath.Join(evidence, label+"-home", path), raw, 0600)
			}
		}
		for _, path := range owned {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("rejected restore allocation was not physically deleted")
			}
		}
	}
	if sha256.Sum256(original[name]) != originalHash {
		t.Fatal("a restore negative changed the actual original session")
	}
}
