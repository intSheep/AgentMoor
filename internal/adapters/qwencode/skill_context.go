package qwencode

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

func nativeTrim(v string) string {
	return strings.TrimFunc(v, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
}
func skillArgumentsNote(path, args string) string {
	return "\n\nYour invocation arguments have been written verbatim to a session-private file. Its exact path is below — use it wherever these instructions say to read the args file (e.g. `< '" + path + "'`), and do not retype the arguments, which is how they get mistyped.\n<skill-args-file>" + path + "</skill-args-file>\n<skill-args>" + args + "</skill-args>\n"
}

// Interpret only the fixed native extension expansion. The package remains the
// original assigned bytes; the native client trims its manifest body for display.
func originalSkillQuestion(input, id string, file *fileTurn) (string, error) {
	bad := func() (string, error) {
		return "", fmt.Errorf("Qwen Skill expansion differs from the original assigned package or question")
	}
	if file == nil || len(file.skills) != 1 {
		return bad()
	}
	pin := file.skills[0]
	first, rest, ok := strings.Cut(input, "\n")
	prefix := "Base directory for this skill: "
	if !ok || !strings.HasPrefix(first, prefix) {
		return bad()
	}
	base := strings.TrimPrefix(first, prefix)
	if !filepath.IsAbs(base) || filepath.Clean(base) != base || !strings.HasSuffix(base, "/.qwen/extensions/"+pluginName+"/skills/"+pin.Name) {
		return bad()
	}
	bodyPrefix := "Important: ALWAYS resolve absolute paths from this base directory when working with skills.\n\n" + nativeTrim(file.skillBody) + "\n\n\n"
	if !strings.HasPrefix(rest, bodyPrefix) {
		return bad()
	}
	tail := strings.TrimPrefix(rest, bodyPrefix)
	slash := "/" + pluginName + ":" + pin.Name + " "
	if !strings.HasPrefix(tail, slash) {
		return bad()
	}
	path := ".qwen/tmp/s-" + id + "/qwen-skill-args-" + pluginName + "_" + pin.Name + ".txt"
	marker := "\n\nYour invocation arguments have been written verbatim to a session-private file."
	question, _, ok := strings.Cut(tail, marker)
	if !ok || !strings.HasPrefix(question, slash) {
		return bad()
	}
	args := strings.TrimPrefix(question, slash)
	if strings.TrimSpace(args) == "" || strings.ContainsRune(args, '\x00') || tail != question+skillArgumentsNote(path, args) {
		return bad()
	}
	return question, nil
}
