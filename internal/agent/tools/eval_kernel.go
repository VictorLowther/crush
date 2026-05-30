package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/grafana/sobek"
	"github.com/charmbracelet/crush/internal/session"
)

// exportString converts a sobek value to a Go string, returning false for null/undefined.
func exportString(v sobek.Value) (string, bool) {
	if v == nil || sobek.IsNull(v) || sobek.IsUndefined(v) {
		return "", false
	}
	if s := v.ToString(); s != nil {
		return s.String(), true
	}
	return fmt.Sprintf("%v", v.Export()), true
}

// exportStringOrDefault returns the string value or the default if null/undefined.
func exportStringOrDefault(v sobek.Value, fallback string) string {
	if s, ok := exportString(v); ok {
		return s
	}
	return fallback
}

// toInt extracts an int from a value exported by sobek (numbers come through as float64).
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// evalResult holds the outcome of a single eval execution.
type evalResult struct {
	ConsoleOutput    string // console.log output (truncated to tail only)
	TruncationNotice string // appended notice, empty if not truncated
	ArtifactPath     string // console output file path (if any console output written)
	ReturnValue      string // last expression result
	Error            string // runtime or syntax error text, empty on success
}

// EvalKernel manages a per-session sobek.Runtime for stateful JavaScript evaluation.
type EvalKernel struct {
	mu          sync.Mutex
	vm          *sobek.Runtime
	sessID      string
	artifactDir string
	workingDir  string
	consoleFile *os.File
	totalLines  int
}

// NewEvalKernel creates a kernel for the given session. artifactDir is where
// console spillover files will be written.
func NewEvalKernel(sessionID, artifactDir string) *EvalKernel {
	return &EvalKernel{
		sessID:      sessionID,
		artifactDir: artifactDir,
	}
}

// NewEvalKernelWithWorkingDir creates a kernel with an explicit working directory
// for resolving relative file paths.
func NewEvalKernelWithWorkingDir(sessionID, artifactDir, workingDir string) *EvalKernel {
	return &EvalKernel{
		sessID:      sessionID,
		artifactDir: artifactDir,
		workingDir:  workingDir,
	}
}

// ensureVM lazily initializes the sobek.Runtime and injects helpers.
func (k *EvalKernel) ensureVM() {
	if k.vm == nil {
		k.vm = k.newVM()
	}
}

// newVM creates a new sandboxed runtime with injected globals.
func (k *EvalKernel) newVM() *sobek.Runtime {
	vm := sobek.New()
	k.injectHelpers(vm)
	return vm
}

// injectHelpers adds console, print, read, and env to the global scope.
func (k *EvalKernel) injectHelpers(vm *sobek.Runtime) {
	log := func(args ...sobek.Value) sobek.Value {
		parts := make([]string, 0, len(args))
		for _, a := range args {
			if s, ok := exportString(a); ok {
				parts = append(parts, s)
			} else {
				parts = append(parts, fmt.Sprintf("%v", a.Export()))
			}
		}
		k.consoleFile.WriteString(strings.Join(parts, " ") + "\n")
		return sobek.Undefined()
	}

	// Build console object.
	console := vm.NewObject()
	console.Set("log", log)
	console.Set("info", log)
	console.Set("warn", log)
	console.Set("error", log)
	vm.Set("console", console)
	vm.Set("print", log)

	// read(path, opts): read a file as text. opts may have {offset, limit} for line ranges.
	read := func(call sobek.FunctionCall) sobek.Value {
		path := exportStringOrDefault(call.Argument(0), "")
		if path == "" {
			return vm.ToValue("path is required")
		}

		// Resolve relative paths against working directory.
		if !filepath.IsAbs(path) && k.workingDir != "" {
			path = filepath.Join(k.workingDir, path)
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return vm.ToValue(fmt.Sprintf("error: %v", err))
		}

		content := string(data)
		opts := call.Argument(1)

		// Apply offset/limit if provided. Export() returns map[string]any for JS objects.
		if m, ok := opts.Export().(map[string]any); ok && len(m) > 0 {
			lines := strings.Split(content, "\n")
			totalLines := len(lines)

			start := 0
			end := totalLines

			if v, hasOffset := m["offset"]; hasOffset {
				if offset, isNum := toInt(v); isNum && offset > 0 {
					start = offset - 1 // convert 1-indexed to 0-indexed
					if start >= totalLines {
						start = totalLines - 1
					}
				}
			}
			if v, hasLimit := m["limit"]; hasLimit {
				if limit, isNum := toInt(v); isNum && limit > 0 {
					end = start + limit
					if end > totalLines {
						end = totalLines
					}
				}
			}

			content = strings.Join(lines[start:end], "\n")
		}

		return vm.ToValue(content)
	}
	vm.Set("read", read)

	// env(key?): get env var or all as object.
	env := func(call sobek.FunctionCall) sobek.Value {
		key := exportStringOrDefault(call.Argument(0), "")
		if key == "" {
			// Return all env vars as an object.
			envObj := vm.NewObject()
			for _, e := range os.Environ() {
				parts := strings.SplitN(e, "=", 2)
				if len(parts) == 2 {
					envObj.Set(parts[0], parts[1])
				}
			}
			return envObj
		}
		val := os.Getenv(key)
		if val == "" {
			return sobek.Undefined()
		}
		return vm.ToValue(val)
	}
	vm.Set("env", env)
}

