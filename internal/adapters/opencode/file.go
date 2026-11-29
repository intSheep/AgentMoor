package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (a Adapter) IsolatedModelProtocol() task.ModelProtocol { return task.ModelChatCompletions }

func (a Adapter) SkillDirectory(env task.Environment, name string) (string, error) {
	if !filepath.IsAbs(env.Home) || !skillName.MatchString(name) {
		return "", fmt.Errorf("OpenCode skills require a private absolute home and valid name")
	}
	return filepath.Join(env.Home, "pinned-skills", name), nil
}

func loadedSkills(env task.Environment) ([]task.LoadedSkill, error) {
	if len(env.Skills) > task.MaxSkills {
		return nil, fmt.Errorf("too many OpenCode skill pins")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var loaded []task.LoadedSkill
	for _, skill := range env.Skills {
		if !skillName.MatchString(skill.Name) || seen[skill.Name] || !filepath.IsAbs(skill.Manifest) {
			return nil, fmt.Errorf("invalid or duplicate OpenCode skill pin")
		}
		manifest, err := filepath.EvalSymlinks(skill.Manifest)
		if err != nil || manifest != filepath.Join(home, "pinned-skills", skill.Name, "SKILL.md") {
			return nil, fmt.Errorf("OpenCode skill must stay at its assigned private manifest")
		}
		stat, err := os.Stat(manifest)
		if err != nil || !stat.Mode().IsRegular() {
			return nil, fmt.Errorf("OpenCode skill requires a regular manifest")
		}
		root, err := os.OpenRoot(filepath.Dir(manifest))
		if err != nil {
			return nil, err
		}
		err = fs.WalkDir(root.FS(), ".", func(name string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if name != "SKILL.md" && filepath.Base(name) == "SKILL.md" {
				return fmt.Errorf("nested OpenCode skill manifests are ambiguous")
			}
			return nil
		})
		root.Close()
		if err != nil {
			return nil, err
		}
		seen[skill.Name] = true
		loaded = append(loaded, task.LoadedSkill{Name: skill.Name, Manifest: manifest})
	}
	return loaded, nil
}

type fileTurn struct {
	tool, result, previous string
	skills                 []task.LoadedSkill
}

func (a Adapter) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, session string, restore task.RestoreHistory) (task.Execution, error) {
	if !spec.Valid() || spec.Mode != task.FileTurn || !asset.SafePath(result) || filepath.Base(result) != result ||
		(session == "") != (restore == nil) || (session != "" && !sessionfile.OpenCodeID.MatchString(session)) {
		return task.Execution{}, fmt.Errorf("OpenCode file turn requires a fresh result and pinned continuation")
	}
	tool := os.Getenv("OPENCODE_FILE_TOOL")
	if env.Model != nil {
		tool = env.Model.FileTool
	}
	if !filepath.IsAbs(tool) {
		return task.Execution{}, fmt.Errorf("OpenCode requires a deployment-selected absolute file tool")
	}
	tool, err := filepath.EvalSymlinks(tool)
	if err != nil {
		return task.Execution{}, err
	}
	stat, err := os.Stat(tool)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0111 == 0 {
		return task.Execution{}, fmt.Errorf("OpenCode file tool must be an executable regular file")
	}
	for _, directory := range []string{env.Home, env.Workspace} {
		directory, err = filepath.EvalSymlinks(directory)
		if err != nil {
			return task.Execution{}, err
		}
		rel, err := filepath.Rel(directory, tool)
		if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return task.Execution{}, fmt.Errorf("OpenCode file tool must stay outside the writable allocation")
		}
	}
	skills, err := loadedSkills(env)
	if err != nil {
		return task.Execution{}, err
	}
	var prompt bytes.Buffer
	prompt.WriteString(spec.Instruction)
	if len(skills) != 0 {
		prompt.WriteString("\n\nUse these pinned native skills before rendering the report:\n")
		for _, skill := range skills {
			fmt.Fprintf(&prompt, "%s: %s\n", skill.Name, skill.Manifest)
		}
	}
	return runTurn(ctx, env, prompt.Bytes(), session, restore, &fileTurn{tool: tool, result: result, previous: filepath.Join("out", spec.Output), skills: skills})
}

func (f fileTurn) configure(cfg map[string]any, workspace string) {
	permission := map[string]any{"*": "deny", "report_render": "allow"}
	names := map[string]string{"*": "deny"}
	paths, manifests := []string{}, map[string]string{}
	for _, skill := range f.skills {
		names[skill.Name] = "allow"
		paths = append(paths, filepath.Dir(skill.Manifest))
		manifests[skill.Name] = skill.Manifest
	}
	permission["skill"] = names
	cfg["permission"], cfg["skills"] = permission, map[string]any{"paths": paths}
	vars := map[string]string{"REPORT_RESULT": f.result, "REPORT_PREVIOUS": f.previous}
	if len(manifests) != 0 {
		raw, _ := json.Marshal(manifests)
		vars["AGENTMOOR_SKILLS"] = string(raw)
	}
	cfg["mcp"] = map[string]any{"report": map[string]any{"type": "local", "command": []string{f.tool}, "cwd": workspace,
		"environment": vars, "timeout": int(task.Timeout/time.Millisecond) + 1000}}
	for key, value := range map[string]any{"snapshot": false, "lsp": false, "formatter": false, "share": "disabled", "autoupdate": false} {
		cfg[key] = value
	}
}
