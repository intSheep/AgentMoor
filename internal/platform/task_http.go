package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

type apiHandler = func(http.ResponseWriter, *http.Request, Grant) error
type taskHandler func(http.ResponseWriter, *http.Request, taskAddress) (task.Record, error)

func (a *API) taskRoutes(handle func(string, string, apiHandler)) {
	bind := func(pattern, right string, handler taskHandler) {
		handle(pattern, right, func(w http.ResponseWriter, r *http.Request, g Grant) error {
			if r.PathValue("id") != g.Scope.Runtime {
				return ErrMissing
			}
			turn := r.PathValue("turn")
			if turn != "" {
				id, err := uuid.Parse(turn)
				if err != nil || id == uuid.Nil || id.String() != turn {
					return errBadRequest
				}
			}
			record, err := handler(w, r, taskAddress{Scope: g.Scope, turn: turn})
			if err != nil {
				return err
			}
			return reply(w, record)
		})
	}
	bind("PUT /v1/tasks/{id}", "submit", func(w http.ResponseWriter, r *http.Request, s taskAddress) (task.Record, error) {
		var spec task.Spec
		if !a.TaskAdapters[s.Adapter] && !a.FileTaskAdapters[s.Adapter] && !a.CodeTaskAdapters[s.Adapter] {
			return task.Record{}, errUnsupported
		}
		if !decodeInput(w, r, &spec, 128<<10) || !spec.Valid() {
			return task.Record{}, errBadRequest
		}
		if spec.Mode == task.CodeTurn {
			if err := a.codeProfile(s.Scope); err != nil {
				return task.Record{}, err
			}
			if !spec.InitialWorkspace.ValidWorkspace() {
				return task.Record{}, errBadRequest
			}
		} else if (spec.Mode == task.FileTurn && !a.FileTaskAdapters[s.Adapter]) || (spec.Mode != task.FileTurn && !a.TaskAdapters[s.Adapter]) {
			return task.Record{}, errUnsupported
		}
		return a.Catalog.submitTask(r.Context(), s, spec)
	})
	bind("PUT /v1/tasks/{id}/turns/{turn}", "submit", func(w http.ResponseWriter, r *http.Request, s taskAddress) (task.Record, error) {
		if a.TurnEnabled == nil || !a.TurnEnabled(s.Scope) {
			return task.Record{}, errNoTurnProfile
		}
		var input struct {
			SessionID      string          `json:"session_id"`
			Message        string          `json:"message"`
			ExpectedParent json.RawMessage `json:"expected_parent"`
		}
		// A full checkpoint can contain the already-supported pinned Skill
		// identities. Only conditional requests receive the larger bound;
		// omitted conditions retain the original 64 KiB request limit.
		const limit = 1 << 20
		var raw bytes.Buffer
		body := &io.LimitedReader{R: io.TeeReader(http.MaxBytesReader(w, r.Body, limit), &raw), N: limit + 1}
		decoder := json.NewDecoder(body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(&struct{}{}) != io.EOF ||
			input.ExpectedParent == nil && limit+1-body.N > 64<<10 ||
			strings.TrimSpace(input.Message) == "" || len(input.Message) > 8192 || !asset.SafePath(input.SessionID) || len(input.SessionID) > 128 {
			return task.Record{}, errBadRequest
		}
		q := task.Question{SessionID: input.SessionID, Message: input.Message}
		if input.ExpectedParent != nil {
			// Decode this new condition separately so an explicit null cannot
			// silently turn a conditional request into a legacy submission.
			// The existing strict decoder also rejects duplicate or aliased
			// members throughout the new condition-bearing request.
			if strictAuthJSON(raw.Bytes(), &q) != nil || q.ExpectedParent == nil || !q.ExpectedParent.Valid() {
				return task.Record{}, errBadRequest
			}
		}
		original, err := a.Catalog.readTask(r.Context(), taskAddress{Scope: s.Scope})
		if err != nil {
			return task.Record{}, err
		}
		if original.Spec.Mode == task.CodeTurn {
			if err = a.codeProfile(s.Scope); err != nil {
				return task.Record{}, err
			}
		}
		return a.Catalog.submitTurn(r.Context(), s, q)
	})
	handle("GET /v1/tasks/{id}/checkpoint", "read", func(w http.ResponseWriter, r *http.Request, g Grant) error {
		if r.PathValue("id") != g.Scope.Runtime {
			return ErrMissing
		}
		cp, err := a.Catalog.latestCheckpoint(r.Context(), g.Scope)
		if errors.Is(err, ErrConflict) {
			// Keep the historical status while distinguishing an absent
			// successful checkpoint from a mutation/version conflict. Other
			// checkpoint errors and turn submission retain their own semantics.
			w.Header().Set("X-Agentmoor-Error-Code", "checkpoint_unavailable")
			http.Error(w, "no successful checkpoint is available", http.StatusConflict)
			return nil
		}
		if err != nil {
			return err
		}
		return reply(w, cp)
	})
	for _, route := range []string{"/v1/tasks/{id}", "/v1/tasks/{id}/turns/{turn}"} {
		bind("GET "+route, "read", func(_ http.ResponseWriter, r *http.Request, s taskAddress) (task.Record, error) {
			slot, err := a.Catalog.readTask(r.Context(), s)
			return slot.Record, err
		})
		bind("POST "+route+"/cancel", "submit", func(_ http.ResponseWriter, r *http.Request, s taskAddress) (task.Record, error) {
			return a.Catalog.cancelTask(r.Context(), s)
		})
		bind("POST "+route+"/claim", "execute", func(w http.ResponseWriter, r *http.Request, s taskAddress) (task.Record, error) {
			var claim task.Claim
			if !decodeInput(w, r, &claim, 1<<20) {
				return task.Record{}, errBadRequest
			}
			slot, err := a.Catalog.readTask(r.Context(), s)
			if err != nil {
				return task.Record{}, err
			}
			if slot.Spec.Mode == task.CodeTurn {
				if err = a.codeProfile(s.Scope); err != nil {
					return task.Record{}, err
				}
				if claim.ExecutionPolicy != task.ExecutionUntrustedIsolated {
					return task.Record{}, errUnsupported
				}
			}
			if a.SandboxProfiles != nil {
				// Configuring isolation is a server policy, including allocations
				// whose profile is missing. Absence must never enable local work.
				_, assigned := a.SandboxProfiles(s.Scope)
				if !sandboxUUID(claim.Attempt) {
					return task.Record{}, errBadRequest
				}
				if !assigned || a.SandboxControl == nil || claim.ExecutionPolicy != task.ExecutionUntrustedIsolated {
					return task.Record{}, errUnsupported
				}
			} else if claim.ExecutionPolicy != "" && claim.ExecutionPolicy != task.ExecutionTrustedLocal {
				return task.Record{}, errUnsupported
			}
			return a.Catalog.claimTask(r.Context(), s, claim)
		})
		bind("POST "+route+"/finish", "execute", func(w http.ResponseWriter, r *http.Request, s taskAddress) (task.Record, error) {
			var finish task.Finish
			if !decodeInput(w, r, &finish, 1<<20) {
				return task.Record{}, errBadRequest
			}
			ctx := r.Context()
			if a.SandboxProfiles != nil && a.SandboxControl != nil {
				ctx = sandboxFinishContext(ctx, a.SandboxProfiles)
			}
			return a.Catalog.finishTask(ctx, s, finish)
		})
	}
}
