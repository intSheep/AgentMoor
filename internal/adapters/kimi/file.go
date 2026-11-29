package kimi

import (
	"bytes"
	"context"
	"fmt"
	"go.yaml.in/yaml/v3"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

const fileProfile = "agentmoor-file"
const filePrompt = "Use only the approved report tool for the assigned report operation."
const reportName = "mcp__report__render"

type fileTurn struct {
	tool, result, previous string
	skills                 []task.LoadedSkill
	skillBody              string
}

func (a Adapter) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, session string, restore task.RestoreHistory) (task.Execution, error) {
	if !spec.Valid() || spec.Mode != task.FileTurn || !asset.SafePath(result) || filepath.Base(result) != result || result == "." ||
		(session == "") != (restore == nil) || (session != "" && !nativeID(session)) {
		return task.Execution{}, fmt.Errorf("invalid Kimi file turn or pinned continuation")
	}
	var err error
	env, err = privateAllocation(env)
	if err != nil {
		return task.Execution{}, err
	}
	model, err := modelSettings(env)
	if err != nil {
		return task.Execution{}, err
	}
	tool := model.FileTool
	if !filepath.IsAbs(tool) {
		return task.Execution{}, fmt.Errorf("Kimi requires a deployment-selected absolute report tool")
	}
	tool, err = filepath.EvalSymlinks(tool)
	if err != nil {
		return task.Execution{}, err
	}
	stat, err := os.Stat(tool)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0111 == 0 {
		return task.Execution{}, fmt.Errorf("Kimi report tool must be an executable regular file")
	}
	for _, dir := range []string{env.Home, env.Workspace, env.ControlDir} {
		if !outside(dir, tool) {
			return task.Execution{}, fmt.Errorf("Kimi report tool must be outside writable allocations")
		}
	}
	skills, err := loadedSkills(env)
	if err != nil {
		return task.Execution{}, err
	}
	var body string
	if len(skills) == 1 {
		root, err := os.OpenRoot(filepath.Dir(skills[0].Manifest))
		if err != nil {
			return task.Execution{}, err
		}
		raw, err := readFile(root, "SKILL.md", 32<<20)
		root.Close()
		if err != nil {
			return task.Execution{}, fmt.Errorf("invalid Kimi pinned manifest")
		}
		match := skillFrontmatter.FindSubmatch(raw)
		if match == nil {
			return task.Execution{}, fmt.Errorf("Kimi pin requires native SKILL frontmatter")
		}
		// The native Skill loader can substitute placeholders and change execution
		// context. This initial shape preserves literal instructions plus ARGUMENTS.
		var metadata struct {
			Name        string `yaml:"name"`
			Description string `yaml:"description"`
		}
		decoder := yaml.NewDecoder(bytes.NewReader(match[1]))
		decoder.KnownFields(true)
		if decoder.Decode(&metadata) != nil || metadata.Name != skills[0].Name || strings.TrimSpace(metadata.Description) == "" {
			return task.Execution{}, fmt.Errorf("Kimi currently requires literal inline Skill name/description frontmatter")
		}
		var trailing any
		if decoder.Decode(&trailing) != io.EOF {
			return task.Execution{}, fmt.Errorf("Kimi pin contains multiple metadata documents")
		}
		body = strings.TrimSpace(string(match[2]))
		if nativeSkillPlaceholder.MatchString(body) {
			return task.Execution{}, fmt.Errorf("Kimi currently requires literal Skill instructions without parameter expansion")
		}
	}
	return runTurn(ctx, env, session, string(spec.Prompt()), restore, &fileTurn{tool: tool, result: result, previous: filepath.Join("out", spec.Output), skills: skills, skillBody: body})
}
