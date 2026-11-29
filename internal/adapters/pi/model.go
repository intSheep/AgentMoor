package pi

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/intSheep/AgentMoor/internal/task"
)

// The guest receives only a run-scoped capability. The real provider key stays
// at the external gateway; native configuration references this environment key.
func modelSettings(env task.Environment) (task.ModelConfig, error) {
	var model task.ModelConfig
	if env.Model != nil {
		model = *env.Model
		if model.Protocol != task.ModelChatCompletions || model.BaseURL == "" || model.Model == "" || model.MaxOutputTokens < 1 || model.MaxOutputTokens > 16384 ||
			(model.CAFile != "" && !filepath.IsAbs(model.CAFile)) {
			return model, fmt.Errorf("invalid fixed Pi guest model configuration")
		}
	} else {
		model = task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: os.Getenv("OPENAI_BASE_URL"), APIKey: os.Getenv("OPENAI_API_KEY"),
			Model: os.Getenv("PI_MODEL"), CAFile: os.Getenv("NODE_EXTRA_CA_CERTS"), MaxOutputTokens: 8192}
		if model.BaseURL == "" {
			model.BaseURL = "https://api.openai.com/v1"
		}
		if model.Model == "" {
			model.Model = "gpt-4.1"
		}
	}
	endpoint, err := url.Parse(model.BaseURL)
	if err != nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || endpoint.Opaque != "" {
		return model, fmt.Errorf("invalid operator Pi model endpoint")
	}
	if len(model.APIKey) == 0 || len(model.APIKey) > 16384 || strings.ContainsAny(model.APIKey, "\x00\r\n") {
		return model, fmt.Errorf("Pi requires an operator model API key")
	}
	if len(model.Model) > 256 || strings.ContainsFunc(model.Model, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return model, fmt.Errorf("invalid operator Pi model ID")
	}
	return model, nil
}

func privateDirectory(home, directory string) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	rel, err := filepath.Rel(home, directory)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return fmt.Errorf("Pi native directory must stay in its private home")
	}
	if err := root.Mkdir(rel, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	stat, err := root.Lstat(rel)
	if err != nil || !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("Pi native directory must be a private directory")
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}
