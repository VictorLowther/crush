package tools

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/shell"
	"mvdan.cc/sh/v3/syntax"
)

type BashParams struct {
	Description         string `json:"description" description:"A brief description of what the command does, try to keep it under 30 characters or so"`
	Command             string `json:"command" description:"The command to execute"`
	WorkingDir          string `json:"working_dir,omitempty" description:"The working directory to execute the command in (defaults to current directory)"`
	RunInBackground     bool   `json:"run_in_background,omitempty" description:"Set to true (boolean) to run this command in the background. Use job_output to read the output later."`
	AutoBackgroundAfter int    `json:"auto_background_after,omitempty" description:"Seconds to wait before automatically moving the command to a background job (default: 60)"`
}

type BashPermissionsParams struct {
	Description         string `json:"description"`
	Command             string `json:"command"`
	WorkingDir          string `json:"working_dir"`
	RunInBackground     bool   `json:"run_in_background"`
	AutoBackgroundAfter int    `json:"auto_background_after"`
}

type BashResponseMetadata struct {
	StartTime        int64  `json:"start_time"`
	EndTime          int64  `json:"end_time"`
	Output           string `json:"output"`
	Description      string `json:"description"`
	WorkingDirectory string `json:"working_directory"`
	Background       bool   `json:"background,omitempty"`
	ShellID          string `json:"shell_id,omitempty"`
	OutputFile       string `json:"output_file,omitempty"`
}

const (
	BashToolName = "bash"

	DefaultAutoBackgroundAfter = 60    // Commands taking longer automatically become background jobs
	MaxOutputBytes             = 30000 // secondary cap for tail-only truncation
	BashNoOutput               = "no output"
)

//go:embed bash.md.tpl
var bashDescriptionTmpl []byte

var bashDescriptionTpl = template.Must(
	template.New("bashDescription").
		Parse(string(bashDescriptionTmpl)),
)

type bashDescriptionData struct {
	BannedCommands string
	MaxOutputBytes int
	Attribution    config.Attribution
	ModelID        string
	RgAvailable    bool
}

var bannedCommands = []string{
	// Network/Download tools
	"alias",
	"aria2c",
	"axel",
	"chrome",
	"curl",
	"curlie",
	"firefox",
	"http-prompt",
	"httpie",
	"links",
	"lynx",
	"nc",
	"safari",
	"scp",
	"ssh",
	"telnet",
	"w3m",
	"wget",
	"xh",

	// System administration
	"doas",
	"su",
	"sudo",

	// Package managers
	"apk",
	"apt",
	"apt-cache",
	"apt-get",
	"dnf",
	"dpkg",
	"emerge",
	"home-manager",
	"makepkg",
	"opkg",
	"pacman",
	"paru",
	"pkg",
	"pkg_add",
	"pkg_delete",
	"portage",
	"rpm",
	"yay",
	"yum",
	"zypper",

	// System modification
	"at",
	"batch",
	"chkconfig",
	"crontab",
	"fdisk",
	"mkfs",
	"mount",
	"parted",
	"service",
	"systemctl",
	"umount",

	// Network configuration
	"firewall-cmd",
	"ifconfig",
	"ip",
	"iptables",
	"netstat",
	"pfctl",
	"route",
	"ufw",
}

func bashDescription(attribution *config.Attribution, modelID string) string {
	bannedCommandsStr := strings.Join(bannedCommands, ", ")
	var out bytes.Buffer
	if err := bashDescriptionTpl.Execute(&out, bashDescriptionData{
		BannedCommands: bannedCommandsStr,
		MaxOutputBytes: MaxOutputBytes,
		Attribution:    *attribution,
		ModelID:        modelID,
		RgAvailable:    getRg() != "",
	}); err != nil {
		// this should never happen.
		panic("failed to execute bash description template: " + err.Error())
	}
	return out.String()
}

