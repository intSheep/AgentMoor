package task

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// CodeExecutor is an optional native editing/execution capability. Only the
// verified isolated path may dispatch customer projects to this interface.
// The result is a fresh workspace-relative delivery tar, like FileExecutor.
type CodeExecutor interface {
	ExecuteCode(context.Context, Environment, Spec, string, string, RestoreHistory) (Execution, error)
}

// CodeConfig is operator configuration, not a SaaS input. The adapter runs the
// fixed final check in the same isolated guest after native execution, using a
// clean process environment and the allocation's original deadline.
type CodeConfig struct {
	CheckArgv      []string `json:"check_argv"`
	MaxOutputBytes int64    `json:"max_output_bytes"`
}

func (c CodeConfig) Validate() error {
	if len(c.CheckArgv) < 1 || len(c.CheckArgv) > 32 || !filepath.IsAbs(c.CheckArgv[0]) || filepath.Clean(c.CheckArgv[0]) != c.CheckArgv[0] || c.MaxOutputBytes < 1 || c.MaxOutputBytes > 1<<20 {
		return fmt.Errorf("invalid fixed code check configuration")
	}
	for _, arg := range c.CheckArgv {
		if len(arg) > 8192 || strings.ContainsRune(arg, 0) {
			return fmt.Errorf("invalid fixed code check argument")
		}
	}
	raw, err := json.Marshal(c)
	if err != nil || len(raw) > MaxCodeConfigBytes {
		return fmt.Errorf("fixed code check configuration exceeds its bound")
	}
	return nil
}

const (
	CodeNativeFailed    = "code_native_failed"
	CodeNativeRejected  = "code_native_rejected"
	CodeCheckFailed     = "code_check_failed"
	CodeIntegrityFailed = "code_integrity_failed"
	CodeOutputLimited   = "code_output_limited"
	MaxCodeReceiptBytes = 64 << 10
	MaxCodeNativeStdout = 2 << 20
	MaxCodeNativeStderr = 64 << 10
	MaxCodeCheckOutput  = 1 << 20
	MaxCodeDiagnostics  = 4 << 20
	MaxCodeConfigBytes  = 32 << 10
)

func ValidCodeFailure(code string) bool {
	return code == CodeNativeFailed || code == CodeNativeRejected || code == CodeCheckFailed || code == CodeIntegrityFailed || code == CodeOutputLimited
}

// CodeFailure carries only guest-generated bounded diagnostic data. The
// trusted side treats these bytes as untrusted content, not an attestation.
// Interrupted executions need not have a complete diagnostic bundle.
type CodeFailure struct {
	Code         string
	Receipt      []byte
	CheckStdout  []byte
	CheckStderr  []byte
	NativeStdout []byte
	NativeStderr []byte
}

func (f *CodeFailure) Error() string {
	if f != nil && ValidCodeFailure(f.Code) {
		return f.Code
	}
	return CodeNativeRejected
}

func (f *CodeFailure) Validate() error {
	if f == nil || !ValidCodeFailure(f.Code) || len(f.Receipt) == 0 || len(f.Receipt) > MaxCodeReceiptBytes || len(f.NativeStdout) > MaxCodeNativeStdout || len(f.NativeStderr) > MaxCodeNativeStderr || len(f.CheckStdout)+len(f.CheckStderr) > MaxCodeCheckOutput {
		return fmt.Errorf("invalid bounded code failure")
	}
	return nil
}

func (r Ref) ValidWorkspace() bool {
	return r.Kind == "workspace" && r.Key.Valid() && r.Version > 0 && skillDigest.MatchString(r.SHA256) && r.ContentPath == r.Key.ContentPath(r.Version)
}
