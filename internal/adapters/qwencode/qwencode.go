// Package qwencode preserves fixed Qwen Code native main-session assets.
package qwencode

import (
	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/workspace"
)

type Adapter struct{ workspace.Layout }

func New() Adapter {
	return Adapter{workspace.Layout{ID: "qwen-code", Version: "0.1.0", TestedRuntime: "0.29.0", Markers: []string{".qwen/", "QWEN.md"}, SkillParents: []string{".qwen", ".agents"}, MaxDepth: 1, RootFilePattern: "SKILL.md", SkipHiddenAndDependencies: true, ReadSessions: sessions}}
}

var _ adapter.Adapter = Adapter{}
