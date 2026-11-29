// Package task contains the SaaS-facing, runtime-independent task contract.
package task

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/intSheep/AgentMoor/internal/asset"
)

const (
	Queued      = "queued"
	Running     = "running"
	Cancelling  = "cancelling"
	Cancelled   = "cancelled"
	Interrupted = "interrupted"
	Succeeded   = "succeeded"
	Failed      = "failed"
)

const ReplyFile = "reply.txt"

const TextTurn = "text-turn.v1"
const ContinueTurn = "continue-turn.v1"
const FileTurn = "file-turn.v1"
const CodeTurn = "code-turn.v1"

const (
	ExecutionTrustedLocal      = "trusted-local.v1"
	ExecutionUntrustedIsolated = "untrusted-isolated.v1"
)

// MaxArtifacts bounds the delivery receipt carried by the Worker finish call.
const MaxArtifacts = 128

// MaxSkills bounds the deployment-selected Skill set frozen at claim time.
const MaxSkills = 16

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var skillDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// SkillPin identifies original bytes, not a mutable head or model-selected path.
// The adapter maps Name into its native Skill layout.
type SkillPin struct {
	Source Ref    `json:"source"`
	Name   string `json:"name"`
}

func ValidSkillPins(pins []SkillPin) error {
	if len(pins) > MaxSkills {
		return fmt.Errorf("at most %d pinned skills are allowed", MaxSkills)
	}
	seen := make(map[string]bool, len(pins))
	for _, pin := range pins {
		ref := pin.Source
		if !skillName.MatchString(pin.Name) || seen[pin.Name] || ref.Kind != "skill" || !ref.Key.Valid() || ref.Version <= 0 || !skillDigest.MatchString(ref.SHA256) || ref.ContentPath != ref.Key.ContentPath(ref.Version) {
			return fmt.Errorf("invalid or duplicate pinned skill")
		}
		seen[pin.Name] = true
	}
	return nil
}

// Prompt contains only the two SaaS fields passed to the native CLI on stdin.
func (s Spec) Prompt() []byte {
	b, _ := json.Marshal(struct {
		Instruction string `json:"instruction"`
		Input       string `json:"input"`
	}{s.Instruction, s.Input})
	return b
}

const Timeout = 15 * time.Minute

// Spec is immutable within a task. A new logical runtime id allocates a new task.
type Spec struct {
	Mode        string `json:"mode,omitempty"`
	Instruction string `json:"instruction"`
	Input       string `json:"input"`
	Output      string `json:"output"`
	// InitialWorkspace pins uploaded bytes for the first code turn only.
	// Continuations use their successful Parent instead. The comparable value
	// and omitted zero preserve existing task identities and JSON bytes.
	InitialWorkspace Ref `json:"initial_workspace,omitzero"`
}

func (s Spec) Valid() bool {
	if s.Mode != CodeTurn && s.InitialWorkspace != (Ref{}) {
		return false
	}
	if s.InitialWorkspace != (Ref{}) && !s.InitialWorkspace.ValidWorkspace() {
		return false
	}
	return (s.Mode == "" || s.Mode == TextTurn || s.Mode == FileTurn || s.Mode == CodeTurn) && strings.TrimSpace(s.Instruction) != "" && len(s.Instruction) <= 8192 && len(s.Input) <= 65536 && asset.SafePath(s.Output) && path.Base(s.Output) == s.Output && len(s.Output) <= 128
}

// Executor implements one non-interactive text turn and reports its native history.
type Executor interface {
	ExecuteTask(context.Context, Environment, Spec) (Execution, error)
}
type Environment struct {
	Executable, Workspace, Home string
	Skills                      []LoadedSkill
	// ControlDir is an optional fresh, private directory assigned by the
	// trusted launcher. Its logical path may remain stable across disposable
	// guests whose Home paths differ. Adapters must stay within the assigned
	// directory, not infer access to its parent or derive it from a task
	// payload or restored session cwd.
	ControlDir string
	// Model is fixed by the trusted guest launcher, never by a task payload.
	// Nil retains the adapter's trusted development configuration.
	Model *ModelConfig
	// Code is fixed by a verified isolated launcher. It is never decoded from
	// the task, a restored project, or native history.
	Code *CodeConfig
}

