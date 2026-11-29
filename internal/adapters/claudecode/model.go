package claudecode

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

func (a Adapter) IsolatedModelProtocol() task.ModelProtocol { return task.ModelMessages }

// Only the trusted launcher supplies a guest profile. The native API token is
// the run-scoped gateway capability, never the shared upstream model key.
func modelEnvironment(env task.Environment) ([]string, string, error) {
	vars := []string{"HOME=" + env.Home, "CLAUDE_CONFIG_DIR=" + filepath.Join(env.Home, ".claude"),
		"TMPDIR=" + filepath.Join(env.Home, "tmp"), "XDG_CONFIG_HOME=" + filepath.Join(env.Home, "config"),
		"XDG_DATA_HOME=" + filepath.Join(env.Home, "data"), "XDG_STATE_HOME=" + filepath.Join(env.Home, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(env.Home, "cache"), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1", "DISABLE_PROMPT_CACHING=1", "ENABLE_TOOL_SEARCH=false",
		"MAX_THINKING_TOKENS=0", "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "MCP_TOOL_TIMEOUT=901000"}
	if env.Model == nil {
		for _, key := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS"} {
			if value, ok := os.LookupEnv(key); ok {
				vars = append(vars, key+"="+value)
			}
		}
		model := os.Getenv("ANTHROPIC_MODEL")
		if model == "" {
			model = "claude-sonnet-4-6"
		}
		return append(vars, "ANTHROPIC_MODEL="+model, "CLAUDE_CODE_MAX_OUTPUT_TOKENS=8192"), model, nil
	}
	m := *env.Model
	u, err := url.Parse(m.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || m.Protocol != task.ModelMessages || m.MaxOutputTokens < 1 || m.MaxOutputTokens > 16384 ||
		m.Model == "" || len(m.Model) > 256 || strings.ContainsFunc(m.Model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) ||
		m.APIKey == "" || len(m.APIKey) > 16384 || strings.ContainsAny(m.APIKey, "\x00\r\n") || (m.CAFile != "" && !filepath.IsAbs(m.CAFile)) {
		return nil, "", fmt.Errorf("invalid fixed Claude guest model configuration")
	}
	vars = append(vars, "ANTHROPIC_BASE_URL="+strings.TrimSuffix(m.BaseURL, "/"), "ANTHROPIC_AUTH_TOKEN="+m.APIKey,
		"ANTHROPIC_MODEL="+m.Model, "CLAUDE_CODE_MAX_OUTPUT_TOKENS="+strconv.Itoa(m.MaxOutputTokens))
	if m.CAFile != "" {
		vars = append(vars, "NODE_EXTRA_CA_CERTS="+m.CAFile)
	}
	return vars, m.Model, nil
}

func writePrivateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closed := f.Close()
	if err != nil {
		return err
	}
	return closed
}

func privateDirectory(home, path string) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("Claude native directory must stay in its private home")
	}
	if err := root.MkdirAll(rel, 0700); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return fmt.Errorf("Claude native directory must not contain symlinks")
	}
	return nil
}
