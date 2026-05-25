package shell

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/crush/internal/csync"
)

const (
	// MaxBackgroundJobs is the maximum number of concurrent background jobs allowed.
	MaxBackgroundJobs = 50
	// CompletedJobRetentionMinutes is how long to keep completed jobs before auto-cleanup (8 hours).
	CompletedJobRetentionMinutes = 8 * 60

	// tailChunkSize is the size of each chunk read backward from the output file.
	tailChunkSize = 8192
	// tailMaxLineSize caps individual lines; larger ones are silently skipped.
	tailMaxLineSize = 1024 * 1024
	// MaxTailLines is the hard cap on lines returned by GetTail.
	MaxTailLines = 3000
	// DefaultTailLines is the default number of lines returned by GetTail and truncateToTail.
	DefaultTailLines = 100
)

// BackgroundShell represents a shell running in the background.
type BackgroundShell struct {
	ID          string
	Command     string
	Description string
	Shell       *Shell
	WorkingDir  string
	ctx         context.Context
	cancel      context.CancelFunc
	outputFile  string // path to the output log file ($CRUSH_TMPDIR/bash-out-$shell_id.log)
	done        chan struct{}
	exitErr     error
	completedAt atomic.Int64 // Unix timestamp when job completed (0 if still running)
}

// BackgroundShellManager manages background shell instances.
type BackgroundShellManager struct {
	shells *csync.Map[string, *BackgroundShell]
}

var (
	backgroundManager     *BackgroundShellManager
	backgroundManagerOnce sync.Once
	idCounter             atomic.Uint64
)

// newBackgroundShellManager creates a new BackgroundShellManager instance.
func newBackgroundShellManager() *BackgroundShellManager {
	return &BackgroundShellManager{
		shells: csync.NewMap[string, *BackgroundShell](),
	}
}

// GetBackgroundShellManager returns the singleton background shell manager.
func GetBackgroundShellManager() *BackgroundShellManager {
	backgroundManagerOnce.Do(func() {
		backgroundManager = newBackgroundShellManager()
	})
	return backgroundManager
}

// Start creates and starts a new background shell with the given command.
// If tmpdir is non-empty, CRUSH_TMPDIR will be set in the shell environment
// and output will be written to $CRUSH_TMPDIR/bash-out-$shell_id.log.
func (m *BackgroundShellManager) Start(ctx context.Context, workingDir string, tmpdir string, blockFuncs []BlockFunc, command string, description string) (*BackgroundShell, error) {
	// Check job limit
	if m.shells.Len() >= MaxBackgroundJobs {
		return nil, fmt.Errorf("maximum number of background jobs (%d) reached. Please terminate or wait for some jobs to complete", MaxBackgroundJobs)
	}

	id := fmt.Sprintf("%03X", idCounter.Add(1))

	if tmpdir == "" {
		panic("tmpdir must be provided for background shell")
	}

	env := append(os.Environ(), fmt.Sprintf("CRUSH_TMPDIR=%s", tmpdir))

	shell := NewShell(&Options{
		WorkingDir: workingDir,
		Env:        env,
		BlockFuncs: blockFuncs,
	})

	shellCtx, cancel := context.WithCancel(ctx)

	// Create the output file for capturing shell output.
	if err := os.MkdirAll(tmpdir, 0o700); err != nil {
		cancel()
		return nil, fmt.Errorf("creating temp directory %s: %w", tmpdir, err)
	}

	outputFile := fmt.Sprintf("%s/bash-out-%s.log", tmpdir, id)
	outFile, err := os.Create(outputFile)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("creating output file %s: %w", outputFile, err)
	}

	bgShell := &BackgroundShell{
		ID:          id,
		Command:     command,
		Description: description,
		WorkingDir:  workingDir,
		Shell:       shell,
		ctx:         shellCtx,
		cancel:      cancel,
		outputFile:  outputFile,
		done:        make(chan struct{}),
	}

	m.shells.Set(id, bgShell)

	go func() {
		defer close(bgShell.done)
		defer outFile.Close()

		err := shell.ExecStream(shellCtx, command, outFile, outFile)

		bgShell.exitErr = err
		bgShell.completedAt.Store(time.Now().Unix())
	}()

	return bgShell, nil
}

// Get retrieves a background shell by ID.
func (m *BackgroundShellManager) Get(id string) (*BackgroundShell, bool) {
	return m.shells.Get(id)
}

// Remove removes a background shell from the manager without terminating it.
// This is useful when a shell has already completed and you just want to clean up tracking.
func (m *BackgroundShellManager) Remove(id string) error {
	_, ok := m.shells.Take(id)
	if !ok {
		return fmt.Errorf("background shell not found: %s", id)
	}
	return nil
}

// Kill terminates a background shell by ID.
func (m *BackgroundShellManager) Kill(id string) error {
	shell, ok := m.shells.Take(id)
	if !ok {
		return fmt.Errorf("background shell not found: %s", id)
	}

	shell.cancel()
	<-shell.done
	return nil
}

// BackgroundShellInfo contains information about a background shell.
type BackgroundShellInfo struct {
	ID          string
	Command     string
	Description string
}

