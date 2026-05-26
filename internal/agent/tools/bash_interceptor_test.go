package tools

import (
	"strings"
	"testing"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/stretchr/testify/require"
	"mvdan.cc/sh/v3/syntax"
)

func TestExtractCDPrefix_Simple(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		cmd           string
		wantDir       string
		wantRemaining string // re-serialized remainder after cd, or "" if not a cd-prefix
	}{
		{
			name:          "simple && chain",
			cmd:           "cd /tmp && ls",
			wantDir:       "/tmp",
			wantRemaining: "ls",
		},
		{
			name:          "simple ; separate stmts",
			cmd:           "cd /tmp; ls -la",
			wantDir:       "/tmp",
			wantRemaining: "ls -la",
		},
		{
			name:          "quoted path with spaces",
			cmd:           "cd '/path with spaces' && go test ./...",
			wantDir:       "/path with spaces",
			wantRemaining: "go test ./...",
		},
		{
			name:          "double-quoted path",
			cmd:           `cd "/home/user/project" && make`,
			wantDir:       "/home/user/project",
			wantRemaining: "make",
		},
		{
			name:          "relative path with &&",
			cmd:           "cd ../src && go build",
			wantDir:       "../src",
			wantRemaining: "go build",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			dir, remaining := extractCDPrefix(f)
			require.Equal(t, tc.wantDir, dir)
			require.Equal(t, tc.wantRemaining, remaining)
		})
	}
}

// Test CD prefix detection returns no match for non-cd commands.
func TestExtractCDPrefix_NoMatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cmd  string
	}{
		{"not a cd command", "grep pattern file.txt"},
		{"cd inside subshell", "(cd /tmp && ls)"},
		{"cd alone (no continuation)", "cd /tmp"},
		{"cd with only one arg then EOF", "cd /tmp ;"}, // single stmt with trailing semicolon
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			dir, remaining := extractCDPrefix(f)
			// Both should be empty: no cd prefix detected.
			require.Empty(t, dir, "expected no cd directory")
			require.Empty(t, remaining, "expected no rewritten command")
		})
	}
}

// Test trailing 2>&1 removal.
func TestRemoveTrailingRedir_StderrDup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		cmd          string
		wantStripped bool
		wantCmd      string // re-serialized command after stripping
	}{
		{
			name:         "simple 2>&1 at end",
			cmd:          "grep pattern file.txt 2>&1",
			wantStripped: true,
			wantCmd:      "grep pattern file.txt",
		},
		{
			name:         "2>&1 inside pipeline branch",
			cmd:          "cd foo && b 2>&1 | head -10",
			wantStripped: true,
			wantCmd:      "cd foo && b | head -10",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			stripped := removeTrailingDupOut(f)
			require.Equal(t, tc.wantStripped, stripped)

			var buf strings.Builder
			syntax.NewPrinter().Print(&buf, f)
			got := strings.TrimSpace(buf.String())
			require.Equal(t, tc.wantCmd, got)
		})
	}
}

func TestRemoveTrailingRedir_NoMatch(t *testing.T) {
	t.Parallel()

	tests := []string{
		"grep pattern file.txt",
		"echo hello > /tmp/out",  // not 2>&1, just a regular redirect
		"cat file.txt | head -5", // pipe but no 2>&1
	}

	for _, tc := range tests {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc), "")
			require.NoError(t, err)

			var countRedirs func([]*syntax.Stmt) int
			countRedirs = func(stmts []*syntax.Stmt) int {
				n := 0
				for _, s := range stmts {
					n += len(s.Redirs)
					if bc, ok := s.Cmd.(*syntax.BinaryCmd); ok {
						n += countRedirs([]*syntax.Stmt{bc.X})
						n += countRedirs([]*syntax.Stmt{bc.Y})
					}
				}
				return n
			}

			stripped := removeTrailingDupOut(f)
			require.False(t, stripped, "expected no stripping for %q", tc)

			f2, err := syntax.NewParser().Parse(strings.NewReader(tc), "")
			require.NoError(t, err)
			before := countRedirs(f2.Stmts)
			after := countRedirs(f.Stmts)
			require.Equal(t, before, after, "redirect count should be unchanged for %q", tc)
		})
	}
}

