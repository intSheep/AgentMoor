package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var codeSkillRoot = regexp.MustCompile(`/[^\s\x60<>]+/\.codex/skills/\.system`)

func codeInstructionRoot(text string) (string, error) {
	roots := codeSkillRoot.FindAllString(text, -1)
	if len(roots) == 0 {
		return "", fmt.Errorf("native builtin root missing")
	}
	for _, root := range roots {
		if root != roots[0] || !codePath(root) {
			return "", fmt.Errorf("native builtin roots differ or are not canonical")
		}
	}
	return roots[0], nil
}

func normalizedCodeSkills(s string) string {
	return codeSkillRoot.ReplaceAllString(s, "<PRIVATE_HOME>/.codex/skills/.system")
}
func checkCodeSettings(raw []byte, model, provider string, t *codeTurn) error {
	p, e := codeObject(raw)
	if e != nil || !codeKeys(p, "model", "model_provider_id", "approval_policy", "approvals_reviewer", "requested_approvals_reviewer", "permission_profile", "cwd", "runtime_workspace_roots", "collaboration_mode", "disabled_plugin_ids") || !codeEqual(p, "model", model) || !codeEqual(p, "model_provider_id", provider) || !codeEqual(p, "approval_policy", "never") || !codeEqual(p, "approvals_reviewer", "user") || !codeEqual(p, "requested_approvals_reviewer", "user") || !codeSame(p["permission_profile"], []byte(`{"type":"disabled"}`)) || !codeSame(p["disabled_plugin_ids"], []byte(`[]`)) {
		return fmt.Errorf("unverified code settings")
	}
	cwd, _ := codeString(p, "cwd")
	if !codePath(cwd) || t.context && !t.done && t.CWD != cwd || !codeSame(p["runtime_workspace_roots"], mustCodeJSON([]string{cwd})) {
		return fmt.Errorf("code settings changed workspace")
	}
	return nil
}
func checkCodeWorld(s map[string]json.RawMessage, cwd, model string) error {
	return checkCodeWorldWithFormat(s, cwd, model, fixedCodeFormat())
}
func checkCodeWorldWithFormat(s map[string]json.RawMessage, cwd, model string, format codeFormat) error {
	bad := func() error { return fmt.Errorf("unverified effective code world state") }
	if s == nil || !codeKeys(s, "agents_md", "apps_instructions", "collaboration_mode", "context_window_guidance", "environments", "environments_instructions", "git_attribution", "host_skills", "managed_developer_instructions", "model", "model_catalog", "multi_agent_mode", "permissions", "persistent_mode", "plugins_instructions", "realtime", "skills") || !codeEqual(s, "model", model) || !codeEqual(s, "model_catalog", "ea1a55de2973a50e2e404222c5499c24df5591ed") {
		return bad()
	}
	for _, k := range []string{"agents_md", "managed_developer_instructions", "multi_agent_mode", "persistent_mode"} {
		if !codeSame(s[k], []byte(`{}`)) {
			return bad()
		}
	}
	for _, k := range []string{"apps_instructions", "environments_instructions", "git_attribution", "plugins_instructions"} {
		if !codeSame(s[k], []byte(`false`)) {
			return bad()
		}
	}
	if !codeEqual(s, "context_window_guidance", "") || !codeSame(s["realtime"], []byte(`{"active":false}`)) || !codeSame(s["skills"], []byte(`{"includeInstructions":true}`)) || !codeSame(s["permissions"], []byte(`{"instructions":"32ca25d6d85edaeb6f1e19b2a5cc4e08d2a631cd","approved_command_prefixes":[]}`)) || !codeSame(s["collaboration_mode"], mustCodeJSON(map[string]any{"mode": "default", "model": model, "instructions": "dfd53114f5f6f9f5fd7816370d0bf2847806246d"})) {
		return bad()
	}
	host, e := codeObject(s["host_skills"])
	if e != nil || !codeKeys(host, "body", "includeInstructions") || !codeSame(host["includeInstructions"], []byte(`true`)) {
		return bad()
	}
	body, _ := codeString(host, "body")
	if codeDigest([]byte(normalizedCodeSkills(body))).SHA256 != format.HostSkills {
		return bad()
	}
	env, e := codeObject(s["environments"])
	if e != nil || !codeKeys(env, "environments", "current_date", "timezone", "filesystem") {
		return bad()
	}
	date, e := codeString(env, "current_date")
	if e != nil {
		return bad()
	}
	if _, e = time.Parse("2006-01-02", date); e != nil {
		return bad()
	}
	zone, _ := codeString(env, "timezone")
	if _, e = time.LoadLocation(zone); e != nil {
		return bad()
	}
	environments, e := codeObject(env["environments"])
	if e != nil || !codeKeys(environments, "local") {
		return bad()
	}
	local, e := codeObject(environments["local"])
	shell, _ := codeString(local, "shell")
	if e != nil || !codeKeys(local, "cwd", "status", "shell") || !codeEqual(local, "cwd", cwd) || !codeEqual(local, "status", "available") || (shell != "bash" && shell != "zsh") {
		return bad()
	}
	if !codeEqual(env, "filesystem", "<filesystem><workspace_roots><root>"+cwd+"</root></workspace_roots><permission_profile type=\"disabled\"><file_system type=\"unrestricted\" /></permission_profile></filesystem>") {
		return bad()
	}
	return nil
}
func codeMessage(t *codeTurn, p, meta map[string]json.RawMessage, permission *bool) error {
	return codeMessageWithFormat(t, p, meta, permission, fixedCodeFormat())
}
func codeMessageWithFormat(t *codeTurn, p, meta map[string]json.RawMessage, permission *bool, format codeFormat) error {
	bad := func() error { return fmt.Errorf("unsupported or changed effective code message") }
	if !codeKeys(p, "type", "status", "id", "role", "content", "phase", "internal_chat_message_metadata_passthrough") || !codeKeys(meta, "turn_id", "create_time", "content_item_kinds", "content_item_metadata") {
		return bad()
	}
	parts, e := codeArray(p["content"])
	if e != nil || len(parts) == 0 {
		return bad()
	}
	role, _ := codeString(p, "role")
	if role != "assistant" && p["phase"] != nil {
		return bad()
	}
	kinds, e := codeArray(meta["content_item_kinds"])
	if e != nil || len(kinds) != len(parts) {
		return bad()
	}
	var values []string
	for _, raw := range parts {
		o, e := codeObject(raw)
		if e != nil || !codeKeys(o, "type", "text", "annotations") {
			return bad()
		}
		text, e := codeString(o, "text")
		if e != nil || text == "" {
			return bad()
		}
		if role == "assistant" {
			if !codeEqual(o, "type", "output_text") || !codeSame(o["annotations"], []byte(`[]`)) {
				return bad()
			}
		} else if !codeEqual(o, "type", "input_text") {
			return bad()
		}
		values = append(values, text)
	}
	if role != "assistant" {
		var created float64
		if json.Unmarshal(meta["create_time"], &created) != nil || created <= 0 || p["status"] != nil {
			return bad()
		}
	} else if meta["content_item_metadata"] != nil || meta["create_time"] != nil {
		return bad()
	}
	if role == "developer" {
		var expected []any
		for _, raw := range kinds {
			var kind string
			json.Unmarshal(raw, &kind)
			if kind == "host_skills.instructions" {
				expected = append(expected, map[string]any{"provenance": map[string]any{"type": "skills"}})
			} else if kind == "permissions.instructions" {
				expected = append(expected, map[string]any{"provenance": map[string]any{"type": "harness", "hook": false}})
			} else {
				return bad()
			}
		}
		if !codeSame(meta["content_item_metadata"], mustCodeJSON(expected)) {
			return bad()
		}
		if t.context || t.skillContext {
			return bad()
		}
		for i, v := range values {
			var kind string
			if json.Unmarshal(kinds[i], &kind) != nil {
				return bad()
			}
			hash := codeDigest([]byte(normalizedCodeSkills(v))).SHA256
			switch kind {
			case "host_skills.instructions":
				if hash != format.SkillInstructions {
					return bad()
				}
				root, e := codeInstructionRoot(v)
				if e != nil {
					return bad()
				}
				t.SkillRoot = root
				t.skillContext = true
			case "permissions.instructions":
				if *permission || hash != format.Permissions {
					return bad()
				}
				*permission = true
			default:
				return bad()
			}
		}
		return nil
	}
	if role == "user" {
		if len(values) != 1 {
			return bad()
		}
		if codeSame(meta["content_item_kinds"], []byte(`["environments.environment_context"]`)) {
			if !codeSame(meta["content_item_metadata"], []byte(`[{"provenance":{"type":"harness","hook":false}}]`)) || t.envContext || t.context || !strings.HasPrefix(values[0], "<environment_context>\n  <cwd>") || !strings.HasSuffix(values[0], "\n</environment_context>") {
				return bad()
			}
			t.environment = values[0]
			t.envContext = true
			return nil
		}
		if !codeSame(meta["content_item_metadata"], []byte(`[{"provenance":{"type":"user"}}]`)) || !t.context || t.Prompt != "" || !codeSame(meta["content_item_kinds"], []byte(`["user.text"]`)) {
			return bad()
		}
		t.Prompt = values[0]
		return nil
	}
	if role == "assistant" {
		if t.Prompt == "" || !t.userItem || t.Text != "" || t.projection == nil || !codeEqual(p, "status", "completed") || !codeSame(meta["content_item_kinds"], []byte(`["unknown"]`)) {
			return bad()
		}
		phase := ""
		if p["phase"] != nil {
			phase, e = codeString(p, "phase")
			if e != nil || phase != "commentary" && phase != "final_answer" {
				return bad()
			}
		}
		if phase != t.projection.Phase || !codeEqual(p, "id", t.projection.ID) || strings.Join(values, "") != t.projection.Text {
			return bad()
		}
		for _, a := range t.Actions {
			if !a.item || !a.returned {
				return bad()
			}
		}
		t.projection = nil
		if phase == "commentary" {
			// The observed commentary and following call share a model response
			// and therefore the same sampled-through history boundary.
			t.reasonReady = true
			return nil
		}
		t.reasonReady = false
		t.Text = strings.Join(values, "")
		if t.projectedText != t.Text {
			return bad()
		}
		return nil
	}
	return bad()
}
func codeExpectedEnvironment(s map[string]json.RawMessage, cwd string) string {
	env, _ := codeObject(s["environments"])
	date, _ := codeString(env, "current_date")
	zone, _ := codeString(env, "timezone")
	environments, _ := codeObject(env["environments"])
	local, _ := codeObject(environments["local"])
	shell, _ := codeString(local, "shell")
	files, _ := codeString(env, "filesystem")
	return "<environment_context>\n  <cwd>" + cwd + "</cwd>\n  <shell>" + shell + "</shell>\n  <current_date>" + date + "</current_date>\n  <timezone>" + zone + "</timezone>\n  " + files + "\n</environment_context>"
}

