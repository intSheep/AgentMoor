package claudecode

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func (a Adapter) SkillDirectory(env task.Environment, name string) (string, error) {
	if !filepath.IsAbs(env.Home) || !skillName.MatchString(name) {
		return "", fmt.Errorf("Claude skills require a private absolute home and valid name")
	}
	return filepath.Join(env.Home, "pinned-plugin", "skills", name), nil
}

func loadedSkills(env task.Environment) ([]task.LoadedSkill, error) {
	if len(env.Skills) == 0 {
		return nil, nil
	}
	if len(env.Skills) != 1 {
		return nil, fmt.Errorf("Claude currently supports exactly one explicit skill pin per file turn")
	}
	skill := env.Skills[0]
	if !skillName.MatchString(skill.Name) || !filepath.IsAbs(skill.Manifest) {
		return nil, fmt.Errorf("invalid Claude skill pin")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return nil, err
	}
	manifest, err := filepath.EvalSymlinks(skill.Manifest)
	expected := filepath.Join(home, "pinned-plugin", "skills", skill.Name, "SKILL.md")
	if err != nil || manifest != expected {
		return nil, fmt.Errorf("Claude skill must stay at its assigned private manifest")
	}
	stat, err := os.Lstat(manifest)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("Claude skill requires a regular SKILL.md")
	}
	for path, only := range map[string]string{filepath.Join(home, "pinned-plugin"): "skills", filepath.Join(home, "pinned-plugin", "skills"): skill.Name} {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		if len(entries) != 1 || entries[0].Name() != only || !entries[0].IsDir() {
			return nil, fmt.Errorf("Claude private plugin must contain only its assigned skill package")
		}
	}
	root, err := os.OpenRoot(filepath.Dir(manifest))
	if err != nil {
		return nil, err
	}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 || (name != "SKILL.md" && filepath.Base(name) == "SKILL.md") {
			return fmt.Errorf("Claude skill package contains an ambiguous manifest or symlink")
		}
		return nil
	})
	root.Close()
	if err != nil {
		return nil, err
	}
	return []task.LoadedSkill{{Name: skill.Name, Manifest: manifest}}, nil
}

type fileTurn struct {
	tool, result, previous string
	skills                 []task.LoadedSkill
}

func (a Adapter) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, session string, restore task.RestoreHistory) (task.Execution, error) {
	if !spec.Valid() || spec.Mode != task.FileTurn || !asset.SafePath(result) || filepath.Base(result) != result ||
		!filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || (session == "") != (restore == nil) || (session != "" && !sessionfile.UUID(session)) {
		return task.Execution{}, fmt.Errorf("Claude file turn requires private paths, a fresh result and pinned continuation")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return task.Execution{}, err
	}
	work, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return task.Execution{}, err
	}
	env.Home, env.Workspace = home, work
	tool := os.Getenv("CLAUDE_FILE_TOOL")
	if env.Model != nil {
		tool = env.Model.FileTool
	}
	if !filepath.IsAbs(tool) {
		return task.Execution{}, fmt.Errorf("Claude requires a deployment-selected absolute file tool")
	}
	tool, err = filepath.EvalSymlinks(tool)
	if err != nil {
		return task.Execution{}, err
	}
	stat, err := os.Stat(tool)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0111 == 0 {
		return task.Execution{}, fmt.Errorf("Claude file tool must be an executable regular file")
	}
	for _, directory := range []string{home, work} {
		rel, err := filepath.Rel(directory, tool)
		if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return task.Execution{}, fmt.Errorf("Claude file tool must stay outside the writable allocation")
		}
	}
	skills, err := loadedSkills(env)
	if err != nil {
		return task.Execution{}, err
	}
	prompt := spec.Prompt()
	if len(skills) == 1 {
		// Native slash expansion loads the original manifest. The task remains
		// JSON data in its arguments, not CLI flags or another slash command.
		prompt = append([]byte("/agentmoor-pins:"+skills[0].Name+" "), prompt...)
	}
	if session == "" {
		session = uuid.NewString()
	}
	return runTurn(ctx, env, session, prompt, restore, &fileTurn{tool: tool, result: result, previous: filepath.Join("out", spec.Output), skills: skills})
}

func (f fileTurn) configure(home string) (string, error) {
	vars := map[string]string{"REPORT_RESULT": f.result, "REPORT_PREVIOUS": f.previous}
	if len(f.skills) == 1 {
		paths, _ := json.Marshal(map[string]string{f.skills[0].Name: f.skills[0].Manifest})
		vars["AGENTMOOR_SKILLS"] = string(paths)
		manifest := filepath.Join(home, "pinned-plugin", ".claude-plugin")
		if err := privateDirectory(home, manifest); err != nil {
			return "", err
		}
		if err := writePrivateFile(filepath.Join(manifest, "plugin.json"), []byte(`{"name":"agentmoor-pins","version":"1.0.0"}`)); err != nil {
			return "", err
		}
	}
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"report": map[string]any{"command": f.tool, "env": vars}}})
	if err != nil {
		return "", err
	}
	path := filepath.Join(home, ".claude", "report-mcp.json")
	return path, writePrivateFile(path, config)
}