// Test head/tail pipe detection.
func TestDetectHeadTailPipe_Simple(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cmd  string
		want bool
	}{
		{"pipe to head", "cat file.txt | head -5", true},
		{"pipe to tail", "grep pattern files | tail -3", true},
		{"pipe to head in && chain", "cd foo && b 2>&1 | head -10", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			got := detectHeadTailPipe(f)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestDetectHeadTailPipe_NoMatch(t *testing.T) {
	t.Parallel()

	tests := []string{
		"cat file.txt",         // no pipe at all
		"head -10 < <(cd foo)", // head at start, not end of pipe
		"grep pattern file",    // no pipe
		"(cd /tmp && ls)",      // subshell, no head/tail at pipe end
	}

	for _, tc := range tests {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc), "")
			require.NoError(t, err)

			got := detectHeadTailPipe(f)
			require.False(t, got, "expected no head/tail pipe for %q", tc)
		})
	}
}

// Test tool interceptor matching.
func TestMatchToolInterceptor(t *testing.T) {
	t.Parallel()

	rules := []config.BashInterceptorRule{
		{Pattern: "^(cat|head|tail|less|more)$", TargetTool: "view", Message: "Use `view` instead."},
		{Pattern: "^(grep|rg)$", TargetTool: "grep", Message: "Use `grep` instead."},
		{Pattern: "^sed$", ArgPattern: "^-i|^--in-place", TargetTool: "edit", Message: "Use `edit` instead."},
	}

	tests := []struct {
		name string
		cmd  string
		want *InterceptedResult
	}{
		{
			name: "cat file.txt",
			cmd:  "cat file.txt",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},
		{
			name: "grep pattern file",
			cmd:  "grep pattern file.txt",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},
		{
			name: "sed -i match",
			cmd:  "sed -i 's/a/b/' file.txt",
			want: &InterceptedResult{TargetTool: "edit", Message: "Use `edit` instead."},
		},
		{
			name: "sed without -i no match",
			cmd:  "sed 's/a/b/' file.txt",
			want: nil,
		},
		{
			name: "echo with redirect",
			cmd:  "echo hello > file.txt",
			want: nil, // not in rules
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			got := matchToolInterceptor(f, newInterceptRules(rules))
			if tc.want == nil {
				require.Nil(t, got, "expected no interception for %q", tc.cmd)
			} else {
				require.NotNil(t, got, "expected interception for %q", tc.cmd)
				require.Equal(t, tc.want.TargetTool, got.TargetTool)
				require.Equal(t, tc.want.Message, got.Message)
			}
		})
	}
}

// Test the full pipeline: parse, cd-extract, 2>&1-strip, head/tail detect, tool intercept.
func TestRunInterceptor_FullPipeline(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		cmd       string
		wantDir   string
		wantCmd   string
		wantTips  []string
		wantInter bool
	}{
		{
			name:    "cd prefix only",
			cmd:     "cd /tmp && ls",
			wantDir: "/tmp",
			wantCmd: "ls",
		},
		{
			name:    "cd prefix + 2>&1 strip",
			cmd:     "cd /tmp && grep pattern file.txt 2>&1",
			wantDir: "/tmp",
			wantCmd: "grep pattern file.txt",
		},
		{
			name:    "2>&1 strip only (no cd)",
			cmd:     "grep pattern file.txt 2>&1",
			wantDir: "",
			wantCmd: "grep pattern file.txt",
		},
		{
			name:     "head/tail pipe only (no strip)",
			cmd:      "ls -la | head -5",
			wantDir:  "",
			wantCmd:  "ls -la | head -5",
			wantTips: []string{"head"},
		},
		{
			name:     "complex chained: cd + 2>&1 + head pipe",
			cmd:      "cd foo && b 2>&1 | head -10",
			wantDir:  "foo",
			wantCmd:  "b | head -10", // cd removed, 2>&1 removed, but pipe stays
			wantTips: []string{"head"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			result := runInterceptor(f, tc.cmd, nil /* no interceptor rules */)
			require.Equal(t, tc.wantDir, result.NewWorkingDir)
			require.Equal(t, tc.wantCmd, strings.TrimSpace(result.RewrittenCmd))
			require.Equal(t, len(tc.wantTips) > 0, result.HeadTailPipe)

			if tc.wantInter {
				require.NotNil(t, result.Intercepted)
			} else {
				require.Nil(t, result.Intercepted)
			}

			// Verify tips slice matches expected keywords.
			if len(tc.wantTips) > 0 {
				found := false
				for _, tip := range result.Tips {
					for _, kw := range tc.wantTips {
						if strings.Contains(tip, kw) {
							found = true
							break
						}
					}
				}
				require.True(t, found, "expected tip containing one of %v, got tips: %v", tc.wantTips, result.Tips)
			}
		})
	}
}

