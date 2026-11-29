package qwencode

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
	"go.yaml.in/yaml/v3"
)

const reportName = "mcp__report__render"
const pluginName = "agentmoor-pins"
const pluginVersion = "1.0.0"

type fileTurn struct {
	tool, result, previous      string
	skills                      []task.LoadedSkill
	skillBody, skillDescription string
	resources                   []string
}

func (a Adapter) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, id string, restore task.RestoreHistory) (task.Execution, error) {
	if !spec.Valid() || spec.Mode != task.FileTurn || !asset.SafePath(result) || filepath.Base(result) != result || result == "." || (id == "") != (restore == nil) || (id != "" && !sessionfile.UUID(id)) {
		return task.Execution{}, fmt.Errorf("invalid Qwen file turn or pinned continuation")
	}
	var err error
	env, err = privateAllocation(env)
	if err != nil {
		return task.Execution{}, err
	}
	m, err := modelSettings(env)
	if err != nil {
		return task.Execution{}, err
	}
	if !filepath.IsAbs(m.FileTool) {
		return task.Execution{}, fmt.Errorf("Qwen requires an absolute deployment-selected report executable")
	}
	tool, err := filepath.EvalSymlinks(m.FileTool)
	if err != nil {
		return task.Execution{}, err
	}
	info, err := os.Stat(tool)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return task.Execution{}, fmt.Errorf("Qwen report tool must be an executable regular file")
	}
	for _, dir := range []string{env.Home, env.Workspace, env.ControlDir} {
		if !outside(dir, tool) {
			return task.Execution{}, fmt.Errorf("Qwen report tool must stay outside writable allocations")
		}
	}
	skills, err := loadedSkills(env)
	if err != nil {
		return task.Execution{}, err
	}
	file := &fileTurn{tool: tool, result: result, previous: filepath.Join("out", spec.Output), skills: skills}
	if len(skills) == 1 {
		root, err := os.OpenRoot(filepath.Dir(skills[0].Manifest))
		if err != nil {
			return task.Execution{}, err
		}
		raw, err := readFile(root, "SKILL.md", 32<<20)
		root.Close()
		if err != nil {
			return task.Execution{}, err
		}
		match := skillFrontmatter.FindSubmatch(raw)
		if match == nil {
			return task.Execution{}, fmt.Errorf("Qwen pin requires native manifest frontmatter")
		}
		var meta struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
		}
		d := yaml.NewDecoder(bytes.NewReader(match[1]))
		d.KnownFields(true)
		if d.Decode(&meta) != nil || meta.Name != skills[0].Name || strings.TrimSpace(meta.Description) == "" {
			return task.Execution{}, fmt.Errorf("Qwen currently supports literal inline Skill name and description")
		}
		var extra any
		if d.Decode(&extra) != io.EOF {
			return task.Execution{}, fmt.Errorf("multiple Qwen metadata documents")
		}
		file.skillBody = string(match[2])
		file.skillDescription = meta.Description
		root, err = os.OpenRoot(filepath.Dir(skills[0].Manifest))
		if err != nil {
			return task.Execution{}, err
		}
		err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && name != "SKILL.md" {
				file.resources = append(file.resources, filepath.ToSlash(name))
			}
			return nil
		})
		root.Close()
		if err != nil {
			return task.Execution{}, err
		}
	}
	if id == "" {
		id = uuid.NewString()
	}
	return runTurn(ctx, env, id, string(spec.Prompt()), restore, file)
}