// LoadedSkill points at a verified, privately restored native manifest.
type LoadedSkill struct{ Name, Manifest string }

// SkillInstaller keeps the runtime's native private installation layout in its
// adapter. The Worker verifies that this fresh directory stays inside Home.
type SkillInstaller interface {
	SkillDirectory(Environment, string) (string, error)
}

// FileExecutor writes the delivery to a fresh workspace-relative result path.
// A continuation receives the immutable parent session and restored workspace.
type FileExecutor interface {
	ExecuteFile(ctx context.Context, env Environment, spec Spec, result, session string, restore RestoreHistory) (Execution, error)
}
type Execution struct{ Text, SessionID, HistoryDir string }

// Continuation restores the pinned native transcript into the adapter's private layout.
type Continuation interface {
	ContinueTask(ctx context.Context, env Environment, sessionID, message string, restore RestoreHistory) (Execution, error)
}

// RestoreHistory verifies and installs the parent revision at a fresh path.
type RestoreHistory interface {
	Files(destination string) error
	NativeDatabase(destination string) error
}

type Question struct {
	SessionID string `json:"session_id"`
	Message   string `json:"message"`
	// ExpectedParent optionally makes a new turn conditional on the complete
	// last successful checkpoint. A retry of an existing turn compares its
	// immutable Parent instead, even after the session has moved forward.
	ExpectedParent *Checkpoint `json:"expected_parent,omitempty"`
}

type Checkpoint struct {
	SessionID string     `json:"session_id"`
	Session   Ref        `json:"session"`
	Workspace Ref        `json:"workspace"`
	Skills    []SkillPin `json:"skills,omitempty"`
}

// Valid requires the immutable identities needed by a conditional submission.
// It does not grant access to assets or select execution inputs.
func (c Checkpoint) Valid() bool {
	return asset.SafePath(c.SessionID) && len(c.SessionID) <= 128 &&
		c.Session.Kind == "session" && c.Session.Key.Valid() && c.Session.Version > 0 &&
		skillDigest.MatchString(c.Session.SHA256) && c.Session.ContentPath == c.Session.Key.ContentPath(c.Session.Version) &&
		c.Workspace.ValidWorkspace() && ValidSkillPins(c.Skills) == nil
}

func TurnKey(turn string, key asset.Key) asset.Key {
	if turn != "" {
		key.ID = "turns/" + turn + "/" + key.ID
	}
	return key
}

type Ref struct {
	asset.Key
	Version     int64  `json:"version"`
	SHA256      string `json:"sha256"`
	ContentPath string `json:"content_path"`
}
type Record struct {
	ExecutionPolicy string      `json:"execution_policy,omitempty"`
	TurnID          string      `json:"turn_id,omitempty"`
	Parent          *Checkpoint `json:"parent,omitempty"`
	ID              string      `json:"id"`
	State           string      `json:"state"`
	Spec            Spec        `json:"spec"`
	Deadline        time.Time   `json:"deadline,omitempty,omitzero"`
	Assets          []Ref       `json:"assets,omitempty"`
	Skills          []SkillPin  `json:"skills,omitempty"`
	Error           string      `json:"error,omitempty"`
	// Diagnostics is a failed code turn's sealed log bundle. It cannot become
	// successful Assets or a continuation checkpoint.
	Diagnostics Ref `json:"diagnostics,omitzero"`
}
type Claim struct {
	ExecutionPolicy string     `json:"execution_policy,omitempty"`
	Attempt         string     `json:"attempt"`
	Skills          []SkillPin `json:"skills,omitempty"`
}
type Finish struct {
	Attempt   string `json:"attempt"`
	SessionID string `json:"session_id,omitempty"`
	Error     string `json:"error,omitempty"`
	// Artifacts pins the complete delivery directory for this successful turn.
	// An omitted list retains the original single-output worker protocol.
	Artifacts   []Ref `json:"artifacts,omitempty"`
	Diagnostics Ref   `json:"diagnostics,omitzero"`
}