func blockFuncs() []shell.BlockFunc {
	return []shell.BlockFunc{
		shell.CommandsBlocker(bannedCommands),

		// System package managers
		shell.ArgumentsBlocker("apk", []string{"add"}, nil),
		shell.ArgumentsBlocker("apt", []string{"install"}, nil),
		shell.ArgumentsBlocker("apt-get", []string{"install"}, nil),
		shell.ArgumentsBlocker("dnf", []string{"install"}, nil),
		shell.ArgumentsBlocker("pacman", nil, []string{"-S"}),
		shell.ArgumentsBlocker("pkg", []string{"install"}, nil),
		shell.ArgumentsBlocker("yum", []string{"install"}, nil),
		shell.ArgumentsBlocker("zypper", []string{"install"}, nil),

		// Language-specific package managers
		shell.ArgumentsBlocker("brew", []string{"install"}, nil),
		shell.ArgumentsBlocker("cargo", []string{"install"}, nil),
		shell.ArgumentsBlocker("gem", []string{"install"}, nil),
		shell.ArgumentsBlocker("go", []string{"install"}, nil),
		shell.ArgumentsBlocker("npm", []string{"install"}, []string{"--global"}),
		shell.ArgumentsBlocker("npm", []string{"install"}, []string{"-g"}),
		shell.ArgumentsBlocker("pip", []string{"install"}, []string{"--user"}),
		shell.ArgumentsBlocker("pip3", []string{"install"}, []string{"--user"}),
		shell.ArgumentsBlocker("pnpm", []string{"add"}, []string{"--global"}),
		shell.ArgumentsBlocker("pnpm", []string{"add"}, []string{"-g"}),
		shell.ArgumentsBlocker("yarn", []string{"global", "add"}, nil),

		// `go test -exec` can run arbitrary commands
		shell.ArgumentsBlocker("go", []string{"test"}, []string{"-exec"}),
	}
}

