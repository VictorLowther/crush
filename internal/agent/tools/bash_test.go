package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/charmbracelet/crush/internal/shell"
	"github.com/stretchr/testify/require"
)

type mockBashPermissionService struct {
	*pubsub.Broker[permission.PermissionRequest]
}

func (m *mockBashPermissionService) Request(ctx context.Context, req permission.CreatePermissionRequest) (bool, error) {
	return true, nil
}

func (m *mockBashPermissionService) Grant(req permission.PermissionRequest) bool { return true }

func (m *mockBashPermissionService) Deny(req permission.PermissionRequest) bool { return true }

func (m *mockBashPermissionService) GrantPersistent(req permission.PermissionRequest) bool {
	return true
}

func (m *mockBashPermissionService) AutoApproveSession(sessionID string) {}

func (m *mockBashPermissionService) SetSkipRequests(skip bool) {}

func (m *mockBashPermissionService) SkipRequests() bool {
	return false
}

func (m *mockBashPermissionService) SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[permission.PermissionNotification] {
	return make(<-chan pubsub.Event[permission.PermissionNotification])
}

func TestBashTool_DefaultAutoBackgroundThreshold(t *testing.T) {
	workingDir := t.TempDir()
	tool := newBashToolForTest(workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "default threshold",
		Command:     "echo done",
	})

	require.False(t, resp.IsError)
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.False(t, meta.Background)
	require.Empty(t, meta.ShellID)
	require.Contains(t, meta.Output, "done")
}

func TestBashTool_TruncatedOutputReturnsShellID(t *testing.T) {
	workingDir := t.TempDir()
	tool := newBashToolForTest(workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// Generate output that exceeds the default tail limit (100 lines).
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "truncated output",
		Command:     "seq 1 200",
	})

	require.False(t, resp.IsError)
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))

	// Should include ShellID so job_output can retrieve full output.
	require.NotEmpty(t, meta.ShellID, "truncated output should include shell_id")
	require.NotEmpty(t, meta.OutputFile)

	// Response should mention job_output.
	require.Contains(t, resp.Content, "job_output")

	// Verify the shell is still accessible via the manager.
	bgManager := shell.GetBackgroundShellManager()
	_, ok := bgManager.Get(meta.ShellID)
	require.True(t, ok, "shell should still be in manager for truncated output")

	// Clean up.
	require.NoError(t, bgManager.Remove(meta.ShellID))
}

func TestBashTool_CustomAutoBackgroundThreshold(t *testing.T) {
	workingDir := t.TempDir()
	tool := newBashToolForTest(workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runBashTool(t, tool, ctx, BashParams{
		Description:         "custom threshold",
		Command:             "sleep 1.5 && echo done",
		AutoBackgroundAfter: 1,
	})

	require.False(t, resp.IsError)
	var meta BashResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.True(t, meta.Background)
	require.NotEmpty(t, meta.ShellID)
	require.Contains(t, resp.Content, "moved to background")

	bgManager := shell.GetBackgroundShellManager()
	require.NoError(t, bgManager.Kill(meta.ShellID))
}

type recordingPermissionService struct {
	*pubsub.Broker[permission.PermissionRequest]
	requestCount int
	allow        bool
}

func (m *recordingPermissionService) Request(ctx context.Context, req permission.CreatePermissionRequest) (bool, error) {
	m.requestCount++
	return m.allow, nil
}

func (m *recordingPermissionService) Grant(req permission.PermissionRequest) bool { return true }

func (m *recordingPermissionService) Deny(req permission.PermissionRequest) bool { return true }

func (m *recordingPermissionService) GrantPersistent(req permission.PermissionRequest) bool {
	return true
}

func (m *recordingPermissionService) AutoApproveSession(sessionID string) {}

func (m *recordingPermissionService) SetSkipRequests(skip bool) {}

func (m *recordingPermissionService) SkipRequests() bool {
	return false
}

func (m *recordingPermissionService) SubscribeNotifications(ctx context.Context) <-chan pubsub.Event[permission.PermissionNotification] {
	return make(<-chan pubsub.Event[permission.PermissionNotification])
}

func newBashToolForTest(workingDir string) fantasy.AgentTool {
	permissions := &mockBashPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	return NewBashTool(permissions, workingDir, attribution, "test-model")
}

func newBashToolWithRecordingPerms(workingDir string, allow bool) (fantasy.AgentTool, *recordingPermissionService) {
	perms := &recordingPermissionService{
		Broker: pubsub.NewBroker[permission.PermissionRequest](),
		allow:  allow,
	}
	attribution := &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	return NewBashTool(perms, workingDir, attribution, "test-model"), perms
}

func TestBashTool_ChainedCommandsRequirePermission(t *testing.T) {
	workingDir := t.TempDir()
	tool, perms := newBashToolWithRecordingPerms(workingDir, true)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// ls && echo should trigger permission check.
	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "chained ls",
		Command:     "ls && echo done",
	})

	require.False(t, resp.IsError)
	require.Equal(t, 1, perms.requestCount, "chained command should trigger permission request")

	// Plain ls should NOT trigger permission check.
	perms.requestCount = 0
	resp = runBashTool(t, tool, ctx, BashParams{
		Description: "plain ls",
		Command:     "ls -la",
	})

	require.False(t, resp.IsError)
	require.Equal(t, 0, perms.requestCount, "plain ls should not trigger permission request")
}

