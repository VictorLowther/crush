package tools

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/filepathext"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/permission"
)

//go:embed rm.md
var rmDescription string

const RmToolName = "rm"

type RmParams struct {
	Target    string `json:"target" description:"File or directory path to remove (supports glob patterns)"`
	Recursive bool   `json:"recursive,omitempty" description:"Recursively remove directories and their contents (default false)"`
	Force     bool   `json:"force,omitempty" description:"Ignore nonexistent paths and never prompt (default false)"`
}

type RmPermissionsParams struct {
	Target      string `json:"target"`
	Directories int    `json:"directories_removed,omitempty"`
	Files       int    `json:"files_removed,omitempty"`
	Size        int64  `json:"bytes_removed,omitempty"`
}

type RmResponseMetadata struct {
	Target      string `json:"target"`
	Directories int    `json:"directories_removed,omitempty"`
	Files       int    `json:"files_removed,omitempty"`
	Size        int64  `json:"bytes_removed,omitempty"`
}

func NewRmTool(permissions permission.Service, workingDir string) fantasy.AgentTool {
	return fantasy.NewAgentTool(
		RmToolName,
		rmDescription,
		func(ctx context.Context, params RmParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if params.Target == "" {
				return fantasy.NewTextErrorResponse("target is required"), nil
			}

			sessionID := GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.ToolResponse{}, fmt.Errorf("session ID is required for removing files")
			}

			target := filepathext.SmartJoin(workingDir, params.Target)

			// Resolve glob patterns
			var targets []string
			if strings.ContainsAny(params.Target, "*?[") {
				matched, err := filepath.Glob(target)
				if err != nil {
					return fantasy.NewTextErrorResponse(fmt.Sprintf("error resolving glob pattern: %v", err)), nil
				}
				if len(matched) == 0 {
					if params.Force {
						return fantasy.NewTextResponse("No files matched the pattern"), nil
					}
					return fantasy.NewTextErrorResponse(fmt.Sprintf("no files matched the pattern: %s", params.Target)), nil
				}
				targets = matched
			} else {
				targets = []string{target}
			}

			// Check if any target is a directory and validate recursive flag
			var fileCount, dirCount int
			var totalSize int64

			for _, t := range targets {
				info, err := os.Stat(t)
				if err != nil {
					if os.IsNotExist(err) {
						if params.Force {
							continue
						}
						return fantasy.NewTextErrorResponse(fmt.Sprintf("path does not exist: %s", t)), nil
					}
					return fantasy.ToolResponse{}, fmt.Errorf("failed to access path: %w", err)
				}

				if info.IsDir() {
					if !params.Recursive {
						return fantasy.NewTextErrorResponse(fmt.Sprintf("path is a directory: %s. Use recursive=true to remove directories and their contents", t)), nil
					}

					// Walk the directory to count files and calculate size before permission request.
					dirCount++
					fileErr := filepath.Walk(t, func(walkPath string, walkInfo os.FileInfo, walkErr error) error {
						if walkErr != nil {
							return walkErr
						}
						if walkPath == t {
							return nil // Skip the directory itself
						}
						if walkInfo.IsDir() {
							dirCount++
						} else {
							fileCount++
							totalSize += walkInfo.Size()
						}
						return nil
					})
					if fileErr != nil {
						return fantasy.ToolResponse{}, fmt.Errorf("failed to walk directory: %w", fileErr)
					}
				} else {
					fileCount++
					totalSize += info.Size()
				}
			}

			// Resolve the working directory for permission checks
			absWorkingDir, err := filepath.Abs(workingDir)
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("error resolving working directory: %w", err)
			}

			// Request permission
			p, err := permissions.Request(
				ctx,
				permission.CreatePermissionRequest{
					SessionID:   sessionID,
					Path:        fsext.PathOrPrefix(targets[0], absWorkingDir),
					ToolCallID:  call.ID,
					ToolName:    RmToolName,
					Action:      "delete",
					Description: fmt.Sprintf("Remove %s", targets[0]),
					Params: RmPermissionsParams{
						Target:      targets[0],
						Directories: dirCount,
						Files:       fileCount,
						Size:        totalSize,
					},
				},
			)
			if err != nil {
				return fantasy.ToolResponse{}, err
			}
			if !p {
				return NewPermissionDeniedResponse(), nil
			}

			// Perform removal
			var removedFiles []string
			for _, t := range targets {
				err = os.RemoveAll(t)
				if err != nil {
					return fantasy.ToolResponse{}, fmt.Errorf("failed to remove %s: %w", t, err)
				}
				removedFiles = append(removedFiles, t)
			}

			result := fmt.Sprintf("Removed: %s", strings.Join(removedFiles, "\n"))

			return fantasy.WithResponseMetadata(
				fantasy.NewTextResponse(result),
				RmResponseMetadata{
					Target:      params.Target,
					Directories: dirCount,
					Files:       fileCount,
					Size:        totalSize,
				},
			), nil
		},
	)
}