func NewBashTool(permissions permission.Service, workingDir string, cfg *config.ConfigStore, modelID string) fantasy.AgentTool {
	var rules []config.BashInterceptorRule
	if cfg != nil && cfg.Config() != nil {
		rules = getInterceptorRules(cfg.Config(), cfg.Config().Tools.Bash.Interceptor.Enabled)
	}

	return fantasy.NewAgentTool(
		BashToolName,
		string(bashDescription(attributionFromCfg(cfg), modelID)),
		func(ctx context.Context, params BashParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if params.Command == "" {
				return fantasy.NewTextErrorResponse("missing command"), nil
			}

			// Run the bash interceptor: silently extract cd prefixes, strip redundant
			// 2>&1 redirections, detect head/tail pipes, and optionally intercept
			// bash commands that duplicate built-in tool behavior.
			rawCommand := params.Command
			f, parseErr := syntax.NewParser().Parse(strings.NewReader(rawCommand), "")

			var tips []string
			if parseErr == nil {
				result := runInterceptor(f, rawCommand, rules)

				// Apply cd prefix extraction: a leading `cd dir` in the command always takes
				// precedence over any `working_dir` supplied by the model.
				if result.NewWorkingDir != "" {
					params.WorkingDir = result.NewWorkingDir
				}

				// Apply command rewrite (cd stripped + 2>&1 removed).
				if result.RewrittenCmd != rawCommand {
					params.Command = result.RewrittenCmd
				}

			// Collect tips for appending to output.
			if len(result.Tips) > 0 {
				tips = append(tips, result.Tips...)
			}
			if len(result.Stripped) > 0 {
				parsetips := fmt.Sprintf("Output already has stderr merged into stdout and is truncated to the last 100 lines; NEVER use patterns like `2>&1`, `| head`, or `| tail`.")
				if !slices.Contains(tips, parsetips) {
					tips = append(tips, parsetips)
				}
			}

				// Short-circuit if a tool interceptor rule matched.
				if result.Intercepted != nil {
					msg := fmt.Sprintf("Blocked: %s", result.Intercepted.Message)
					return fantasy.NewTextErrorResponse(msg), nil
				}
			}

			// Determine working directory
			execWorkingDir := cmp.Or(params.WorkingDir, workingDir)

			isSafeReadOnly := false
			cmdLower := strings.ToLower(params.Command)

			if !containsCommandChaining(params.Command) {
				for _, safe := range safeCommands {
					if strings.HasPrefix(cmdLower, safe) {
						if len(cmdLower) == len(safe) || cmdLower[len(safe)] == ' ' || cmdLower[len(safe)] == '-' {
							isSafeReadOnly = true
							break
						}
					}
				}
			}

			sessionID := GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.ToolResponse{}, fmt.Errorf("session ID is required for executing shell command")
			}
			if !isSafeReadOnly {
				p, err := permissions.Request(
					ctx,
					permission.CreatePermissionRequest{
						SessionID:   sessionID,
						Path:        execWorkingDir,
						ToolCallID:  call.ID,
						ToolName:    BashToolName,
						Action:      "execute",
						Description: fmt.Sprintf("Execute command: %s", params.Command),
						Params:      BashPermissionsParams(params),
					},
				)
				if err != nil {
					return fantasy.ToolResponse{}, err
				}
				if !p {
					return NewPermissionDeniedResponse(), nil
				}
			}

			// If explicitly requested as background, start immediately with detached context
			if params.RunInBackground {
				startTime := time.Now()
				bgManager := shell.GetBackgroundShellManager()
				bgManager.Cleanup()
				// Use background context so it continues after tool returns
				bgShell, err := bgManager.Start(context.Background(), execWorkingDir, session.GetSessionTempDir(sessionID), blockFuncs(), params.Command, params.Description)
				if err != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("error starting background shell: %w", err)
				}

				// Wait a short time to detect fast failures (blocked commands, syntax errors, etc.)
				time.Sleep(1 * time.Second)
				tail, totalLines, done, execErr := bgShell.GetTail(shell.DefaultTailLines)

				if done {
					// Command failed or completed very quickly
					output := formatOutput(tail, execErr, bgShell.OutputFile(), totalLines, shell.DefaultTailLines, bgShell.ID)

					// If output was truncated, keep the shell in the manager so job_output can read more.
					wasTruncated := totalLines > shell.DefaultTailLines || len(tail) > MaxOutputBytes
					if !wasTruncated {
						bgManager.Remove(bgShell.ID)
					}

					metadata := BashResponseMetadata{
						StartTime:        startTime.UnixMilli(),
						EndTime:          time.Now().UnixMilli(),
						Output:           output,
						Description:      params.Description,
						Background:       params.RunInBackground,
						WorkingDirectory: bgShell.WorkingDir,
						OutputFile:       bgShell.OutputFile(),
					}
					if wasTruncated {
						metadata.ShellID = bgShell.ID
					}
					if output == "" {
						return fantasy.WithResponseMetadata(fantasy.NewTextResponse(BashNoOutput), metadata), nil
					}
					output += fmt.Sprintf("\n\n<cwd>%s</cwd>", normalizeWorkingDir(bgShell.WorkingDir))
					return fantasy.WithResponseMetadata(fantasy.NewTextResponse(output), metadata), nil
				}

				// Still running after fast-failure check - return as background job
				metadata := BashResponseMetadata{
					StartTime:        startTime.UnixMilli(),
					EndTime:          time.Now().UnixMilli(),
					Description:      params.Description,
					WorkingDirectory: bgShell.WorkingDir,
					Background:       true,
					ShellID:          bgShell.ID,
				}
				response := fmt.Sprintf("Background shell started with ID: %s\n\nUse job_output tool to view output or job_kill to terminate.", bgShell.ID)
				return fantasy.WithResponseMetadata(fantasy.NewTextResponse(response), metadata), nil
			}

			// Start synchronous execution with auto-background support
			startTime := time.Now()

			// Start with detached context so it can survive if moved to background
			bgManager := shell.GetBackgroundShellManager()
			bgManager.Cleanup()
			bgShell, err := bgManager.Start(context.Background(), execWorkingDir, session.GetSessionTempDir(sessionID), blockFuncs(), params.Command, params.Description)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error starting shell: %w", err)
			}

			// Wait for either completion, auto-background threshold, or context cancellation
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()

			autoBackgroundAfter := cmp.Or(params.AutoBackgroundAfter, DefaultAutoBackgroundAfter)
			autoBackgroundThreshold := time.Duration(autoBackgroundAfter) * time.Second
			timeout := time.After(autoBackgroundThreshold)

			var tail string
			var totalLines int
			var done bool
			var execErr error

		waitLoop:
			for {
				select {
				case <-ticker.C:
					tail, totalLines, done, execErr = bgShell.GetTail(shell.DefaultTailLines)
					if done {
						break waitLoop
					}
				case <-timeout:
					tail, totalLines, done, execErr = bgShell.GetTail(shell.DefaultTailLines)
					break waitLoop
				case <-ctx.Done():
					// Incoming context was cancelled before we moved to background
					// Kill the shell and return error
					bgManager.Kill(bgShell.ID)
					return fantasy.ToolResponse{}, ctx.Err()
				}
			}

			if done {
				// Command completed within threshold - return synchronously
				output := formatOutput(tail, execErr, bgShell.OutputFile(), totalLines, shell.DefaultTailLines, bgShell.ID)

				// If output was truncated, keep the shell in the manager so job_output can read more.
				wasTruncated := totalLines > shell.DefaultTailLines || len(tail) > MaxOutputBytes
				if !wasTruncated {
					// Remove from background manager since we're returning directly
					// Don't call Kill() as it cancels the context and corrupts the exit code
					bgManager.Remove(bgShell.ID)
				}

				metadata := BashResponseMetadata{
					StartTime:        startTime.UnixMilli(),
					EndTime:          time.Now().UnixMilli(),
					Output:           output,
					Description:      params.Description,
					Background:       params.RunInBackground,
					WorkingDirectory: bgShell.WorkingDir,
					OutputFile:       bgShell.OutputFile(),
				}
				if wasTruncated {
					metadata.ShellID = bgShell.ID
				}
				if output == "" {
					return fantasy.WithResponseMetadata(fantasy.NewTextResponse(BashNoOutput), metadata), nil
				}
				output += fmt.Sprintf("\n\n<cwd>%s</cwd>", normalizeWorkingDir(bgShell.WorkingDir))
				return fantasy.WithResponseMetadata(fantasy.NewTextResponse(output), metadata), nil
			}

			// Still running - keep as background job
			metadata := BashResponseMetadata{
				StartTime:        startTime.UnixMilli(),
				EndTime:          time.Now().UnixMilli(),
				Description:      params.Description,
				WorkingDirectory: bgShell.WorkingDir,
				Background:       true,
				ShellID:          bgShell.ID,
			}
			response := fmt.Sprintf("Command is taking longer than expected and has been moved to background.\n\nBackground shell ID: %s\n\nUse job_output tool to view output or job_kill to terminate.", bgShell.ID)
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse(response), metadata), nil
		},
	)
}

