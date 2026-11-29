package copilot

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
		m = task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: os.Getenv("COPILOT_PROVIDER_BASE_URL"), APIKey: os.Getenv("COPILOT_PROVIDER_API_KEY"), Model: os.Getenv("COPILOT_PROVIDER_MODEL_ID"), CAFile: os.Getenv("NODE_EXTRA_CA_CERTS"), FileTool: os.Getenv("COPILOT_FILE_TOOL"), MaxOutputTokens: 1024}

		if m.Model == "" {
			m.Model = "gpt-4.1"
		}
	}
	u, err := url.Parse(m.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" ||
		m.Protocol != task.ModelChatCompletions || m.Model == "" || len(m.Model) > 256 || strings.ContainsFunc(m.Model, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) ||
		m.APIKey == "" || len(m.APIKey) > 16384 || strings.ContainsAny(m.APIKey, "\x00\r\n") || m.MaxOutputTokens < 1 || m.MaxOutputTokens > 16384 || (m.CAFile != "" && !filepath.IsAbs(m.CAFile)) {
		return m, fmt.Errorf("invalid fixed Copilot model configuration")
	}
	return m, nil
}

func modelEnvironment(env task.Environment, m task.ModelConfig) []string {
	vars := []string{"HOME=" + env.Home, "COPILOT_HOME=" + filepath.Join(env.Home, ".copilot"), "COPILOT_CACHE_HOME=" + filepath.Join(env.Home, "cache"), "GH_CONFIG_DIR=" + filepath.Join(env.Home, "gh"),
		"XDG_CONFIG_HOME=" + filepath.Join(env.Home, "config"), "XDG_CACHE_HOME=" + filepath.Join(env.Home, "cache"), "XDG_STATE_HOME=" + filepath.Join(env.Home, "state"), "XDG_DATA_HOME=" + filepath.Join(env.Home, "data"), "TMPDIR=" + filepath.Join(env.Home, "tmp"),
		"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "COPILOT_OFFLINE=true", "COPILOT_AUTO_UPDATE=false", "COPILOT_TELEMETRY_DISABLED=true", "COPILOT_PLUGIN_DIR_ONLY=true", "COPILOT_DISABLE_LOGIN_SHELL_ENV=true", "COPILOT_DISABLE_RESUME_AUTO_CD=true", "COPILOT_MCP_TOOL_CACHE=false", "USE_TGREP=false", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "CI=true", "TERM=dumb", "DO_NOT_TRACK=1",
		"COPILOT_PROVIDER_TYPE=openai", "COPILOT_PROVIDER_WIRE_API=completions", "COPILOT_PROVIDER_BASE_URL=" + m.BaseURL, "COPILOT_PROVIDER_API_KEY=" + m.APIKey, "COPILOT_PROVIDER_MODEL_ID=" + m.Model, "COPILOT_PROVIDER_WIRE_MODEL=" + m.Model, "COPILOT_PROVIDER_MAX_PROMPT_TOKENS=131072", "COPILOT_PROVIDER_MAX_OUTPUT_TOKENS=" + strconv.Itoa(m.MaxOutputTokens)}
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
func privateAllocation(env task.Environment, trustedHomeController bool) (task.Environment, error) {
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || !filepath.IsAbs(env.ControlDir) {
		return env, fmt.Errorf("Copilot requires an explicitly assigned private controller")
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
		return env, fmt.Errorf("Copilot controller must be an exact canonical directory")
	}
	env.Home, env.Workspace = home, work
	for _, pair := range [][2]string{{home, work}, {work, home}, {home, control}, {control, home}, {work, control}, {control, work}} {
		if trustedHomeController && env.Model == nil && control == filepath.Join(home, "controller") && ((pair[0] == home && pair[1] == control) || (pair[0] == control && pair[1] == home)) {
			continue
		}
		if !outside(pair[0], pair[1]) {
			return env, fmt.Errorf("Copilot writable allocations must be disjoint")
		}
	}
	info, err := os.Lstat(control)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return env, fmt.Errorf("Copilot controller must be a private 0700 directory")
	}
	entries, err := os.ReadDir(control)
	if err != nil {
		return env, err
	}
	if len(entries) != 0 {
		return env, fmt.Errorf("Copilot controller must be fresh and empty")
	}
	return env, nil
}