// List returns all background shell IDs.
func (m *BackgroundShellManager) List() []string {
	ids := make([]string, 0, m.shells.Len())
	for id := range m.shells.Seq2() {
		ids = append(ids, id)
	}
	return ids
}

// Cleanup removes completed jobs that have been finished for more than the retention period
func (m *BackgroundShellManager) Cleanup() int {
	now := time.Now().Unix()
	retentionSeconds := int64(CompletedJobRetentionMinutes * 60)

	var toRemove []string
	for shell := range m.shells.Seq() {
		completedAt := shell.completedAt.Load()
		if completedAt > 0 && now-completedAt > retentionSeconds {
			toRemove = append(toRemove, shell.ID)
		}
	}

	for _, id := range toRemove {
		m.Remove(id)
	}

	return len(toRemove)
}

// KillAll terminates all background shells. The provided context bounds how
// long the function waits for each shell to exit.
func (m *BackgroundShellManager) KillAll(ctx context.Context) {
	shells := slices.Collect(m.shells.Seq())
	m.shells.Reset(map[string]*BackgroundShell{})

	var wg sync.WaitGroup
	for _, shell := range shells {
		wg.Go(func() {
			shell.cancel()
			select {
			case <-shell.done:
			case <-ctx.Done():
			}
		})
	}
	wg.Wait()
}

// OutputFile returns the path to the shell's output log file.
func (bs *BackgroundShell) OutputFile() string { return bs.outputFile }

// GetTail reads the last N lines from the output file without loading the
// entire file into memory. The lines parameter is capped at MaxTailLines.
// Returns the tail text, total line count, done status, and exit error.
func (bs *BackgroundShell) GetTail(lines int) (tail string, totalLines int, done bool, execErr error) {
	if lines <= 0 {
		lines = DefaultTailLines
	}
	if lines > MaxTailLines {
		lines = MaxTailLines
	}

	select {
	case <-bs.done:
		done = true
	default:
		done = false
	}

	file, err := os.Open(bs.outputFile)
	if err != nil {
		return "", 0, done, fmt.Errorf("opening output file: %w", err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return "", 0, done, fmt.Errorf("stating output file: %w", err)
	}
	if stat.Size() == 0 {
		return "", 0, done, bs.exitErr
	}

	// Seek backward in chunks, collecting lines and counting total.
	var collected []string
	pos := stat.Size()
	var remainder []byte

	for pos > 0 {
		chunkStart := max(pos-tailChunkSize, 0)
		chunkLen := int(pos - chunkStart)
		if chunkLen == 0 {
			break
		}

		if _, err := file.Seek(chunkStart, 0); err != nil {
			return "", 0, done, fmt.Errorf("seeking output file: %w", err)
		}

		chunk := make([]byte, chunkLen)
		if _, err := io.ReadFull(file, chunk); err != nil {
			return "", 0, done, fmt.Errorf("reading output file: %w", err)
		}

		// Count newlines in this chunk for the total line tally.
		totalLines += bytes.Count(chunk, []byte("\n"))

		// Only collect tail lines if we still need them.
		if len(collected) < lines {
			data := append(chunk, remainder...)
			parts := bytes.Split(data, []byte("\n"))

			// Handle incomplete last line (remainder for next earlier chunk).
			if len(data) > 0 && data[len(data)-1] != '\n' {
				remainder = parts[len(parts)-1]
				parts = parts[:len(parts)-1]
			} else {
				remainder = nil
			}

			// Collect lines from end to start.
			for i := len(parts) - 1; i >= 0 && len(collected) < lines; i-- {
				if len(parts[i]) <= tailMaxLineSize {
					collected = append(collected, string(parts[i]))
				}
			}
		}

		pos = chunkStart
	}

	// Check if the file ends with a newline. If not, there's an unterminated last line.
	if stat.Size() > 0 {
		if _, err := file.Seek(-1, io.SeekEnd); err == nil {
			buf := make([]byte, 1)
			if _, err := file.Read(buf); err == nil && buf[0] != '\n' {
				totalLines++
			}
		}
	}

	// Reverse: we collected lines end-to-start, need start-to-end order.
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}

	tail = strings.Join(collected, "\n")
	return tail, totalLines, done, bs.exitErr
}

// GetOutput returns the current output of a background shell by reading from
// the output file on disk. Deprecated: use GetTail instead for large files.
func (bs *BackgroundShell) GetOutput() (output string, done bool, err error) {
	select {
	case <-bs.done:
		data, readErr := os.ReadFile(bs.outputFile)
		if readErr != nil {
			return "", true, fmt.Errorf("reading output file: %w", readErr)
		}
		return string(data), true, bs.exitErr
	default:
		data, readErr := os.ReadFile(bs.outputFile)
		if readErr != nil {
			return "", false, fmt.Errorf("reading output file: %w", readErr)
		}
		return string(data), false, nil
	}
}

// IsDone checks if the background shell has finished execution.
func (bs *BackgroundShell) IsDone() bool {
	select {
	case <-bs.done:
		return true
	default:
		return false
	}
}

// Wait blocks until the background shell completes.
func (bs *BackgroundShell) Wait() {
	<-bs.done
}

func (bs *BackgroundShell) WaitContext(ctx context.Context) bool {
	select {
	case <-bs.done:
		return true
	case <-ctx.Done():
		return false
	}
}
