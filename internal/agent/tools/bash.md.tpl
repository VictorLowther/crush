Execute shell commands; long-running commands automatically move to background and return a shell ID.

The per-session temp directory is available as `$CRUSH_TMPDIR`. Files and artifacts
written there are auto-permitted and survive across tool calls within the same session.

<cross_platform>
Uses mvdan/sh interpreter (Bash-compatible on all platforms including Windows).
Use forward slashes for paths: "ls C:/foo/bar" not "ls C:\foo\bar".
Common shell builtins and core utils available on Windows.
</cross_platform>

<critical>
- NEVER use Linux coreutils (`cat`, `head`, `tail`, `less`, `more`, `ls`) when a dedicated tool suffices — ALWAYS prefer `view`, `ls`, `grep`.
- NEVER pipe through `| head -n N` or `| tail -n N` — output is already truncated to the last 100 lines (max {{ .MaxOutputBytes }} bytes).
- NEVER redirect with `2>&1` — stdout and stderr are already merged.
</critical>

<execution_steps>
1. Directory Verification: If creating directories/files, use LS tool to verify parent exists
2. Security Check: Banned commands ({{ .BannedCommands }}) return error - explain to user. Safe read-only commands execute without prompts
3. Command Execution: Execute with proper quoting, capture output
4. Auto-Background: Commands exceeding 1 minute (default, configurable via `auto_background_after`) automatically move to background and return shell ID
5. Output Processing: Keep last 100 lines by default (max {{ .MaxOutputBytes }} bytes). When truncated, a shell ID is returned so you can use job_output to retrieve more, and a notice with the full output file path is appended for grep or view
6. Return Result: Include errors, metadata with <cwd></cwd> tags
</execution_steps>

<output_truncation>
- Bash output defaults to the last 100 lines; use `job_output` with a higher `lines` param to retrieve more (max 3000)
- A notice at the end of the response provides the full output file path
- Use `grep` (or `rg`) to search the full output file for errors, warnings, or specific patterns
- Use `view` with `offset` and `limit` to read specific sections of the output file
- The full output file is always available at the path shown in the notice, even when output is not truncated
</output_truncation>

<usage_notes>
- Command required, working_dir optional (defaults to current directory)
- A leading `cd dir && cmd` in the command is automatically rewritten: `dir` is used as `working_dir` and `cmd` runs in the new directory.
- IMPORTANT: Use Grep/Glob/Agent tools instead of 'find'/'grep'. Use View/LS tools instead of 'cat'/'head'/'tail'/'ls'
- Chain with ';' or '&&', avoid newlines except in quoted strings
- Each command runs in independent shell (no state persistence between calls)
- Prefer absolute paths over 'cd' (use 'cd' only if user explicitly requests)
{{- if .RgAvailable }}
- Ripgrep (`rg`) is available; prefer it over `grep` for faster, more intuitive searching
{{- end }}
</usage_notes>

<background_execution>
- Set run_in_background=true to run commands in a separate background shell
- Returns a shell ID for managing the background process
- Use job_output tool to view current output from background shell
- Use job_kill tool to terminate a background shell
- IMPORTANT: NEVER use `&` at the end of commands to run in background - use run_in_background parameter instead
- Commands that should run in background:
  * Long-running servers (e.g., `npm start`, `python -m http.server`, `node server.js`)
  * Watch/monitoring tasks (e.g., `npm run watch`, `tail -f logfile`)
  * Continuous processes that don't exit on their own
  * Any command expected to run indefinitely
- Commands that should NOT run in background:
  * Build commands (e.g., `npm run build`, `go build`)
  * Test suites (e.g., `npm test`, `pytest`)
  * Git operations
  * File operations
  * Short-lived scripts
</background_execution>

<examples>
Good: pytest /foo/bar/tests
Bad: cd /foo/bar && pytest tests
</examples>