// formatOutput formats the output of a completed command, adding error
// information and truncating to tail-only if necessary. When output is
// truncated, a notice with the full output file path and shell ID is appended
// so the LLM can use job_output, grep, or view to read more.
func formatOutput(output string, execErr error, outputFile string, totalLines int, lines int, shellID string) string {
	output, notice := truncateToTail(output, outputFile, totalLines, lines, shellID)

	if execErr == nil {
		return output + notice
	}

	interrupted := shell.IsInterrupt(execErr)
	exitCode := shell.ExitCode(execErr)

	errorMessage := execErr.Error()
	if interrupted {
		errorMessage += "\nCommand was aborted before completion"
	} else if exitCode != 0 {
		errorMessage += fmt.Sprintf("\nExit code %d", exitCode)
	}

	if output != "" {
		output += "\n"
	}
	output += errorMessage

	return output + notice
}

// truncateToTail truncates content to the last N lines (or MaxOutputBytes
// bytes), whichever is reached first. The lines parameter defaults to
// shell.DefaultTailLines when <= 0 and is capped at shell.MaxTailLines.
// If shellID is non-empty it is included in the truncation notice so the LLM
// can use job_output to retrieve more. Returns the truncated text and a notice
// (empty if no truncation was needed).
func truncateToTail(content string, outputFile string, totalLines int, lines int, shellID string) (string, string) {
	if lines <= 0 {
		lines = shell.DefaultTailLines
	}
	if lines > shell.MaxTailLines {
		lines = shell.MaxTailLines
	}

	contentLines := strings.Count(content, "\n") + 1

	if contentLines <= lines && len(content) <= MaxOutputBytes && totalLines <= lines {
		return content, ""
	}

	// Keep only the last N lines.
	split := strings.Split(content, "\n")
	contentLines = len(split)
	startIdx := max(contentLines-lines, 0)

	truncated := strings.Join(split[startIdx:], "\n")

	// If still over byte budget, trim head further (one line at a time).
	for len(truncated) > MaxOutputBytes && startIdx < contentLines-1 {
		startIdx++
		truncated = strings.Join(split[startIdx:], "\n")
	}

	displayedLines := len(strings.Split(truncated, "\n"))
	endLine := totalLines
	startLine := max(endLine-displayedLines+1, 1)
	notice := fmt.Sprintf("\n\n[Showing lines %d-%d of %d. Full output: %s]", startLine, endLine, totalLines, outputFile)
	if shellID != "" {
		notice += fmt.Sprintf("\nBackground shell ID: %s", shellID)
	}
	notice += "\nUse job_output with a higher lines param to retrieve more, grep to search, or view to read specific sections."

	return truncated, notice
}

func normalizeWorkingDir(path string) string {
	if runtime.GOOS == "windows" {
		path = strings.ReplaceAll(path, fsext.WindowsWorkingDirDrive(), "")
	}
	return filepath.ToSlash(path)
}

// attributionFromCfg extracts the Attribution from a ConfigStore, returning a safe
// default if unavailable.
func attributionFromCfg(cfg *config.ConfigStore) *config.Attribution {
	if cfg == nil || cfg.Config() == nil {
		return &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	}
	if cfg.Config().Options == nil || cfg.Config().Options.Attribution == nil {
		return &config.Attribution{TrailerStyle: config.TrailerStyleNone}
	}
	return cfg.Config().Options.Attribution
}