// Test piped command interception — when the top-level command is a BinaryCmd
// (pipeline), matchToolInterceptor should walk the tree to find the first
// CallExpr and check it against rules.
func TestMatchToolInterceptor_PipedCommands(t *testing.T) {
	t.Parallel()

	rules := []config.BashInterceptorRule{
		{Pattern: "^(cat|head|tail|less|more)$", TargetTool: "view", Message: "Use `view` instead."},
		{Pattern: "^(grep|rg)$", TargetTool: "grep", Message: "Use `grep` instead."},
		{Pattern: "^rm$", MatchAny: true, TargetTool: "rm", Message: "Use `rm` tool."},
	}

	tests := []struct {
		name string
		cmd  string
		want *InterceptedResult
	}{
		{
			name: "cat in pipe",
			cmd:  "cat file.txt | head -5",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},
		{
			name: "grep in pipe",
			cmd:  "grep pattern file.txt | wc -l",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},
		{
			name: "rm in pipe",
			cmd:  "rm old.txt | cat new.txt",
			want: &InterceptedResult{TargetTool: "rm", Message: "Use `rm` tool."},
		},
		{
			name: "command at pipe end not intercepted",
			cmd:  "ls -la | cat",
			want: nil,
		},
		{
			name: "cat on left of pipe is intercepted",
			cmd:  "cat file.txt | head -10",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},
		{
			name: "no matching command in pipe",
			cmd:  "echo hello | sort",
			want: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			got := matchToolInterceptor(f, newInterceptRules(rules))
			if tc.want == nil {
				require.Nil(t, got, "expected no interception for %q", tc.cmd)
			} else {
				require.NotNil(t, got, "expected interception for %q", tc.cmd)
				require.Equal(t, tc.want.TargetTool, got.TargetTool)
				require.Equal(t, tc.want.Message, got.Message)
			}
		})
	}
}

// Test interceptor walks arbitrarily complex chains of |, &&, ||, and ;
// to find matching commands at any depth.
func TestMatchToolInterceptor_ComplexChains(t *testing.T) {
	t.Parallel()

	rules := []config.BashInterceptorRule{
		{Pattern: "^(cat|head|tail|less|more)$", TargetTool: "view", Message: "Use `view` instead."},
		{Pattern: "^(grep|rg)$", TargetTool: "grep", Message: "Use `grep` instead."},
		{Pattern: "^rm$", MatchAny: true, TargetTool: "rm", Message: "Use `rm` tool."},
	}

	tests := []struct {
		name string
		cmd  string
		want *InterceptedResult
	}{
		// Three-pipe chains: only the leftmost command is checked.
		{
			name: "three pipes, match at far left",
			cmd:  "cat file.txt | sort | wc -l",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},
		{
			name: "three pipes, match at middle not intercepted",
			cmd:  "ls -la | grep pattern | tail -5",
			want: nil,
		},
		{
			name: "three pipes, match at far right not intercepted",
			cmd:  "ls | sort | cat",
			want: nil,
		},

		// Three-and chains.
		{
			name: "three ands, match at far left",
			cmd:  "grep foo file.txt && grep bar file.txt && echo done",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},
		{
			name: "three ands, match at far right",
			cmd:  "echo a && echo b && grep foo file.txt",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},

		// Three-or chains.
		{
			name: "three ors, match at far left",
			cmd:  "cat a.txt || cat b.txt || echo missing",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},
		{
			name: "three ors, match at far right",
			cmd:  "echo a || echo b || cat file.txt",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},

		// Mixed && then |.
		{
			name: "three-level: && && then |, match left of pipe",
			cmd:  "cat file.txt && echo a && ls -la | wc -l",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},
		{
			name: "three-level: && then |, match right of pipe",
			cmd:  "echo a && grep foo file.txt | wc -l",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},

		// Mixed | then &&: pipe left is checked first; grep inside the pipe
		// is NOT on the leftmost, so we skip to the && chain and match tail.
		{
			name: "three-level: | && then, match in and-chain",
			cmd:  "ls -la | grep pattern && echo found && tail file.txt",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."},
		},

		// Four-level chains.
		{
			name: "four pipes, match at position 2 not intercepted",
			cmd:  "ls -la | grep foo | sort | tail -5",
			want: nil,
		},
		{
			name: "four ands, match at position 3",
			cmd:  "echo a && echo b && rm file.txt && echo done",
			want: &InterceptedResult{TargetTool: "rm", Message: "Use `rm` tool."},
		},

		// Semicolon-separated statements (multiple Stmt entries).
		{
			name: "two semicolons, match second statement",
			cmd:  "echo a; grep foo file.txt; echo done",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},

		// Mixed ; then && then |.
		{
			name: "mixed ; and &&, match in second statement",
			cmd:  "echo a; grep foo file.txt && echo b | wc -l",
			want: &InterceptedResult{TargetTool: "grep", Message: "Use `grep` instead."},
		},

		// No match at all.
		{
			name: "complex chain with no matching commands",
			cmd:  "echo a && sort b | tail -5 || head file.txt",
			want: &InterceptedResult{TargetTool: "view", Message: "Use `view` instead."}, // head matches
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			got := matchToolInterceptor(f, newInterceptRules(rules))
			if tc.want == nil {
				require.Nil(t, got, "expected no interception for %q", tc.cmd)
			} else {
				require.NotNil(t, got, "expected interception for %q", tc.cmd)
				require.Equal(t, tc.want.TargetTool, got.TargetTool)
				require.Equal(t, tc.want.Message, got.Message)
			}
		})
	}
}

