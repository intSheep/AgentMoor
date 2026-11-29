package kimi

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
)

func (a Adapter) ExecuteTask(ctx context.Context, env task.Environment, spec task.Spec) (task.Execution, error) {
	if spec.Mode != "" && spec.Mode != task.TextTurn {
		return task.Execution{}, fmt.Errorf("Kimi only implements text turns")
	}
	if env.Model != nil {
		return runTurn(ctx, env, "", string(spec.Prompt()), nil, nil)
	}
	return runText(ctx, env, "", string(spec.Prompt()), nil)
}

func (a Adapter) ContinueTask(ctx context.Context, env task.Environment, id, message string, restore task.RestoreHistory) (task.Execution, error) {
	if !nativeID(id) || restore == nil {
		return task.Execution{}, fmt.Errorf("Kimi continuation needs an original ID and pinned history")
	}
	if env.Model != nil {
		return runTurn(ctx, env, id, message, restore, nil)
	}
	return runText(ctx, env, id, message, restore)
}

func goalCommand(message string) bool {
	space := func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' }
	message = strings.TrimFunc(message, space)
	if !strings.HasPrefix(message, "/goal") {
		return false
	}
	remaining := strings.TrimPrefix(message, "/goal")
	if remaining == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(remaining)
	return space(first)
}

func runText(ctx context.Context, env task.Environment, assigned, prompt string, restore task.RestoreHistory) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	// This pinned CLI requires a prompt argument; it has no stdin prompt mode.
	// Stay below the per-argument limit on Linux as well as the stdout bound.
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || len(env.Skills) != 0 || len(prompt) > 64<<10 || strings.ContainsRune(prompt, '\x00') || goalCommand(prompt) {
		return task.Execution{}, fmt.Errorf("unsupported Kimi text allocation or native control command")
	}
	cwd, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return task.Execution{}, err
	}
	base := os.Getenv("OPENAI_BASE_URL")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	endpoint, err := url.Parse(base)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return task.Execution{}, fmt.Errorf("invalid operator Kimi endpoint")
	}
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		return task.Execution{}, fmt.Errorf("Kimi needs an operator model credential")
	}
	model := os.Getenv("KIMI_MODEL")
	if model == "" {
		model = "gpt-4.1"
	}
	if len(model) > 256 || strings.ContainsFunc(model, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return task.Execution{}, fmt.Errorf("invalid operator Kimi model")
	}
	native := filepath.Join(env.Home, ".kimi-code")
	if err := os.Mkdir(native, 0700); err != nil {
		return task.Execution{}, err
	}
	skills := filepath.Join(native, "skills")
	if err := os.Mkdir(skills, 0700); err != nil {
		return task.Execution{}, err
	}
	config := "default_model = \"agentmoor\"\ntelemetry = false\nauto_session_title = false\nbuiltin_product_skills = false\nhooks = []\n" +
		"[providers.agentmoor]\ntype = \"openai\"\nbase_url = " + strconv.Quote(base) + "\napi_key_env = \"OPENAI_API_KEY\"\n" +
		"[models.agentmoor]\nprovider = \"agentmoor\"\nmodel = " + strconv.Quote(model) + "\nmax_context_size = 262144\n" +
		"[thinking]\nenabled = false\n[tools]\ndisabled = [\"select_tools\"]\n[workspace]\nrequire_trust = true\n" +
		"[loop_control]\nmax_steps_per_turn = 1\n[watch]\nenabled = false\n[task]\nkeep_alive_on_exit = false\nprint_background_mode = \"exit\"\n"
	if err := os.WriteFile(filepath.Join(native, "config.toml"), []byte(config), 0600); err != nil {
		return task.Execution{}, err
	}
	if err := os.WriteFile(filepath.Join(native, "text-agent.md"), []byte(textAgent), 0600); err != nil {
		return task.Execution{}, err
	}
	history := filepath.Join(native, "sessions")
	var before wireProof
	args := []string{"--skills-dir", skills, "-m", modelAlias, "--output-format", "stream-json"}
	if restore != nil {
		if err := restore.Files(history); err != nil {
			return task.Execution{}, err
		}
		directory, err := assignedSession(ctx, history, assigned, cwd)
		if err != nil {
			return task.Execution{}, err
		}
		if err := onlyAssignedHistory(ctx, history, directory); err != nil {
			return task.Execution{}, err
		}
		before, err = inspectTextSession(ctx, directory, assigned, cwd)
		if err != nil {
			return task.Execution{}, err
		}
		args = append(args, "-S", assigned)
	} else {
		args = append(args, "--agent-file", filepath.Join(native, "text-agent.md"))
	}
	args = append(args, "-p", prompt)
	vars := []string{"HOME=" + env.Home, "KIMI_CODE_HOME=" + native, "OPENAI_API_KEY=" + key,
		"KIMI_CODE_TRUST_WORKSPACE=0", "KIMI_CODE_NO_AUTO_UPDATE=1", "KIMI_DISABLE_TELEMETRY=1", "KIMI_DISABLE_CRON=1", "KIMI_CODE_WATCH=0",
		"KIMI_CODE_BACKGROUND_KEEP_ALIVE_ON_EXIT=0", "KIMI_CODE_BACKGROUND_PRINT_BACKGROUND_MODE=exit"}
	if cert, ok := os.LookupEnv("NODE_EXTRA_CA_CERTS"); ok {
		vars = append(vars, "NODE_EXTRA_CA_CERTS="+cert)
	}
	var stdout bytes.Buffer
	if err := adapter.RunCLI(ctx, env.Executable, cwd, vars, &stdout, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	id, text, err := textResult(stdout.Bytes(), assigned)
	if err != nil {
		return task.Execution{}, err
	}
	directory, err := assignedSession(ctx, history, id, cwd)
	if err != nil {
		return task.Execution{}, err
	}
	after, err := inspectTextSession(ctx, directory, id, cwd)
	if err != nil {
		return task.Execution{}, err
	}
	if after.Input != prompt || after.Text != text || (restore == nil && after.Turn != 0) ||
		(restore != nil && (after.Turn != before.Turn+1 || after.PromptID == before.PromptID || len(after.Raw) <= len(before.Raw) || !bytes.HasPrefix(after.Raw, before.Raw))) {
		return task.Execution{}, fmt.Errorf("Kimi did not append the assigned complete text turn")
	}
	return task.Execution{Text: text, SessionID: id, HistoryDir: history}, nil
}

