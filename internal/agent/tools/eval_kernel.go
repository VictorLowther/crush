package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/grafana/sobek"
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

// evalOutputSink buffers console.log output in-memory up to softLimit,
// then spills to an artifact file so excess output doesn't bloat context.
type evalOutputSink struct {
	buf       bytes.Buffer
	file      *os.File
	softLimit int
	spilled   bool
}

func newEvalOutputSink(limit int) *evalOutputSink {
	return &evalOutputSink{softLimit: limit}
}

// initFile creates the spillover artifact file. Must be called before write if
// the caller knows it will exceed softLimit. Returns the absolute path or an error.
func (s *evalOutputSink) initFile(dir, prefix string) (string, error) {
	name := fmt.Sprintf("%s_%d.txt", prefix, time.Now().UnixNano())
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	s.file = f
	s.spilled = true
	return path, nil
}

// write appends text to the sink, spilling to disk if needed.
func (s *evalOutputSink) write(text string) error {
	if s.spilled {
		_, err := s.file.WriteString(text)
		return err
	}
	if s.buf.Len()+len(text) > s.softLimit {
		// spill threshold reached — flush buffer, but we need a file path first.
		// The kernel handles the initFile call; here we just defer to post-spill writes.
	}
	_, err := s.buf.WriteString(text)
	return err
}

// closeFile closes the artifact file if one was opened.
func (s *evalOutputSink) closeFile() {
	if s.file != nil {
		s.file.Close()
		s.file = nil
	}
}

// result returns the inline output text and the artifact file path (if spilled).
func (s *evalOutputSink) result() (string, string) {
	// Combine buffered content (before spill or if never spilled).
	all := s.buf.String()
	if s.spilled && s.file != nil {
		// Close to get final size.
		path := s.file.Name()
		s.closeFile()
		info, err := os.Stat(path)
		if err == nil && info.Size() > 0 {
			return all, path
		}
	}
	return all, ""
}

// evalResult holds the outcome of a single eval execution.
type evalResult struct {
	ConsoleOutput string // console.log output (truncated if spilled)
	ArtifactPath  string // spillover file path, empty if none
	ReturnValue   string // last expression result
	Error         string // runtime or syntax error text, empty on success
}

// EvalKernel manages a per-session sobek.Runtime for stateful JavaScript evaluation.
type EvalKernel struct {
	mu          sync.Mutex
	vm          *sobek.Runtime
	sessID      string
	artifactDir string
	workingDir  string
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

// reset creates a fresh VM, clearing all prior state.
func (k *EvalKernel) reset() {
	k.vm = k.newVM()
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
	// Capture a slice for console output.
	var logs []string

	log := func(args ...sobek.Value) sobek.Value {
		parts := make([]string, 0, len(args))
		for _, a := range args {
			if s, ok := exportString(a); ok {
				parts = append(parts, s)
			} else {
				parts = append(parts, fmt.Sprintf("%v", a.Export()))
			}
		}
		logs = append(logs, strings.Join(parts, " "))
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

	// Store logs slice on the VM as a Go-side reference for retrieval.
	vm.Set("__logs__", &logs)
}

// Run executes JavaScript code with a timeout, returning the result.
func (k *EvalKernel) Run(ctx context.Context, code string, timeout time.Duration, doReset bool) evalResult {
	k.mu.Lock()

	if doReset {
		k.reset()
	} else {
		k.ensureVM()
	}

	vm := k.vm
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

	k.mu.Lock()
	defer k.mu.Unlock()

	// Capture console output from __logs__.
	var logs []string
	vm.ExportTo(vm.Get("__logs__"), &logs)
	consoleOutput := strings.Join(logs, "\n")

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

	return evalResult{
		ConsoleOutput: consoleOutput,
		ReturnValue:   returnValue,
	}
}

// Close cleans up the kernel. Call on session teardown.
func (k *EvalKernel) Close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.vm = nil
}
