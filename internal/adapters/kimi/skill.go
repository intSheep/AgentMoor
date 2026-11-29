package kimi

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/intSheep/AgentMoor/internal/task"
)

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var skillFrontmatter = regexp.MustCompile(`(?s)^\x{FEFF}?---[ \t]*\r?\n(.*?)\r?\n---[ \t]*(?:\r?\n(.*))?$`)
var nativeSkillPlaceholder = regexp.MustCompile(`\$(?:[0-9]+|ARGUMENTS|\{KIMI_(?:SKILL_DIR|SESSION_ID)\})`)

func (a Adapter) SkillDirectory(env task.Environment, name string) (string, error) {
	if !filepath.IsAbs(env.Home) || !skillName.MatchString(name) {
		return "", fmt.Errorf("Kimi skills require a private absolute home and valid name")
	}
	return filepath.Join(env.Home, ".kimi-code", "skills", name), nil
}

func loadedSkills(env task.Environment) ([]task.LoadedSkill, error) {
	if len(env.Skills) == 0 {
		return nil, nil
	}
	if len(env.Skills) != 1 {
		return nil, fmt.Errorf("Kimi currently supports exactly one explicit skill pin per file turn")
	}
	skill := env.Skills[0]
	if !skillName.MatchString(skill.Name) || !filepath.IsAbs(skill.Manifest) {
		return nil, fmt.Errorf("invalid Kimi skill pin")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return nil, err
	}
	manifest, err := filepath.EvalSymlinks(skill.Manifest)
	expected := filepath.Join(home, ".kimi-code", "skills", skill.Name, "SKILL.md")
	if err != nil || manifest != expected {
		return nil, fmt.Errorf("Kimi skill must stay at its assigned private manifest")
	}
	stat, err := os.Lstat(manifest)
	if err != nil || !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("Kimi skill requires a regular SKILL.md")
	}
	for path, only := range map[string]string{filepath.Join(home, ".kimi-code", "skills"): skill.Name} {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		if len(entries) != 1 || entries[0].Name() != only || !entries[0].IsDir() {
			return nil, fmt.Errorf("Kimi private plugin must contain only its assigned skill package")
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
			return fmt.Errorf("Kimi skill package contains an ambiguous manifest or symlink")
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
				return fmt.Errorf("Kimi skill contains a symlink")
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			// The payload may contain arbitrary bytes, including another entry's
			// header. Frame its length so two different trees cannot concatenate
			// to the same digest input by splitting one file into two entries.
			size := int64(0)
			if info.Mode().IsRegular() {
				size = info.Size()
			}
			fmt.Fprintf(hash, "%s\x00%d\x00%d\x00", name, info.Mode(), size)
			if entry.IsDir() {
				return nil
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("Kimi skill contains a non-regular resource")
			}
			total += info.Size()
			if total > 32<<20 {
				return fmt.Errorf("Kimi skill package exceeds execution validation bound")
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
				return fmt.Errorf("Kimi skill changed during validation")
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
