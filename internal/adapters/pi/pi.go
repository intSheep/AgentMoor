// Package pi supports Pi's native JSONL sessions and explicit text turns.
package pi

import (
	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/workspace"
	"github.com/intSheep/AgentMoor/internal/task"
)

type Adapter struct{ workspace.Layout }

func New() Adapter {
	return Adapter{workspace.Layout{
		ID: "pi", Version: "0.2.0", TestedRuntime: "1.7.0",
		Markers: []string{".pi/"}, SkillParents: []string{".pi", ".agents"},
		MaxDepth: 6, RootFilePattern: "*.md", SkipHiddenAndDependencies: true,
		ReadSessions: sessions,
	}}
}

func (a Adapter) Descriptor() adapter.Descriptor {
	d := a.Layout.Descriptor()
	d.TaskModes = []string{task.TextTurn, task.ContinueTurn, task.FileTurn}
	return d
}

func (a Adapter) IsolatedModelProtocol() task.ModelProtocol { return task.ModelChatCompletions }
