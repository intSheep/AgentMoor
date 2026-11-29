package qwencode

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/task"
)

func (a Adapter) Descriptor() adapter.Descriptor {
	d := a.Layout.Descriptor()
	d.TaskModes = []string{task.TextTurn, task.ContinueTurn, task.FileTurn}
	return d
}
func (a Adapter) ExecuteTask(ctx context.Context, env task.Environment, spec task.Spec) (task.Execution, error) {
	if (spec.Mode != "" && spec.Mode != task.TextTurn) || len(env.Skills) != 0 {
		return task.Execution{}, fmt.Errorf("Qwen text turns require a closed tool pool and no pins")
	}
	return runTurn(ctx, env, uuid.NewString(), string(spec.Prompt()), nil, nil)
}
func (a Adapter) ContinueTask(ctx context.Context, env task.Environment, id, message string, restore task.RestoreHistory) (task.Execution, error) {
	if !sessionfile.UUID(id) || restore == nil || len(env.Skills) != 0 {
		return task.Execution{}, fmt.Errorf("invalid Qwen pinned text continuation")
	}
	return runTurn(ctx, env, id, message, restore, nil)
}
