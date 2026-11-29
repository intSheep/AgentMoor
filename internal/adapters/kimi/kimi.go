// Package kimi supports Kimi Code CLI's native session tree and text turns.
package kimi

import (
	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/workspace"
	"github.com/intSheep/AgentMoor/internal/task"
)

type Adapter struct{ workspace.Layout }

func New() Adapter {
	return Adapter{workspace.Layout{
		ID: "kimi", Version: "0.2.0", TestedRuntime: "2.8.1",
		Markers: []string{".kimi-code/"}, SkillParents: []string{".kimi-code", ".agents"},
		MaxDepth: 6, RootFilePattern: "*.md", SkipHiddenAndDependencies: true,
		ReadSessions: sessions,
	}}
}

func (a Adapter) Descriptor() adapter.Descriptor {
	d := a.Layout.Descriptor()
	d.TaskModes = []string{task.TextTurn, task.ContinueTurn, task.FileTurn}
	return d
}