// A Session asset contains one native bucket/session subtree. Do not let an
// otherwise valid selected tree hide extra indexes or alternate session data
// at the root where the native CLI also performs its lookup.
func onlyAssignedHistory(ctx context.Context, history, directory string) error {
	relative, err := filepath.Rel(history, directory)
	if err != nil || !filepath.IsLocal(relative) {
		return fmt.Errorf("invalid Kimi restored history root")
	}
	selected := filepath.ToSlash(relative)
	parts := strings.Split(selected, "/")
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "wd_") || !nativeID(parts[1]) {
		return fmt.Errorf("unsupported Kimi restored session layout")
	}
	root, err := os.OpenRoot(history)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported Kimi restored file type")
		}
		if name == "." || name == parts[0] && entry.IsDir() || name == selected || strings.HasPrefix(name, selected+"/") {
			return nil
		}
		return fmt.Errorf("Kimi restore contains data outside its assigned session")
	})
}

func textResult(raw []byte, assigned string) (string, string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	var version, answer, hint bool
	var id, text string
	for scanner.Scan() {
		o, err := object(scanner.Bytes())
		if err != nil || hint {
			return "", "", fmt.Errorf("invalid Kimi print stream")
		}
		role, err := stringField(o, "role")
		if err != nil {
			return "", "", err
		}
		if !version {
			if role != "meta" || onlyKeys(o, "role", "type", "version") != nil || equalField(o, "type", "system.version") != nil || equalField(o, "version", "2.8.1") != nil {
				return "", "", fmt.Errorf("Kimi print stream has the wrong version")
			}
			version = true
			continue
		}
		if role == "assistant" && !answer {
			if onlyKeys(o, "role", "content") != nil {
				return "", "", fmt.Errorf("Kimi emitted a non-text assistant event")
			}
			text, err = stringField(o, "content")
			if err != nil || strings.TrimSpace(text) == "" {
				return "", "", fmt.Errorf("Kimi emitted no text")
			}
			answer = true
			continue
		}
		if role != "meta" || !answer || onlyKeys(o, "role", "type", "session_id", "command", "content") != nil || equalField(o, "type", "session.resume_hint") != nil {
			return "", "", fmt.Errorf("Kimi emitted an unsupported or incomplete turn")
		}
		id, err = stringField(o, "session_id")
		if err != nil || !nativeID(id) || (assigned != "" && id != assigned) {
			return "", "", fmt.Errorf("Kimi returned a different native session identity")
		}
		hint = true
	}
	if scanner.Err() != nil || !version || !answer || !hint {
		return "", "", fmt.Errorf("Kimi print stream did not finish")
	}
	return id, text, nil
}
