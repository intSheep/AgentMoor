package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

var _ task.CodeExecutor = Adapter{}

// ExecuteCode is only dispatched by the verified outer sandbox path. Native
// danger-full-access is a fixed inner policy, never an isolation mechanism or
// a fallback for a failed native sandbox. Old text/file turns stay read-only.
func (a Adapter) ExecuteCode(ctx context.Context, env task.Environment, spec task.Spec, result, id string, restore task.RestoreHistory) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}

	if env.Code == nil || env.Code.Validate() != nil || !spec.Valid() || spec.Mode != task.CodeTurn || !asset.SafePath(result) || filepath.Base(result) != result || (id == "") != (restore == nil) || (id != "" && !sessionfile.UUID(id)) {
		return task.Execution{}, fmt.Errorf("invalid fixed Codex code allocation")
	}
	preflight := func(reason string) (task.Execution, error) {
		if ctx.Err() != nil {
			return task.Execution{}, ctx.Err()
		}
		receipt := codeReceipt{Schema: "codex-code-receipt.v1", Outcome: "failed", ErrorCode: task.CodeNativeRejected, SessionID: id, Phase: "preflight", Reason: reason}
		raw, _ := json.Marshal(receipt)
		return task.Execution{}, &task.CodeFailure{Code: task.CodeNativeRejected, Receipt: raw}
	}
	if env.Model == nil || len(env.Skills) != 0 {
		return preflight("unsupported_model_profile")
	}
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || !filepath.IsAbs(env.Executable) {
		return preflight("invalid_private_allocation")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return preflight("invalid_private_allocation")
	}
	work, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return preflight("invalid_private_allocation")
	}
	env.Home, env.Workspace = home, work
	if !codeOutside(home, work) || !codeOutside(work, home) {
		return preflight("invalid_private_allocation")
	}
	resolvedExe, err := filepath.EvalSymlinks(env.Executable)
	if err != nil {
		return preflight("unavailable_native_runtime")
	}
	for _, dir := range []string{home, work, env.ControlDir} {
		if dir != "" && !codeOutside(dir, resolvedExe) {
			return preflight("unavailable_native_runtime")
		}
	}
	nativeInfo, err := os.Stat(resolvedExe)
	if err != nil || !nativeInfo.Mode().IsRegular() || nativeInfo.Mode().Perm()&0111 == 0 {
		return preflight("unavailable_native_runtime")
	}
	env.Executable = resolvedExe
	m := env.Model
	u, err := url.Parse(m.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" || m.Protocol != task.ModelResponses || m.Model != "gpt-5.5" || m.APIKey == "" || strings.ContainsAny(m.APIKey, "\x00\r\n") || m.MaxOutputTokens < 1 || m.MaxOutputTokens > 16384 || (m.CAFile != "" && !filepath.IsAbs(m.CAFile)) {
		return preflight("unsupported_model_profile")
	}
	if _, err = os.Lstat(filepath.Join(work, result)); !errors.Is(err, os.ErrNotExist) {
		return preflight("invalid_private_allocation")
	}
	check, err := filepath.EvalSymlinks(env.Code.CheckArgv[0])
	if err != nil {
		return preflight("unavailable_final_check")
	}
	for _, dir := range []string{home, work, env.ControlDir} {
		if dir != "" && !codeOutside(dir, check) {
			return preflight("unavailable_final_check")
		}
	}
	info, err := os.Stat(check)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return preflight("unavailable_final_check")
	}
	initial, err := codeWorkspace(ctx, work, result)
	if err != nil || len(initial) == 0 {
		return preflight("unsupported_project_layout")
	}
	nativeHome := filepath.Join(home, ".codex")
	if err = os.Mkdir(nativeHome, 0700); err != nil {
		return preflight("invalid_private_allocation")
	}
	history := filepath.Join(nativeHome, "sessions")
	var before codeJournal
	if restore != nil {
		if err = restore.Files(history); err != nil {
			return preflight("invalid_parent_history")
		}
		raw, err := readCodeSession(ctx, history, id)
		if err != nil {
			return preflight("invalid_parent_history")
		}
		before, err = parseCodeJournal(ctx, raw, id, m.Model, "operator")
		if err != nil {
			return preflight("invalid_parent_history")
		}
	}
	vars := []string{"HOME=" + home, "CODEX_HOME=" + nativeHome, "PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=" + home, "TERM=dumb", "OPENAI_API_KEY=" + m.APIKey}
	if m.CAFile != "" {
		vars = append(vars, "CODEX_CA_CERTIFICATE="+m.CAFile)
	}
	args := []string{"exec", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check", "--sandbox", "danger-full-access"}
	for _, name := range []string{"multi_agent", "apps", "hooks", "goals", "view_image", "plugins", "skill_search", "shell_snapshot", "sleep_tool"} {
		args = append(args, "--disable", name)
	}
	args = append(args, "-c", `project_doc_max_bytes=0`, "-c", `web_search="disabled"`, "-c", `approval_policy="never"`, "-c", `shell_environment_policy.inherit="none"`, "-c", `shell_environment_policy.set.PATH="/usr/local/bin:/usr/bin:/bin"`, "-c", `model_provider="operator"`, "-c", `model_providers.operator.name="Operator"`, "-c", "model_providers.operator.base_url="+strconv.Quote(m.BaseURL), "-c", `model_providers.operator.env_key="OPENAI_API_KEY"`, "-c", `model_providers.operator.wire_api="responses"`, "--model", m.Model, "--json")
	if restore != nil {
		args = append(args, "resume", id)
	}
	args = append(args, "-")
	output, runErr := adapter.RunCLIWithOutput(ctx, env.Executable, work, vars, bytes.NewReader(spec.Prompt()), task.MaxCodeNativeStdout, task.MaxCodeNativeStderr, args...)
	receipt := codeReceipt{Schema: "codex-code-receipt.v1", Outcome: "failed", SessionID: id, ParentManifest: codeManifest(initial), OriginalTestsUnchanged: false, Native: &codeNativeReceipt{ExitCode: output.ExitCode, Stdout: codeDigest(output.Stdout), Stderr: codeDigest(output.Stderr)}}
	failure := func(code string) (task.Execution, error) {
		if ctx.Err() != nil {
			return task.Execution{}, ctx.Err()
		}
		receipt.Outcome = "failed"
		receipt.ErrorCode = code
		raw, _ := json.Marshal(receipt)
		if len(raw) > task.MaxCodeReceiptBytes {
			raw = []byte(`{"schema":"codex-code-receipt.v1","outcome":"failed","error_code":"code_output_limited"}`)
			code = task.CodeOutputLimited
		}
		f := &task.CodeFailure{Code: code, Receipt: raw, NativeStdout: output.Stdout, NativeStderr: output.Stderr}
		return task.Execution{}, f
	}
	if runErr != nil {
		if errors.Is(runErr, adapter.ErrOutputLimit) {
			return failure(task.CodeOutputLimited)
		}
		return failure(task.CodeNativeFailed)
	}
	trace, err := parseCodeStdout(output.Stdout)
	if err != nil {
		return failure(task.CodeNativeRejected)
	}
	if id != "" && trace.ID != id {
		return failure(task.CodeNativeRejected)
	}
	id = trace.ID
	receipt.SessionID = id
	raw, err := readCodeSession(ctx, history, id)
	if err != nil {
		return failure(task.CodeNativeRejected)
	}
	after, err := parseCodeJournal(ctx, raw, id, m.Model, "operator")
	if err != nil {
		return failure(task.CodeNativeRejected)
	}
	if err = verifyCodeJournal(after, before, trace, string(spec.Prompt()), work, home); err != nil {
		return failure(task.CodeNativeRejected)
	}
	current := after.Turns[len(after.Turns)-1]
	receipt.TurnID = current.ID
	receipt.NativeJournalSHA256 = codeDigest(raw).SHA256
	receipt.Native.Actions = current.Actions
	edited, err := codeWorkspace(ctx, work, result)
	if err != nil || !codeTestsUnchanged(initial, edited) || !codeSourceChanged(initial, edited) {
		return failure(task.CodeIntegrityFailed)
	}
	receipt.OriginalTestsUnchanged = true
	checked, checkErr := adapter.RunCLIWithOutputBudget(ctx, env.Code.CheckArgv[0], work, []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=" + home, "LANG=C.UTF-8", "PYTHONDONTWRITEBYTECODE=1"}, nil, env.Code.MaxOutputBytes, env.Code.MaxOutputBytes, env.Code.MaxOutputBytes, env.Code.CheckArgv[1:]...)
	receipt.FinalCheck = &codeCheckReceipt{Argv: append([]string(nil), env.Code.CheckArgv...), CWD: ".", ExitCode: checked.ExitCode, StartedAt: checked.StartedAt, CompletedAt: checked.CompletedAt, Stdout: codeDigest(checked.Stdout), Stderr: codeDigest(checked.Stderr)}
	afterCheck, treeErr := codeWorkspace(ctx, work, result)
	receipt.ResultManifest = codeManifest(afterCheck)
	if treeErr != nil || !codeTestsUnchanged(initial, afterCheck) || !codeSameTree(edited, afterCheck) {
		return codeCheckFailure(receipt, output, checked, task.CodeIntegrityFailed, ctx)
	}
	if int64(len(checked.Stdout)+len(checked.Stderr)) > env.Code.MaxOutputBytes {
		return codeCheckFailure(receipt, output, checked, task.CodeOutputLimited, ctx)
	}
	if errors.Is(checkErr, adapter.ErrOutputLimit) {
		return codeCheckFailure(receipt, output, checked, task.CodeOutputLimited, ctx)
	}
	if checkErr != nil || checked.ExitCode != 0 {
		return codeCheckFailure(receipt, output, checked, task.CodeCheckFailed, ctx)
	}
	patch, err := codePatch(initial, afterCheck)
	if err != nil {
		return failure(task.CodeIntegrityFailed)
	}
	patchDigest := codeDigest(patch)
	receipt.Patch = &patchDigest
	receipt.Outcome = "succeeded"
	if err = writeCodeDelivery(work, result, receipt, patch, checked.Stdout, checked.Stderr); err != nil {
		return failure(task.CodeOutputLimited)
	}
	return task.Execution{Text: current.Text, SessionID: id, HistoryDir: history}, nil
}

func codeCheckFailure(receipt codeReceipt, native, check adapter.CommandOutput, code string, ctx context.Context) (task.Execution, error) {
	if ctx.Err() != nil {
		return task.Execution{}, ctx.Err()
	}
	receipt.Outcome = "failed"
	receipt.ErrorCode = code
	raw, _ := json.Marshal(receipt)
	if len(raw) > task.MaxCodeReceiptBytes {
		raw = []byte(`{"schema":"codex-code-receipt.v1","outcome":"failed","error_code":"code_output_limited"}`)
		code = task.CodeOutputLimited
	}
	f := &task.CodeFailure{Code: code, Receipt: raw, NativeStdout: native.Stdout, NativeStderr: native.Stderr, CheckStdout: check.Stdout, CheckStderr: check.Stderr}
	if err := f.Validate(); err != nil {
		return task.Execution{}, fmt.Errorf("code failure exceeded its diagnostic budget")
	}
	return task.Execution{}, f
}
func codeOutside(parent, child string) bool {
	rel, e := filepath.Rel(parent, child)
	return e == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

type codeContent struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}
type codeCheckReceipt struct {
	Argv        []string    `json:"argv"`
	CWD         string      `json:"cwd"`
	ExitCode    int         `json:"exit_code"`
	StartedAt   time.Time   `json:"started_at"`
	CompletedAt time.Time   `json:"completed_at"`
	Stdout      codeContent `json:"stdout"`
	Stderr      codeContent `json:"stderr"`
}
type codeNativeReceipt struct {
	ExitCode int          `json:"exit_code"`
	Stdout   codeContent  `json:"stdout"`
	Stderr   codeContent  `json:"stderr"`
	Actions  []codeAction `json:"actions,omitempty"`
}
type codeReceipt struct {
	Phase                  string                  `json:"phase,omitempty"`
	Reason                 string                  `json:"reason,omitempty"`
	Schema                 string                  `json:"schema"`
	Outcome                string                  `json:"outcome"`
	ErrorCode              string                  `json:"error_code,omitempty"`
	SessionID              string                  `json:"session_id,omitempty"`
	TurnID                 string                  `json:"turn_id,omitempty"`
	NativeJournalSHA256    string                  `json:"native_journal_sha256,omitempty"`
	ParentManifest         map[string]codeFileMeta `json:"parent_manifest,omitempty"`
	ResultManifest         map[string]codeFileMeta `json:"result_manifest,omitempty"`
	Native                 *codeNativeReceipt      `json:"native,omitempty"`
	FinalCheck             *codeCheckReceipt       `json:"final_check,omitempty"`
	Patch                  *codeContent            `json:"patch,omitempty"`
	OriginalTestsUnchanged bool                    `json:"original_tests_unchanged"`
}