var _ = bytes.Equal

func mergeCodeWorld(state, delta map[string]json.RawMessage) error {
	bad := func() error { return fmt.Errorf("unsupported code context delta") }
	if !codeKeys(delta, "environments", "host_skills") {
		return bad()
	}
	if raw, ok := delta["host_skills"]; ok {
		o, e := codeObject(raw)
		if e != nil || !codeKeys(o, "body") {
			return bad()
		}
	}
	if raw, ok := delta["environments"]; ok {
		o, e := codeObject(raw)
		if e != nil || !codeKeys(o, "environments", "filesystem", "current_date", "timezone") {
			return bad()
		}
		if raw, ok := o["environments"]; ok {
			env, e := codeObject(raw)
			if e != nil || !codeKeys(env, "local") {
				return bad()
			}
			if raw, ok := env["local"]; ok {
				local, e := codeObject(raw)
				if e != nil || !codeKeys(local, "cwd") {
					return bad()
				}
			}
		}
	}
	var merge func(map[string]json.RawMessage, map[string]json.RawMessage) error
	merge = func(dst, src map[string]json.RawMessage) error {
		for k, v := range src {
			old, ok := dst[k]
			if !ok || codeSame(v, []byte(`null`)) {
				return bad()
			}
			child, e := codeObject(v)
			if e == nil {
				prior, e := codeObject(old)
				if e != nil {
					return bad()
				}
				if e = merge(prior, child); e != nil {
					return e
				}
				dst[k] = mustCodeJSON(prior)
			} else {
				dst[k] = v
			}
		}
		return nil
	}
	return merge(state, delta)
}