func TestBashTool_ChainedCommandsDenied(t *testing.T) {
	workingDir := t.TempDir()
	tool, perms := newBashToolWithRecordingPerms(workingDir, false)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runBashTool(t, tool, ctx, BashParams{
		Description: "chained ls denied",
		Command:     "ls && rm -rf /",
	})

	require.Equal(t, 1, perms.requestCount)
	require.Contains(t, resp.Content, "User denied permission")
}

func runBashTool(t *testing.T, tool fantasy.AgentTool, ctx context.Context, params BashParams) fantasy.ToolResponse {
	t.Helper()

	input, err := json.Marshal(params)
	require.NoError(t, err)

	call := fantasy.ToolCall{
		ID:    "test-call",
		Name:  BashToolName,
		Input: string(input),
	}

	resp, err := tool.Run(ctx, call)
	require.NoError(t, err)
	return resp
}

func TestTruncateToTail_NoTruncation(t *testing.T) {
	t.Parallel()

	content := "line1\nline2\nline3"
	result, notice := truncateToTail(content, "/tmp/output.log", 3, shell.DefaultTailLines, "")

	require.Equal(t, content, result)
	require.Empty(t, notice)
}

func TestTruncateToTail_ExceedsLineLimit(t *testing.T) {
	t.Parallel()

	// Create content with more than MaxTailLines lines.
	lines := make([]string, shell.MaxTailLines+500)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d", i)
	}
	content := strings.Join(lines, "\n")
	totalLines := len(lines)

	result, notice := truncateToTail(content, "/tmp/output.log", totalLines, shell.MaxTailLines, "001")

	// Should be truncated to MaxTailLines.
	resultLineCount := len(strings.Split(result, "\n"))
	require.LessOrEqual(t, resultLineCount, shell.MaxTailLines)

	// Notice should include accurate line range matching displayed content.
	require.NotEmpty(t, notice)
	require.Contains(t, notice, "/tmp/output.log")
	require.Contains(t, notice, fmt.Sprintf("of %d", totalLines))

	// Extract the "Showing lines X-Y" range from the notice.
	var start, end int
	noticeStr := strings.TrimPrefix(notice, "\n\n")
	_, err := fmt.Sscanf(noticeStr, "[Showing lines %d-%d", &start, &end)
	require.NoError(t, err)
	require.Equal(t, totalLines, end, "end of range should match total lines")

	// Start should align with the number of displayed lines.
	require.Equal(t, resultLineCount, end-start+1, "displayed line count should match range")

	require.Contains(t, notice, "grep")
	require.Contains(t, notice, "view")
	require.Contains(t, notice, "Background shell ID: 001")
}

func TestTruncateToTail_NoShellID(t *testing.T) {
	t.Parallel()

	lines := make([]string, shell.MaxTailLines+100)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d", i)
	}
	content := strings.Join(lines, "\n")

	result, notice := truncateToTail(content, "/tmp/output.log", len(lines), shell.MaxTailLines, "")

	require.NotEmpty(t, notice)
	require.NotContains(t, notice, "Background shell ID")

	_ = result
}

func TestTruncateToTail_ExceedsByteLimit(t *testing.T) {
	t.Parallel()

	// Create content with many moderate lines that exceed the byte limit.
	mediumLine := strings.Repeat("x", 1024) // ~1KB per line
	numLines := MaxOutputBytes/1024 + 50    // enough to exceed byte limit
	lines := make([]string, numLines)
	for i := range lines {
		lines[i] = fmt.Sprintf("line-%d %s", i, mediumLine)
	}
	content := strings.Join(lines, "\n")
	totalLines := numLines

	result, notice := truncateToTail(content, "/tmp/output.log", totalLines, shell.DefaultTailLines, "")

	// Should be truncated to fit within MaxOutputBytes.
	require.LessOrEqual(t, len(result), MaxOutputBytes)
	require.NotEmpty(t, notice)
}

func TestFormatOutput_WithTruncation(t *testing.T) {
	t.Parallel()

	lines := make([]string, shell.MaxTailLines+100)
	for i := range lines {
		lines[i] = fmt.Sprintf("output-%d", i)
	}
	content := strings.Join(lines, "\n")

	result := formatOutput(content, nil, "/tmp/bash-out-001.log", shell.MaxTailLines+100, shell.MaxTailLines, "001")

	// Should include the artifact notice and shell ID.
	require.Contains(t, result, "/tmp/bash-out-001.log")
	require.Contains(t, result, "grep")
	require.Contains(t, result, "view")
	require.Contains(t, result, "Background shell ID: 001")
}

func TestFormatOutput_WithExitCode(t *testing.T) {
	t.Parallel()

	content := "some output"
	result := formatOutput(content, &shellExitError{code: 1}, "/tmp/output.log", 5, shell.DefaultTailLines, "")

	require.Contains(t, result, "Exit code 1")
}

func TestFormatOutput_NoTruncation(t *testing.T) {
	t.Parallel()

	content := "small output"
	result := formatOutput(content, nil, "/tmp/output.log", 1, shell.DefaultTailLines, "")

	require.Equal(t, "small output", result)
	require.NotContains(t, result, "/tmp/output.log")
}

// shellExitError is a minimal exit status error for testing formatOutput.
type shellExitError struct{ code int }

func (e *shellExitError) Error() string { return "exit status 1" }
