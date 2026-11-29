package qwencode

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/intSheep/AgentMoor/internal/task"
)

func (a Adapter) IsolatedModelProtocol() task.ModelProtocol { return task.ModelChatCompletions }

func modelSettings(env task.Environment) (task.ModelConfig, error) {
	var m task.ModelConfig
	if env.Model != nil {
		m = *env.Model
	} else {
		model := os.Getenv("QWEN_MODEL")
		if model == "" {
			model = os.Getenv("OPENAI_MODEL")
		}
		m = task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: os.Getenv("OPENAI_BASE_URL"), APIKey: os.Getenv("OPENAI_API_KEY"), Model: model, CAFile: os.Getenv("NODE_EXTRA_CA_CERTS"), FileTool: os.Getenv("QWEN_FILE_TOOL"), MaxOutputTokens: 1024}

	}
	u, err := url.Parse(m.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" ||
		m.Protocol != task.ModelChatCompletions || m.Model == "" || len(m.Model) > 256 || strings.ContainsFunc(m.Model, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) ||
		m.APIKey == "" || len(m.APIKey) > 16384 || strings.ContainsAny(m.APIKey, "\x00\r\n") || m.MaxOutputTokens < 1 || m.MaxOutputTokens > 16384 || (m.CAFile != "" && !filepath.IsAbs(m.CAFile)) {
		return m, fmt.Errorf("invalid fixed Qwen model configuration")
	}
	return m, nil
}

func modelEnvironment(env task.Environment, m task.ModelConfig) []string {
	vars := []string{"HOME=" + env.Home, "QWEN_HOME=" + filepath.Join(env.Home, ".qwen"), "QWEN_RUNTIME_DIR=" + filepath.Join(env.Home, ".qwen"), "QWEN_CONVERSATIONS_DIR=" + filepath.Join(env.Home, ".qwen", "conversations"),
		"QWEN_CODE_MCP_APPROVALS_PATH=" + filepath.Join(env.Home, ".qwen", "mcp-approvals.json"), "QWEN_CODE_HOOK_APPROVALS_PATH=" + filepath.Join(env.Home, ".qwen", "hook-approvals.json"), "QWEN_CODE_TRUSTED_FOLDERS_PATH=" + filepath.Join(env.Home, ".qwen", "trusted-folders.json"),
		"QWEN_CODE_SYSTEM_SETTINGS_PATH=" + filepath.Join(env.Home, "system-settings.json"), "QWEN_CODE_SYSTEM_DEFAULTS_PATH=" + filepath.Join(env.Home, "system-defaults.json"),
		"XDG_CONFIG_HOME=" + filepath.Join(env.Home, "config"), "XDG_CACHE_HOME=" + filepath.Join(env.Home, "cache"), "XDG_STATE_HOME=" + filepath.Join(env.Home, "state"), "XDG_DATA_HOME=" + filepath.Join(env.Home, "data"), "TMPDIR=" + filepath.Join(env.Home, "tmp"),
		"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "CI=true", "TERM=dumb", "NO_COLOR=1", "DO_NOT_TRACK=1", "DISABLE_TELEMETRY=1", "NODE_DISABLE_COMPILE_CACHE=1", "QWEN_DISABLE_AUTO_TITLE=1",
		"OPENAI_BASE_URL=" + m.BaseURL, "OPENAI_API_KEY=" + m.APIKey, "OPENAI_MODEL=" + m.Model, "QWEN_CODE_MAX_OUTPUT_TOKENS=" + strconv.Itoa(m.MaxOutputTokens)}
	if m.CAFile != "" {
		vars = append(vars, "NODE_EXTRA_CA_CERTS="+m.CAFile)
	}
	return vars
}

func writePrivateFile(name string, raw []byte) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	closed := f.Close()
	if err != nil {
		return err
	}
	return closed
}

func outside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// ControlDir grants exactly one fresh directory, not authority over its parent.
// In particular, restored state.cwd never supplies an allocation path.
func privateAllocation(env task.Environment) (task.Environment, error) {
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || !filepath.IsAbs(env.ControlDir) {
		return env, fmt.Errorf("Qwen requires an explicitly assigned private controller")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return env, err
	}
	work, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return env, err
	}
	control, err := filepath.EvalSymlinks(env.ControlDir)
	if err != nil || control != env.ControlDir || filepath.Clean(control) != control {
		return env, fmt.Errorf("Qwen controller must be an exact canonical directory")
	}
	env.Home, env.Workspace = home, work
	for _, pair := range [][2]string{{home, work}, {work, home}, {home, control}, {control, home}, {work, control}, {control, work}} {
		if !outside(pair[0], pair[1]) {
			return env, fmt.Errorf("Qwen writable allocations must be disjoint")
		}
	}
	info, err := os.Lstat(control)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return env, fmt.Errorf("Qwen controller must be a private 0700 directory")
	}
	entries, err := os.ReadDir(control)
	if err != nil {
		return env, err
	}
	if len(entries) != 0 {
		return env, fmt.Errorf("Qwen controller must be fresh and empty")
	}
	return env, nil
}
