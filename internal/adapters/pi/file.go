package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

var nativeSkillName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (a Adapter) SkillDirectory(env task.Environment, name string) (string, error) {
	if !filepath.IsAbs(env.Home) || !nativeSkillName.MatchString(name) {
		return "", fmt.Errorf("Pi skills require a private absolute home and a valid name")
	}
	return filepath.Join(env.Home, ".pi", "agent", "skills", name), nil
}

func loadedSkills(env task.Environment) ([]task.LoadedSkill, error) {
	if len(env.Skills) == 0 {
		return nil, nil
	}
	if len(env.Skills) > task.MaxSkills || !filepath.IsAbs(env.Home) {
		return nil, fmt.Errorf("invalid Pi private skills")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(home, ".pi", "agent", "skills")
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return nil, fmt.Errorf("Pi skill root must stay in its private home")
	}
	seen := map[string]bool{}
	var loaded []task.LoadedSkill
	for _, skill := range env.Skills {
		if !nativeSkillName.MatchString(skill.Name) || seen[skill.Name] || !filepath.IsAbs(skill.Manifest) {
			return nil, fmt.Errorf("invalid or duplicate Pi skill")
		}
		manifest, err := filepath.EvalSymlinks(skill.Manifest)
		if err != nil || manifest != filepath.Join(root, skill.Name, "SKILL.md") {
			return nil, fmt.Errorf("Pi skill manifest must be in its assigned private directory")
		}
		stat, err := os.Stat(manifest)
		if err != nil || !stat.Mode().IsRegular() {
			return nil, fmt.Errorf("Pi skill requires a regular SKILL.md")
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

// ExecuteFile exposes only the deployment-selected report renderer and read.
// Customer programs and Skill scripts run behind that native tool inside the
// assigned guest; this adapter is not an isolation mechanism.
func (a Adapter) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, session string, restore task.RestoreHistory) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if !spec.Valid() || spec.Mode != task.FileTurn || !asset.SafePath(result) || filepath.Base(result) != result ||
		!filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || (session == "") != (restore == nil) || (session != "" && !nativeID(session)) {
		return task.Execution{}, fmt.Errorf("Pi file turn requires private paths, a fresh result name and pinned continuation")
	}
	model, err := modelSettings(env)
	if err != nil {
		return task.Execution{}, err
	}
	tool := model.FileTool
	if env.Model == nil {
		tool = os.Getenv("PI_FILE_TOOL")
	}
	if !filepath.IsAbs(tool) {
		return task.Execution{}, fmt.Errorf("Pi file turn requires a deployment-selected absolute file tool")
	}
	tool, err = filepath.EvalSymlinks(tool)
	if err != nil {
		return task.Execution{}, err
	}
	stat, err := os.Stat(tool)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0111 == 0 {
		return task.Execution{}, fmt.Errorf("Pi file tool must be an executable regular file")
	}
	for _, directory := range []string{env.Home, env.Workspace} {
		directory, err = filepath.EvalSymlinks(directory)
		if err != nil {
			return task.Execution{}, err
		}
		rel, err := filepath.Rel(directory, tool)
		if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return task.Execution{}, fmt.Errorf("Pi file tool must be outside the writable allocation")
		}
	}
	skills, err := loadedSkills(env)
	if err != nil {
		return task.Execution{}, err
	}
	var prompt bytes.Buffer
	prompt.WriteString(spec.Instruction)
	if len(skills) > 0 {
		prompt.WriteString("\n\nUse the following pinned native skills for this turn:\n")
		for _, skill := range skills {
			fmt.Fprintf(&prompt, "%s: %s\n", skill.Name, skill.Manifest)
		}
	}
	if session == "" {
		session = uuid.NewString()
	}
	return runTurn(ctx, env, session, prompt.Bytes(), restore, &fileTurn{tool: tool, result: result, previous: filepath.Join("out", spec.Output), skills: skills})
}

func (f fileTurn) configure(agentDir, workspace string) error {
	vars := map[string]string{"REPORT_RESULT": f.result, "REPORT_PREVIOUS": f.previous}
	if len(f.skills) > 0 {
		paths := map[string]string{}
		for _, skill := range f.skills {
			paths[skill.Name] = skill.Manifest
		}
		raw, err := json.Marshal(paths)
		if err != nil {
			return err
		}
		vars["AGENTMOOR_SKILLS"] = string(raw)
	}
	config := map[string]any{"mcpServers": map[string]any{"report": map[string]any{
		"command": f.tool, "cwd": workspace, "env": vars, "exposure": "hidden", "toolExposure": map[string]string{"render": "direct"},
		// The original task deadline and cancellation stop the sandbox first;
		// the native client's default 60-second timeout must not replace it.
		"timeout": int(task.Timeout/time.Second) + 1,
	}}}
	raw, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(agentDir, "mcp.json"), raw)
}
