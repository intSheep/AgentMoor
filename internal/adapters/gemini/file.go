package gemini

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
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
var skillFrontmatter = regexp.MustCompile(`(?s)^\x{FEFF}?---[ \t]*\r?\n(.*?)\r?\n---[ \t]*(?:\r?\n(.*))?$`)

func (a Adapter) SkillDirectory(env task.Environment, name string) (string, error) {
	if !filepath.IsAbs(env.Home) || !skillName.MatchString(name) {
		return "", fmt.Errorf("Gemini skills require a private absolute home and valid name")
	}
	return filepath.Join(env.Home, ".gemini", "skills", name), nil
}

func loadedSkills(env task.Environment) ([]task.LoadedSkill, error) {
	if len(env.Skills) == 0 {
		return nil, nil
	}
	if len(env.Skills) != 1 {
		return nil, fmt.Errorf("Gemini currently supports exactly one explicit skill pin per file turn")
	}
	skill := env.Skills[0]
	if !skillName.MatchString(skill.Name) || !filepath.IsAbs(skill.Manifest) {
		return nil, fmt.Errorf("invalid Gemini skill pin")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return nil, err
	}
	manifest, err := filepath.EvalSymlinks(skill.Manifest)
	expected := filepath.Join(home, ".gemini", "skills", skill.Name, "SKILL.md")
	if err != nil || manifest != expected {
		return nil, fmt.Errorf("Gemini skill must stay at its assigned private manifest")
	}
	stat, err := os.Lstat(manifest)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("Gemini skill requires a regular SKILL.md")
	}
	for path, only := range map[string]string{filepath.Join(home, ".gemini", "skills"): skill.Name} {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		if len(entries) != 1 || entries[0].Name() != only || !entries[0].IsDir() {
			return nil, fmt.Errorf("Gemini private plugin must contain only its assigned skill package")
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
			return fmt.Errorf("Gemini skill package contains an ambiguous manifest or symlink")
		}
		return nil
	})
	root.Close()
	if err != nil {
		return nil, err
	}
	return []task.LoadedSkill{{Name: skill.Name, Manifest: manifest}}, nil
}

func skillDigest(skills []task.LoadedSkill) ([32]byte, error) {
	hash := sha256.New()
	var total int64
	for _, skill := range skills {
		root, err := os.OpenRoot(filepath.Dir(skill.Manifest))
		if err != nil {
			return [32]byte{}, err
		}
		err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("Gemini skill contains a symlink")
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			// Frame each payload length: arbitrary resource bytes can otherwise
			// swallow the next entry's header without changing the hash input.
			size := int64(0)
			if info.Mode().IsRegular() {
				size = info.Size()
			}
			fmt.Fprintf(hash, "%s\x00%d\x00%d\x00", name, info.Mode(), size)
			if entry.IsDir() {
				return nil
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("Gemini skill contains a non-regular resource")
			}
			total += info.Size()
			if total > 32<<20 {
				return fmt.Errorf("Gemini skill package exceeds execution validation bound")
			}
			f, err := root.Open(name)
			if err != nil {
				return err
			}
			defer f.Close()
			n, err := io.Copy(hash, io.LimitReader(f, info.Size()+1))
			if err != nil {
				return err
			}
			if n != info.Size() {
				return fmt.Errorf("Gemini skill changed during validation")
			}
			return nil
		})
		root.Close()
		if err != nil {
			return [32]byte{}, err
		}
	}
	var result [32]byte
	copy(result[:], hash.Sum(nil))
	return result, nil
}

type fileTurn struct {
	tool, result, previous string
	skillBody              string
	skills                 []task.LoadedSkill
}

func (a Adapter) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, session string, restore task.RestoreHistory) (task.Execution, error) {
	if !spec.Valid() || spec.Mode != task.FileTurn || !asset.SafePath(result) || filepath.Base(result) != result ||
		!filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) || (session == "") != (restore == nil) || (session != "" && !sessionfile.UUID(session)) {
		return task.Execution{}, fmt.Errorf("Gemini file turn requires private paths, a fresh result and pinned continuation")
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
	tool := os.Getenv("GEMINI_FILE_TOOL")
	if env.Model != nil {
		tool = env.Model.FileTool
	}
	if !filepath.IsAbs(tool) {
		return task.Execution{}, fmt.Errorf("Gemini requires a deployment-selected absolute file tool")
	}
	tool, err = filepath.EvalSymlinks(tool)
	if err != nil {
		return task.Execution{}, err
	}
	stat, err := os.Stat(tool)
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0111 == 0 {
		return task.Execution{}, fmt.Errorf("Gemini file tool must be an executable regular file")
	}
	for _, directory := range []string{home, work} {
		rel, err := filepath.Rel(directory, tool)
		if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return task.Execution{}, fmt.Errorf("Gemini file tool must stay outside the writable allocation")
		}
	}
	skills, err := loadedSkills(env)
	if err != nil {
		return task.Execution{}, err
	}
	var body string
	if len(skills) == 1 {
		info, err := os.Stat(skills[0].Manifest)
		if err != nil || info.Size() > 32<<20 {
			return task.Execution{}, fmt.Errorf("Gemini assigned manifest exceeds the validation bound")
		}
		raw, err := os.ReadFile(skills[0].Manifest)
		if err != nil {
			return task.Execution{}, err
		}
		match := skillFrontmatter.FindSubmatch(raw)
		if match == nil {
			return task.Execution{}, fmt.Errorf("Gemini pin requires native SKILL frontmatter")
		}
		body = strings.TrimSpace(string(match[2]))
	}
	prompt := spec.Prompt()
	if session == "" {
		session = uuid.NewString()
	}
	return runTurn(ctx, env, session, prompt, restore, &fileTurn{tool: tool, result: result, previous: filepath.Join("out", spec.Output), skills: skills, skillBody: body})
}