// Test full pipeline integration: cd prefix extraction + rewrite with interception.
func TestRunInterceptor_CDPlusInterception(t *testing.T) {
	t.Parallel()

	rules := []config.BashInterceptorRule{
		{Pattern: "^(grep|rg)$", TargetTool: "grep", Message: "Use `grep` tool."},
	}

	tests := []struct {
		name      string
		cmd       string
		wantDir   string
		wantCmd   string
		wantInter bool
	}{
		{
			name:      "cd prefix + grep",
			cmd:       "cd /tmp && grep foo bar.txt",
			wantDir:   "/tmp",
			wantCmd:   "grep foo bar.txt",
			wantInter: true,
		},
		{
			name:    "cd prefix + ls (not in rules)",
			cmd:     "cd /tmp && ls -la",
			wantDir: "/tmp",
			wantCmd: "ls -la",
		},
		{
			name:      "cd ; separate statement + grep",
			cmd:       "cd /tmp; grep foo bar.txt",
			wantDir:   "/tmp",
			wantCmd:   "grep foo bar.txt",
			wantInter: true, // grep matches the rule
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			result := runInterceptor(f, tc.cmd, rules)
			require.Equal(t, tc.wantDir, result.NewWorkingDir)
			require.Equal(t, tc.wantCmd, strings.TrimSpace(result.RewrittenCmd))

			if tc.wantInter {
				require.NotNil(t, result.Intercepted, "expected interception for %q", tc.cmd)
			} else {
				require.Nil(t, result.Intercepted, "expected no interception for %q", tc.cmd)
			}
		})
	}
}

// Test runInterceptor with piped commands (no cd prefix).
func TestRunInterceptor_Piped(t *testing.T) {
	t.Parallel()

	rules := []config.BashInterceptorRule{
		{Pattern: "^(cat|head|tail|less|more)$", TargetTool: "view", Message: "Use `view` instead."},
	}

	tests := []struct {
		name      string
		cmd       string
		wantDir   string
		wantCmd   string
		wantTips  bool
		wantInter bool
	}{
		{
			name:      "cat in pipe gets intercepted",
			cmd:       "cat file.txt | head -5",
			wantDir:   "",
			wantCmd:   "cat file.txt | head -5",
			wantTips:  true,
			wantInter: true,
		},
		{
			name:    "grep in pipe not matched by cat rule",
			cmd:     "grep foo file.txt | wc -l",
			wantDir: "",
			wantCmd: "grep foo file.txt | wc -l",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			result := runInterceptor(f, tc.cmd, rules)
			require.Equal(t, tc.wantDir, result.NewWorkingDir)
			require.Equal(t, tc.wantCmd, strings.TrimSpace(result.RewrittenCmd))

			if tc.wantTips {
				require.True(t, result.HeadTailPipe, "expected head/tail pipe detection")
				require.NotEmpty(t, result.Tips, "expected tips for piped command")
			}

			if tc.wantInter {
				require.NotNil(t, result.Intercepted, "expected interception")
			} else {
				require.Nil(t, result.Intercepted, "expected no interception")
			}
		})
	}
}

