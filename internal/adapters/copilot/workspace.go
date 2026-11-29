package copilot

import (
	"bytes"
	"fmt"
	"go.yaml.in/yaml/v3"
	"io"
)

func workspaceMetadata(raw []byte, id string) error {
	var metadata struct {
		ID           string `yaml:"id"`
		Cwd          string `yaml:"cwd"`
		Client       string `yaml:"client_name"`
		LastClient   string `yaml:"last_client_name"`
		Name         string `yaml:"name"`
		UserNamed    bool   `yaml:"user_named"`
		SummaryCount int    `yaml:"summary_count"`
		ForkCount    int    `yaml:"fork_count"`
		Created      any    `yaml:"created_at"`
		Updated      any    `yaml:"updated_at"`
	}
	d := yaml.NewDecoder(bytes.NewReader(raw))
	d.KnownFields(true)
	if d.Decode(&metadata) != nil || metadata.ID != id || !validPath(metadata.Cwd) || metadata.Client != "github/cli" || metadata.LastClient != "github/cli" || metadata.UserNamed || metadata.SummaryCount != 0 || metadata.ForkCount != 0 {
		return fmt.Errorf("unsupported Copilot workspace metadata")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return fmt.Errorf("multiple Copilot workspace documents")
	}
	return nil
}
