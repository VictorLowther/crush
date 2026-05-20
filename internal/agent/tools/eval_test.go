package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/stretchr/testify/require"
)

func callEval(t *testing.T, tool fantasy.AgentTool, ctx context.Context, params EvalParams) fantasy.ToolResponse {
	t.Helper()
	input, err := json.Marshal(params)
	require.NoError(t, err)

	call := fantasy.ToolCall{
		ID:    "test-call",
		Name:  EvalToolName,
		Input: string(input),
	}

	resp, err := tool.Run(ctx, call)
	require.NoError(t, err)
	return resp
}

func TestEvalTool_RequiredFields(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: ""})
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "code is required")

	resp = callEval(t, tool, ctx, EvalParams{Code: "  \n  "})
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "code is required")
}

func TestEvalTool_Arithmetic(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: "2 + 3"})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "5")

	resp = callEval(t, tool, ctx, EvalParams{Code: "(10 - 2) * 3 / 4"})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "6")
}

func TestEvalTool_ConsoleLog(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: `console.log("hello world"); 42`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Console output:")
	require.Contains(t, resp.Content, "hello world")
	require.Contains(t, resp.Content, "Result: 42")
}

func TestEvalTool_PrintAlias(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: `print("via print"); 1`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "via print")
	require.Contains(t, resp.Content, "Result: 1")
}

func TestEvalTool_Environment(t *testing.T) {

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	t.Setenv("CRUSH_EVAL_TEST", "yes")

	resp := callEval(t, tool, ctx, EvalParams{Code: `env("CRUSH_EVAL_TEST")`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Result: yes")

	// Undefined env var returns undefined.
	resp = callEval(t, tool, ctx, EvalParams{Code: `typeof env("__NONEXISTENT_VAR__X__")`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "undefined")
}

func TestEvalTool_ReadFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tool := NewEvalTool(dir, config.ToolEval{})

	testFile := filepath.Join(dir, "test.txt")
	require.NoError(t, os.WriteFile(testFile, []byte("line one\nline two\nline three\n"), 0o644))

	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Read full file.
	resp := callEval(t, tool, ctx, EvalParams{Code: `read("test.txt")`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "line one")
	require.Contains(t, resp.Content, "line two")
	require.Contains(t, resp.Content, "line three")

	// Read with offset+limit: {offset: 2, limit: 1} returns only line two.
	resp = callEval(t, tool, ctx, EvalParams{Code: `read("test.txt", {offset: 2, limit: 1})`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "line two")
	require.NotContains(t, resp.Content, "line one")
	require.NotContains(t, resp.Content, "line three")

	// Read with offset only: {offset: 2} returns lines two and three.
	resp = callEval(t, tool, ctx, EvalParams{Code: `read("test.txt", {offset: 2})`})
	require.False(t, resp.IsError)
	require.NotContains(t, resp.Content, "line one")
	require.Contains(t, resp.Content, "line two")
	require.Contains(t, resp.Content, "line three")

	// Read with limit only: {limit: 1} returns only line one.
	resp = callEval(t, tool, ctx, EvalParams{Code: `read("test.txt", {limit: 2})`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "line one")
	require.Contains(t, resp.Content, "line two")
	require.NotContains(t, resp.Content, "line three")

	// Read non-existent file returns error string.
	resp = callEval(t, tool, ctx, EvalParams{Code: `read("nope.txt")`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "error:")
}

func TestEvalTool_StatePersistence(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Define a variable.
	resp := callEval(t, tool, ctx, EvalParams{Code: `const x = [1, 2, 3]`})
	require.False(t, resp.IsError)

	// Use it in the next call.
	resp = callEval(t, tool, ctx, EvalParams{Code: `x.map(n => n * 2)`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Result: [2 4 6]")

	// Verify original is unchanged.
	resp = callEval(t, tool, ctx, EvalParams{Code: `x.join(",")`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Result: 1,2,3")
}

func TestEvalTool_Reset(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	callEval(t, tool, ctx, EvalParams{Code: `const x = 42`})

	// After reset, x should be undefined.
	resp := callEval(t, tool, ctx, EvalParams{Code: `typeof x`, Reset: true})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Result: undefined")
}

func TestEvalTool_SyntaxError(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: `const x = [1,,`})
	require.False(t, resp.IsError) // Tool errors don't set IsError, they return error text.
	require.Contains(t, resp.Content, "Error:")
}

func TestEvalTool_RuntimeError(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: `undefined.foo()`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Error:")
}

func TestEvalTool_ContextTimeout(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	resp := callEval(t, tool, ctx, EvalParams{Code: `for (var i = 0; ; i++) { var x = i * 2 }`})
	// After context timeout, response should be either an error or a partial result.
	require.NotEmpty(t, resp.Content)
}

func TestEvalTool_NullAndUndefined(t *testing.T) {
	t.Parallel()

	tool := NewEvalTool(t.TempDir(), config.ToolEval{})
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := callEval(t, tool, ctx, EvalParams{Code: `null`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Result: null")

	resp = callEval(t, tool, ctx, EvalParams{Code: `undefined`})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "Result: undefined")
}

func TestResolveEvalTimeout(t *testing.T) {
	t.Parallel()

	cfg := config.ToolEval{}

	// Omitted → default.
	params := &EvalParams{}
	timeout := resolveEvalTimeout(params, cfg)
	require.Equal(t, defaultEvalTimeout, timeout)

	// Zero → clamped to min.
	zero := 0
	params.Timeout = &zero
	timeout = resolveEvalTimeout(params, cfg)
	require.Equal(t, minEvalTimeout, timeout)

	// Normal value.
	norm := 30
	params.Timeout = &norm
	timeout = resolveEvalTimeout(params, cfg)
	require.Equal(t, 30*time.Second, timeout)

	// Exceeds max → clamped.
	huge := 999
	params.Timeout = &huge
	timeout = resolveEvalTimeout(params, cfg)
	require.Equal(t, cfg.GetMaxTimeout(), timeout)

	// Negative → min.
	neg := -5
	params.Timeout = &neg
	timeout = resolveEvalTimeout(params, cfg)
	require.Equal(t, minEvalTimeout, timeout)
}

func TestEvalKernel_Spillover(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	kernel := NewEvalKernel("spillover-test", dir)
	ctx := context.Background()

	// Generate a large console output (exceeds soft limit).
	var lines strings.Builder
	for i := 0; i < 5000; i++ {
		lines.WriteString("console.log('")
		lines.WriteString(strings.Repeat("x", 20))
		lines.WriteString("');\n")
	}

	result := kernel.Run(ctx, lines.String(), 10*time.Second, false)
	require.Empty(t, result.Error)

	// Console output should be large.
	require.Greater(t, len(result.ConsoleOutput), consoleSoftLimit)
}

func TestEvalKernel_ContextCancellation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	kernel := NewEvalKernel("cancel-test", dir)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately.

	result := kernel.Run(ctx, `for (var i = 0; ; i++);`, 300*time.Second, false)
	require.Contains(t, result.Error, "cancelled")
}