// Test 2>&1 stripping on commands without cd prefix.
func TestRunInterceptor_StderrDupOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cmd     string
		wantDir string
		wantCmd string
	}{
		{
			name:    "2>&1 at end of simple command",
			cmd:     "cat file.txt 2>&1",
			wantDir: "",
			wantCmd: "cat file.txt",
		},
		{
			name:    "2>&1 on pipe branch",
			cmd:     "ls -la 2>&1 | head -5",
			wantDir: "",
			wantCmd: "ls -la | head -5",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			result := runInterceptor(f, tc.cmd, nil)
			require.Equal(t, tc.wantDir, result.NewWorkingDir)
			require.Equal(t, tc.wantCmd, strings.TrimSpace(result.RewrittenCmd))
			require.Contains(t, result.Stripped, "2>&1")
		})
	}
}

// Test no rewrite when command has no rewrites needed.
func TestRunInterceptor_NoRequisite(t *testing.T) {
	t.Parallel()

	tests := []string{
		"echo hello world",
		"ls -la /tmp",
		"go build ./...",
	}

	for _, tc := range tests {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc), "")
			require.NoError(t, err)

			result := runInterceptor(f, tc, nil)
			require.Empty(t, result.NewWorkingDir)
			require.Equal(t, tc, strings.TrimSpace(result.RewrittenCmd))
			require.Empty(t, result.Stripped)
			require.Empty(t, result.Tips)
			require.False(t, result.HeadTailPipe)
			require.Nil(t, result.Intercepted)
		})
	}
}

// Test default rules are loaded and match expected patterns.
func TestDefaultBashInterceptorRules_Loaded(t *testing.T) {
	t.Parallel()

	rules := defaultBashInterceptorRules()
	require.NotEmpty(t, rules, "default rules should not be empty")

	// Verify all default rules are present.
	expectedPatterns := []string{
		"^cat$",
		"^(cat|head|tail|less|more)$",
		"^ls$",
		"^(grep|rg|ripgrep|ag|ack)$",
		"^(find|fd)$",
		"^sed$",
		"^perl$",
		"^awk$",
		"^(echo|printf)$",
		"^rm$",
	}

	foundPatterns := make(map[string]bool)
	for _, r := range rules {
		foundPatterns[r.Pattern] = true
	}

	for _, exp := range expectedPatterns {
		require.True(t, foundPatterns[exp], "default rule %q should be present", exp)
	}

	// Test that default rules are actually loaded via getInterceptorRules.
	cfg := &config.Config{
		Tools: config.Tools{
			Bash: config.BashConfig{
				Interceptor: config.BashInterceptorConfig{
					Enabled: true,
				},
			},
		},
	}

	interceptorRules := getInterceptorRules(cfg, true)
	require.NotEmpty(t, interceptorRules, "getInterceptorRules should return rules when enabled")

	// Intercept a known command.
	f, err := syntax.NewParser().Parse(strings.NewReader("cat file.txt"), "")
	require.NoError(t, err)

	got := matchToolInterceptor(f, newInterceptRules(interceptorRules))
	require.NotNil(t, got, "default rules should intercept cat")
	require.Equal(t, "view", got.TargetTool)
}