// resetFile ensures a fresh console file is open for the next evaluation.
// On non-reset: keeps previous content (append mode).
// On reset: deletes the old file, creating a clean one.
func (k *EvalKernel) resetFile(isReset bool) {
	// Close the previous console file.
	if k.consoleFile != nil {
		k.consoleFile.Close()
		k.consoleFile = nil
	}

	if dir, err := session.EnsureSessionTempDir(k.sessID); err == nil {
		name := fmt.Sprintf("eval-console-%s.txt", k.sessID)
		path := filepath.Join(dir, name)

		if isReset {
			// Delete previous file for a clean slate.
			os.Remove(path)
		}
		// Open (or create) the file in append mode.
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			k.consoleFile = f
		}
	}
}
func (k *EvalKernel) Run(ctx context.Context, code string, timeout time.Duration, doReset bool) evalResult {
	// Always ensure file is open and current.
	k.resetFile(doReset)

	k.mu.Lock()
	if doReset {
		k.vm = k.newVM()
	} else {
		k.ensureVM()
	}

	vm := k.vm
	consoleFile := k.consoleFile
	k.mu.Unlock() // release lock before blocking on JS execution.

	// Set up interrupt-based timeout.
	timer := time.AfterFunc(timeout, func() {
		vm.Interrupt("timeout")
	})
	defer timer.Stop()

	// Also respect context cancellation.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			vm.Interrupt("cancelled")
		case <-done:
		}
	}()
	defer close(done)

	val, err := vm.RunString(code)

	if err != nil {
		switch e := err.(type) {
		case *sobek.InterruptedError:
			msg, _ := e.Value().(string)
			if msg == "" {
				msg = "interrupted"
			}
			if strings.Contains(msg, "timeout") {
				return evalResult{Error: fmt.Sprintf("execution timeout (%.0fs)", timeout.Seconds())}
			}
			return evalResult{Error: "execution cancelled"}
		case *sobek.Exception:
			return evalResult{Error: e.Error()}
		default:
			return evalResult{Error: err.Error()}
		}
	}

	// Read console output from the file (no close — keeps appending across calls).
	content, _ := os.ReadFile(consoleFile.Name())
	totalLines := strings.Count(string(content), "\n") + 1

	// Format console output with truncation.
	consoleOutput, truncationNotice := truncateToTail(
		string(content), consoleFile.Name(), totalLines, 0, "",
	)

	// Format return value.
	var returnValue string
	if sobek.IsNull(val) {
		returnValue = "null"
	} else if sobek.IsUndefined(val) {
		returnValue = "undefined"
	} else {
		exported := val.Export()
		switch v := exported.(type) {
		case string:
			returnValue = v
		default:
			returnValue = fmt.Sprintf("%v", v)
		}
	}

	var artifactPath string
	if consoleFile != nil {
		artifactPath = consoleFile.Name()
	}

	return evalResult{
		ConsoleOutput:    consoleOutput,
		TruncationNotice: truncationNotice,
		ArtifactPath:     artifactPath,
		ReturnValue:      returnValue,
	}
}

// Close cleans up the kernel. Call on session teardown.
func (k *EvalKernel) Close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.vm = nil
}
