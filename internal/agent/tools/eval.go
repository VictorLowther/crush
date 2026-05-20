package tools

import (
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
)

const (
	EvalToolName       = "eval"
	defaultEvalTimeout = 60 * time.Second
	minEvalTimeout     = 1 * time.Second
	consoleSoftLimit   = 64 * 1024 // 64KB before spillover
	consoleInlineTail  = 4096      // bytes to show inline after spillover
)

//go:embed eval.md.tpl
var evalDescriptionTmpl []byte

var evalDescriptionTpl = template.Must(
	template.New("evalDescription").
		Parse(string(evalDescriptionTmpl)),
)

type evalDescriptionData struct {
	DefaultTimeout int
	MaxTimeout     int
}

func evalDescription(maxTimeout time.Duration) string {
	return renderTemplate(evalDescriptionTpl, evalDescriptionData{
		DefaultTimeout: int(defaultEvalTimeout.Seconds()),
		MaxTimeout:     int(maxTimeout.Seconds()),
	})
}

type EvalParams struct {
	Code    string `json:"code" description:"JavaScript code to execute. No fences, no headers."`
	Timeout *int   `json:"timeout,omitempty" description:"Per-call timeout in seconds (minimum 1). Clamped to the global maximum. Defaults to 60 if not specified."`
	Reset   bool   `json:"reset,omitempty" description:"Reset the VM state before executing, clearing all previously defined variables and functions."`
}

type EvalResponseMetadata struct {
	ConsoleBytes int    `json:"console_bytes"`
	ArtifactPath string `json:"artifact_path,omitempty"`
}

// evalKernelRegistry manages per-session EvalKernels.
type evalKernelRegistry struct {
	mu            sync.Mutex
	kernels       map[string]*EvalKernel
	dataDir       string
	workingDir    string
	getMaxTimeout func() time.Duration
}

func newEvalKernelRegistry(dataDir, workingDir string, getMaxTimeout func() time.Duration) *evalKernelRegistry {
	return &evalKernelRegistry{
		kernels:       make(map[string]*EvalKernel),
		dataDir:       dataDir,
		workingDir:    workingDir,
		getMaxTimeout: getMaxTimeout,
	}
}

func (r *evalKernelRegistry) get(sessionID string) (*EvalKernel, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()

	kernel, ok := r.kernels[sessionID]
	if !ok {
		artifactDir := filepath.Join(r.dataDir, "eval_output", sessionID)
		kernel = NewEvalKernelWithWorkingDir(sessionID, artifactDir, r.workingDir)
		r.kernels[sessionID] = kernel
	}

	cleanup := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if k, exists := r.kernels[sessionID]; exists && k == kernel {
			delete(r.kernels, sessionID)
		}
	}

	return kernel, cleanup
}

func resolveEvalTimeout(params *EvalParams, cfg config.ToolEval) time.Duration {
	timeout := defaultEvalTimeout

	if params.Timeout != nil {
		t := time.Duration(*params.Timeout) * time.Second
		if t < minEvalTimeout {
			t = minEvalTimeout
		}
		timeout = t
	}

	maxTimeout := cfg.GetMaxTimeout()
	if timeout > maxTimeout {
		timeout = maxTimeout
	}

	return timeout
}

func NewEvalTool(workingDir string, cfg config.ToolEval) fantasy.AgentTool {
	dataDir := os.TempDir() // artifacts live under /tmp/eval_output/<sessionId>/

	registry := newEvalKernelRegistry(dataDir, workingDir, func() time.Duration {
		return cfg.GetMaxTimeout()
	})

	return fantasy.NewAgentTool(
		EvalToolName,
		evalDescription(cfg.GetMaxTimeout()),
		func(ctx context.Context, params EvalParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if strings.TrimSpace(params.Code) == "" {
				return fantasy.NewTextErrorResponse("code is required"), nil
			}

			sessionID := GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.NewTextErrorResponse("eval requires a session context"), nil
			}

			kernel, _ := registry.get(sessionID)
			timeout := resolveEvalTimeout(&params, cfg)

			result := kernel.Run(ctx, params.Code, timeout, params.Reset)

			var output strings.Builder

			if result.Error != "" {
				fmt.Fprintf(&output, "Error: %s", result.Error)
				return fantasy.NewTextResponse(output.String()), nil
			}

			// Handle console spillover if output exceeds soft limit.
			consoleText := result.ConsoleOutput
			var artifactPath string

			if len(consoleText) > consoleSoftLimit {
				dir := filepath.Join(dataDir, "eval_output", sessionID)
				os.MkdirAll(dir, 0o755)
				name := fmt.Sprintf("console_%d.txt", time.Now().UnixNano())
				artifactPath = filepath.Join(dir, name)
				if err := os.WriteFile(artifactPath, []byte(consoleText), 0o644); err == nil {
					tailStart := len(consoleText) - consoleInlineTail
					consoleText = consoleText[tailStart:]
					fmt.Fprintf(&output, "Console output (%s — truncated; full output at %s):\n\n%s",
						formatBytes(len(result.ConsoleOutput)), artifactPath, consoleText)
				} else {
					fmt.Fprintf(&output, "Console output:\n\n%s", result.ConsoleOutput)
				}
			} else if consoleText != "" {
				fmt.Fprintf(&output, "Console output:\n\n%s", consoleText)
			}

			if result.ReturnValue != "" {
				if output.Len() > 0 {
					output.WriteString("\n\n")
				}
				fmt.Fprintf(&output, "Result: %s", result.ReturnValue)
			} else if output.Len() == 0 {
				output.WriteString("undefined")
			}

			resp := fantasy.NewTextResponse(output.String())

			if artifactPath != "" || consoleText != "" {
				return fantasy.WithResponseMetadata(resp, EvalResponseMetadata{
					ConsoleBytes: len(result.ConsoleOutput),
					ArtifactPath: artifactPath,
				}), nil
			}

			return resp, nil
		},
	)
}

func formatBytes(n int) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%dB", n)
	}
}
