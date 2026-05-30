package tools

import (
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"strings"
	"sync"
	"time"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/session"
)

const (
	EvalToolName       = "eval"
	defaultEvalTimeout = 60 * time.Second
	minEvalTimeout     = 1 * time.Second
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
	ConsoleBytes       int    `json:"console_bytes"`
	ArtifactPath       string `json:"artifact_path,omitempty"`
	TruncationNotice   string `json:"truncation_notice,omitempty"`
}

// evalKernelRegistry manages per-session EvalKernels.
type evalKernelRegistry struct {
	mu            sync.Mutex
	kernels       map[string]*EvalKernel
	workingDir    string
	getMaxTimeout func() time.Duration
}

func newEvalKernelRegistry(workingDir string, getMaxTimeout func() time.Duration) *evalKernelRegistry {
	return &evalKernelRegistry{
		kernels:       make(map[string]*EvalKernel),
		workingDir:    workingDir,
		getMaxTimeout: getMaxTimeout,
	}
}

func (r *evalKernelRegistry) get(sessionID string) (*EvalKernel, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()

	kernel, ok := r.kernels[sessionID]
	if !ok {
		artifactDir := session.GetSessionTempDir(sessionID)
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
	registry := newEvalKernelRegistry(workingDir, func() time.Duration {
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
			var notice string

			if consoleText != "" {
				fmt.Fprintf(&output, "Console output:\n\n%s", consoleText)
			}
			if result.TruncationNotice != "" {
				notice = result.TruncationNotice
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

			if notice != "" {
				resp = fantasy.WithResponseMetadata(resp, EvalResponseMetadata{
					ConsoleBytes:  len(consoleText),
					ArtifactPath:  result.ArtifactPath,
					TruncationNotice: notice,
				})
			}

			return resp, nil
		},
	)
}
