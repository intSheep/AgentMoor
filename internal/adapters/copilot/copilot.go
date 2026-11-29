// Package copilot supports the fixed GitHub Copilot CLI's native main sessions.
package copilot

import (
	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/workspace"
	"github.com/intSheep/AgentMoor/internal/task"
)

type Adapter struct{ workspace.Layout }

const nativeVersionOutput = "GitHub Copilot CLI 1.0.117.\nRun 'copilot update' to check for updates."

func (a Adapter) NormalizeRuntimeVersion(output string) (string, bool) {
	if output == nativeVersionOutput {
		return "1.0.117", true
	}
	return output, false
}

func New() Adapter {
	return Adapter{workspace.Layout{ID: "copilot", Version: "0.1.0", TestedRuntime: "1.0.117", Markers: []string{".github/copilot/", ".copilot/", ".github/copilot-instructions.md"}, SkillParents: []string{".github", ".agents", ".claude"}, MaxDepth: 1, RootFilePattern: "SKILL.md", SkipHiddenAndDependencies: true, ReadSessions: sessions}}
}
func (a Adapter) Descriptor() adapter.Descriptor {
	d := a.Layout.Descriptor()
	d.TaskModes = []string{task.TextTurn, task.ContinueTurn, task.FileTurn}
	return d
}