// TestDefaultBashInterceptorRules_Matching verifies each default rule matches
// its intended commands and does not match unrelated ones.
func TestDefaultBashInterceptorRules_Matching(t *testing.T) {
	t.Parallel()

	rules := defaultBashInterceptorRules()
	compiled := newInterceptRules(rules)

	tests := []struct {
		name string
		cmd  string
		want string // target tool name, empty means no interception
	}{
		// perl -i rules
		{name: "perl -i match", cmd: `perl -i -pe 's/a/b/' file.txt`, want: "edit"},
		{name: "perl -pi match", cmd: `perl -pi file.txt`, want: "edit"},
		{name: "perl without -i no match", cmd: `perl script.pl`, want: ""},

		// awk -i inplace rules
		{name: "awk -i inplace match", cmd: `awk -i inplace '{print}' file.txt`, want: "edit"},

		// echo/printf with redirect rules
		{name: "echo redirect match", cmd: `echo "hello" > file.txt`, want: "write"},
		{name: "printf redirect match", cmd: `printf "%s\n" foo > out.txt`, want: "write"},
		{name: "echo without redirect no match", cmd: `echo hello`, want: ""},

		// cat with redirect
		{name: "cat with redirect", cmd: `cat file.txt > copy.txt`, want: "write"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, err := syntax.NewParser().Parse(strings.NewReader(tt.cmd), "")
			require.NoError(t, err)
			got := matchToolInterceptor(f, compiled)
			if tt.want == "" {
				require.Nil(t, got, "expected no interception for %q", tt.cmd)
			} else {
				require.NotNil(t, got, "expected interception for %q", tt.cmd)
				require.Equal(t, tt.want, got.TargetTool)
			}
		})
	}
}

// Test that getInterceptorRules returns nil when disabled.
func TestGetInterceptorRules_Disabled(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Tools: config.Tools{
			Bash: config.BashConfig{
				Interceptor: config.BashInterceptorConfig{
					Enabled: false,
				},
			},
		},
	}

	rules := getInterceptorRules(cfg, false)
	require.Nil(t, rules, "should return nil when interceptor disabled")

	rules = getInterceptorRules(nil, false)
	require.Nil(t, rules, "should return nil when cfg is nil and disabled")
}

// Test that getInterceptorRules uses custom rules when provided.
func TestGetInterceptorRules_Custom(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Tools: config.Tools{
			Bash: config.BashConfig{
				Interceptor: config.BashInterceptorConfig{
					Enabled: true,
					Rules: []config.BashInterceptorRule{
						{Pattern: "^mycmd$", TargetTool: "custom", Message: "Custom rule"},
					},
				},
			},
		},
	}

	rules := getInterceptorRules(cfg, true)
	require.NotEmpty(t, rules)
	require.Equal(t, 1, len(rules))
	require.Equal(t, "^mycmd$", rules[0].Pattern)
	require.Equal(t, "custom", rules[0].TargetTool)

	// Verify default rules are NOT present when custom rules are set.
	for _, r := range rules {
		require.NotEqual(t, "^(cat|head|tail|less|more)$", r.Pattern)
	}
}

// Test CD prefix extraction with quoted paths and special characters.
func TestExtractCDPrefix_QuotedAndSpecial(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cmd      string
		wantDir  string
		wantRest string
	}{
		{
			name:     "single-quoted path with space",
			cmd:      "cd '/path/to dir' && ls",
			wantDir:  "/path/to dir",
			wantRest: "ls",
		},
		{
			name:     "double-quoted path",
			cmd:      `cd "/home/user/my project" && make`,
			wantDir:  "/home/user/my project",
			wantRest: "make",
		},
		{
			name:     "tilde expansion skipped (not literal)",
			cmd:      "cd ~/src && go build",
			wantDir:  "~/src",
			wantRest: "go build",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			dir, rest := extractCDPrefix(f)
			require.Equal(t, tc.wantDir, dir)
			require.Equal(t, tc.wantRest, rest)
		})
	}
}

// Test edge cases for head/tail pipe detection.
func TestDetectHeadTailPipe_EdgeCases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cmd  string
		want bool
	}{
		{
			name: "triple pipe chain ends with tail",
			cmd:  "find . | grep foo | tail -5",
			want: true,
		},
		{
			name: "and-chain with pipe to head",
			cmd:  "cd foo && ls | head -5",
			want: true,
		},
		{
			name: "head as first command (not end of pipe)",
			cmd:  "head -5 file.txt | cat",
			want: false,
		},
		{
			name: "tail in the middle of chain",
			cmd:  "ls | tail -10 | grep pattern",
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f, err := syntax.NewParser().Parse(strings.NewReader(tc.cmd), "")
			require.NoError(t, err)

			got := detectHeadTailPipe(f)
			require.Equal(t, tc.want, got, "unexpected head/tail detection for %q", tc.cmd)
		})
	}
}
