package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/guesttransport"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/task"
)

// guestRunCommand is the fixed sandbox PID1, not a Worker entrypoint. A Pod
// profile supplies every argument; no request or model reply selects them.
func guestRunCommand(ctx context.Context, args []string, registry *adapter.Registry) error {
	flags := commandFlags(args[0])
	id := flags.String("adapter", "", "operator-assigned adapter")
	executable := flags.String("runtime-cli", "", "absolute image-native executable")
	root := flags.String("root", "", "new private guest execution root")
	gateway := flags.String("gateway", "", "fixed capability-only HTTPS origin")
	ca := flags.String("ca-file", "", "public gateway CA in the image")
	caps := flags.String("capabilities", "", "read-only directory of per-run capability files")
	digest := flags.String("input-sha256", "", "persisted expected whole input digest")
	size := flags.Int64("input-size", 0, "persisted expected whole input size")
	deadline := flags.String("deadline", "", "original task deadline")
	model := flags.String("model", "", "operator-assigned model")
	modelTokens := flags.Int("model-max-tokens", 2048, "operator-assigned output token limit")
	tool := flags.String("file-tool", "", "optional operator-assigned image tool")
	codeJSON := flags.String("code-config", "", "optional operator-fixed code check configuration")
	apiCanary := flags.String("deny-api-address", "", "fixed same-IP control API canary (production profiles require both canaries)")
	kubeCanary := flags.String("deny-kube-address", "", "fixed Kubernetes Service canary")
	inputLimit := flags.Int64("max-input-bytes", nativeguest.MaxBundleBytes, "bounded input envelope limit")
	outputLimit := flags.Int64("max-output-bytes", nativeguest.MaxBundleBytes, "bounded output envelope limit")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(*executable) || !filepath.IsAbs(*root) || *modelTokens < 1 || *modelTokens > 16384 ||
		(*tool != "" && !filepath.IsAbs(*tool)) || (*apiCanary == "") != (*kubeCanary == "") || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`).MatchString(*model) {
		return fmt.Errorf("guest-run requires a verified image profile, model and absolute paths")
	}
	var codeConfig *task.CodeConfig
	if *codeJSON != "" {
		if len(*codeJSON) > task.MaxCodeConfigBytes {
			return fmt.Errorf("fixed code configuration exceeds its bound")
		}
		codeConfig = new(task.CodeConfig)
		if err := sandboxConfigJSON([]byte(*codeJSON), codeConfig); err != nil || codeConfig.Validate() != nil {
			return fmt.Errorf("invalid fixed code configuration")
		}
	}
	until, err := time.Parse(time.RFC3339Nano, *deadline)
	if err != nil {
		return fmt.Errorf("invalid original guest deadline")
	}
	config := guesttransport.Config{Gateway: *gateway, CAFile: *ca, Capabilities: *caps,
		InputSHA256: *digest, InputSize: *size, Deadline: until, MaxInputBytes: *inputLimit, MaxOutputBytes: *outputLimit}
	if err = config.Validate(); err != nil {
		return err
	}
	a, err := registry.Lookup(*id)
	if err != nil {
		return err
	}
	runtime, verified := a.(task.IsolatedRuntime)
	if !verified || !runtime.IsolatedModelProtocol().Valid() {
		return fmt.Errorf("guest adapter has no verified isolated runtime")
	}
	if codeConfig != nil {
		if _, ok := a.(task.CodeExecutor); !ok {
			return fmt.Errorf("guest adapter has no code execution capability")
		}
	}
	modelCap, err := guesttransport.CapabilityFile(*caps, "model")
	if err != nil {
		return err
	}
	modelConfig := &task.ModelConfig{Protocol: runtime.IsolatedModelProtocol(), BaseURL: guestModelBaseURL(runtime.IsolatedModelProtocol(), *gateway), APIKey: modelCap,
		Model: *model, CAFile: *ca, FileTool: *tool, MaxOutputTokens: *modelTokens}
	return guesttransport.Run(ctx, config, filepath.Dir(*root), func(runCtx context.Context, input io.Reader, output io.Writer) error {
		if *apiCanary != "" {
			if err := guesttransport.LimitGuestProcesses(); err != nil {
				return err
			}
			if err := guesttransport.CheckNetwork(runCtx, *gateway, *ca, *apiCanary, *kubeCanary); err != nil {
				return err
			}
		}
		return nativeguest.ExecuteWithConfiguration(runCtx, a, *executable, *root, input, output,
			nativeguest.Limits{MaxInputBytes: *inputLimit, MaxOutputBytes: *outputLimit}, modelConfig, codeConfig)
	})
}

func guestModelBaseURL(protocol task.ModelProtocol, origin string) string {
	if protocol == task.ModelMessages || protocol == task.ModelGenerateContent {
		return origin
	}
	return origin + "/v1"
}
