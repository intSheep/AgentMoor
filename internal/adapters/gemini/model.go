package gemini

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/intSheep/AgentMoor/internal/task"
)

var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func (a Adapter) IsolatedModelProtocol() task.ModelProtocol { return task.ModelGenerateContent }

// A typed guest profile never borrows model credentials or configuration from
// the host. Gemini's native x-goog-api-key holds only the delegated capability.
func modelEnvironment(env task.Environment) ([]string, string, int, error) {
	vars := []string{"HOME=" + env.Home, "GEMINI_CLI_HOME=" + env.Home,
		"TMPDIR=" + filepath.Join(env.Home, "tmp"), "XDG_CONFIG_HOME=" + filepath.Join(env.Home, "config"),
		"XDG_DATA_HOME=" + filepath.Join(env.Home, "data"), "XDG_STATE_HOME=" + filepath.Join(env.Home, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(env.Home, "cache"), "GEMINI_CLI_NO_RELAUNCH=1", "CI=1", "TERM=dumb"}
	if env.Model == nil {
		for _, key := range []string{"GEMINI_API_KEY", "GOOGLE_GEMINI_BASE_URL", "NODE_EXTRA_CA_CERTS"} {
			if value, ok := os.LookupEnv(key); ok {
				vars = append(vars, key+"="+value)
			}
		}
		model := os.Getenv("GEMINI_MODEL")
		if model == "" {
			model = "gemini-2.5-flash"
		}
		return vars, model, 2048, nil
	}
	m := *env.Model
	u, err := url.Parse(m.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || m.Protocol != task.ModelGenerateContent || !modelName.MatchString(m.Model) ||
		m.MaxOutputTokens < 1 || m.MaxOutputTokens > 16384 || m.APIKey == "" || len(m.APIKey) > 16384 || strings.ContainsAny(m.APIKey, "\x00\r\n") || (m.CAFile != "" && !filepath.IsAbs(m.CAFile)) {
		return nil, "", 0, fmt.Errorf("invalid fixed Gemini guest model configuration")
	}
	vars = append(vars, "GEMINI_API_KEY="+m.APIKey, "GOOGLE_GEMINI_BASE_URL="+strings.TrimSuffix(m.BaseURL, "/"))
	if m.CAFile != "" {
		vars = append(vars, "NODE_EXTRA_CA_CERTS="+m.CAFile)
	}
	return vars, m.Model, m.MaxOutputTokens, nil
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
	rel, err := filepath.Rel(home, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("Gemini directory must stay in private home")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(rel, 0700); err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path {
		return fmt.Errorf("Gemini private directory must not contain symlinks")
	}
	return nil
}
