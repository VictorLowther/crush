package tools

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/charmbracelet/crush/internal/config"
	"mvdan.cc/sh/v3/syntax"
)

// InterceptedResult describes a matched interceptor rule.
type InterceptedResult struct {
	TargetTool string
	Message    string
}

// InterceptorResult holds the outcome of parsing a command through all
// silent-rewrite and interception passes.
type InterceptorResult struct {
	NewWorkingDir string   // extracted cd target, if any
	RewrittenCmd  string   // re-serialized command after silent rewrites
	Stripped      []string // descriptions of what was silently removed
	Tips          []string // warnings about head/tail pipes
	HeadTailPipe  bool     // true if a pipe to head/tail was detected
	Intercepted   *InterceptedResult
}

var _regexpMu  sync.RWMutex
var _regexpCache = make(map[string]*regexp.Regexp)

// mustCompileRegex compiles and caches a regex pattern in a thread-safe manner.
func mustCompileRegex(pattern string) *regexp.Regexp {
	_regexpMu.RLock()
	if re, ok := _regexpCache[pattern]; ok {
		_regexpMu.RUnlock()
		return re
	}
	_regexpMu.RUnlock()

	_regexpMu.Lock()
	defer _regexpMu.Unlock()
	// Double-check after acquiring write lock.
	if re, ok := _regexpCache[pattern]; ok {
		return re
	}
	re := regexp.MustCompile(pattern)
	_regexpCache[pattern] = re
	return re
}

// defaultBashInterceptorRules returns the built-in rules that redirect common
// shell patterns to Crush's dedicated tools.
func defaultBashInterceptorRules() []config.BashInterceptorRule {
	return []config.BashInterceptorRule{
		{Pattern: "^cat$", TargetTool: "write", Message: "Use the `write` tool instead of cat redirection.", HasRedirect: true},
		{Pattern: "^(cat|head|tail|less|more)$", TargetTool: "view", Message: "Use the `view` tool for reading files and directories."},
		{Pattern: "^ls$", ArgPattern: "^[^-]", TargetTool: "ls", Message: "Use the `ls` tool for listing directory contents."},
		{Pattern: "^(grep|rg|ripgrep|ag|ack)$", TargetTool: "grep", Message: "Use the `grep` tool for searching file contents."},
		{Pattern: "^(find|fd)$", ArgPattern: "^-((name|iname|type|glob|follow))\\b", TargetTool: "glob", Message: "Use the `glob` tool for file pattern matching."},
		{Pattern: "^sed$", ArgPattern: "^(-i|--in-place)", TargetTool: "edit", Message: "Use the `edit` tool for in-place file editing."},
		{Pattern: "^perl$", ArgPattern: "-[pn]*i", TargetTool: "edit", Message: "Use the `edit` tool for in-place file editing."},
		{Pattern: "^awk$", ArgPattern: "-i\\s+inplace", TargetTool: "edit", Message: "Use the `edit` tool for in-place file editing."},
		{Pattern: "^(echo|printf)$", TargetTool: "write", Message: "Use the `write` tool instead of echo/printf redirection.", HasRedirect: true},
		{Pattern: "^rm$", MatchAny: true, TargetTool: "rm", Message: "Use the `rm` tool for removing files and directories."},
	}
}

// getInterceptorRules returns the effective rules: user-defined if set, otherwise defaults.
// Returns nil when interceptor is disabled (so tool interception is off but silent rewrites still apply).
func getInterceptorRules(cfg *config.Config, enabled bool) []config.BashInterceptorRule {
	if !enabled || cfg == nil {
		return nil // disabled: silent rewrites apply, but tool interception is off
	}
	if len(cfg.Tools.Bash.Interceptor.Rules) == 0 {
		return defaultBashInterceptorRules() // no custom rules defined → use defaults
	}
	rules := make([]config.BashInterceptorRule, 0, len(cfg.Tools.Bash.Interceptor.Rules))
	for _, r := range cfg.Tools.Bash.Interceptor.Rules {
		if r.Disabled {
			continue
		}
		rules = append(rules, r)
	}
	return rules
}

// compiledRule holds a pre-compiled interceptor rule for fast matching.
type compiledRule struct {
	pattern     string
	argRegex    *regexp.Regexp
	targetTool  string
	message     string
	matchAny    bool // if true, skip argument checking entirely (always match)
	hasRedirect bool  // if true, requires the command to have at least one redirect (e.g., > file)
}

// newInterceptRules compiles rules for fast matching.
func newInterceptRules(rules []config.BashInterceptorRule) []*compiledRule {
	out := make([]*compiledRule, 0, len(rules))
	for _, r := range rules {
		if r.Pattern == "" {
			continue
		}
		cr := &compiledRule{pattern: r.Pattern, targetTool: r.TargetTool, message: r.Message, matchAny: r.MatchAny, hasRedirect: r.HasRedirect}
		if r.ArgPattern != "" {
			cr.argRegex = mustCompileRegex(r.ArgPattern)
		}
		out = append(out, cr)
	}
	return out
}

// runInterceptor executes all silent-rewrite and interception passes on the
// parsed command AST. Returns a result describing what was found/rewritten.
func runInterceptor(f *syntax.File, rawCmd string, rules []config.BashInterceptorRule) InterceptorResult {
	result := InterceptorResult{RewrittenCmd: rawCmd}

	// 1. Extract cd prefix (cd dir && cmd or cd dir; cmd).
	if dir, remaining := extractCDPrefix(f); dir != "" {
		result.NewWorkingDir = dir
		result.RewrittenCmd = remaining
		result.Stripped = append(result.Stripped, fmt.Sprintf("cd %q prefix", dir))
	}

	// 2. Remove trailing 2>&1 from the (potentially rewritten) AST.
	if result.RewrittenCmd != rawCmd {
		rewritten, err := syntax.NewParser().Parse(strings.NewReader(result.RewrittenCmd), "")
		if err == nil {
			f = rewritten
		}
	}

	if removeTrailingDupOut(f) {
		var buf strings.Builder
		syntax.NewPrinter().Print(&buf, f)
		result.RewrittenCmd = strings.TrimSpace(buf.String())
		result.Stripped = append(result.Stripped, "2>&1")
	}

	// Re-parse for remaining passes (after all rewrites).
	if f2, err := syntax.NewParser().Parse(strings.NewReader(result.RewrittenCmd), ""); err == nil {
		f = f2
	}

	// 3. Detect head/tail pipes (warning only, no rewrite).
	if detectHeadTailPipe(f) {
		result.HeadTailPipe = true
		result.Tips = append(result.Tips, "Output is already truncated; `| head`/`| tail` only hides content. Do not use these patterns.")
	}

	// 4. Check tool interceptor rules (block+redirect if matched).
	if len(rules) > 0 {
		result.Intercepted = matchToolInterceptor(f, newInterceptRules(rules))
	}

	return result
}

// extractCDPrefix walks the AST and detects a leading "cd <dir>" followed by
// && or ; chain to another command. Returns (dir, remainingCommand) where
// remainingCommand is the re-serialized rest of the command after the cd.
func extractCDPrefix(f *syntax.File) (dir string, remaining string) {
	if len(f.Stmts) == 0 {
		return "", ""
	}

	stmt := f.Stmts[0]

	switch stmt.Cmd.(type) {
	case *syntax.BinaryCmd:
		bc := stmt.Cmd.(*syntax.BinaryCmd)
		if bc.Op != syntax.AndStmt {
			return "", ""
		}
		x := bc.X
		if c, ok := x.Cmd.(*syntax.CallExpr); ok && isCDCommand(c) {
			dir = cdArgValue(c.Args[1])
			var buf strings.Builder
			syntax.NewPrinter().Print(&buf, bc.Y)
			remaining = strings.TrimSpace(buf.String())
		}

	default:
		if c, ok := stmt.Cmd.(*syntax.CallExpr); ok && isCDCommand(c) {
			if len(f.Stmts) >= 2 {
				dir = cdArgValue(c.Args[1])
				var buf strings.Builder
				syntax.NewPrinter().Print(&buf, f.Stmts[1])
				remaining = strings.TrimSpace(buf.String())
			}
		}
	}

	return dir, remaining
}

// isCDCommand reports whether the CallExpr represents a "cd <dir>" command.
func isCDCommand(c *syntax.CallExpr) bool {
	return len(c.Args) >= 2 && wordLitStr(c.Args[0]) == "cd"
}

// cdArgValue extracts the directory string from a cd argument Word.
// Handles literal, single-quoted, and double-quoted words.
func cdArgValue(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	lit := w.Lit()
	if lit != "" {
		return lit
	}
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			return p.Value
		case *syntax.SglQuoted:
			return p.Value
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				if l, ok := dp.(*syntax.Lit); ok {
					return l.Value
				}
			}
		}
	}
	return ""
}

// removeTrailingDupOut walks the AST and removes statement-level "2>&1"
// (duplicate stdout to stderr) redirects. Returns true if any were removed.
func removeTrailingDupOut(f *syntax.File) bool {
	removed := false

	walkStmts(f.Stmts, func(s *syntax.Stmt) {
		newRedirs := make([]*syntax.Redirect, 0, len(s.Redirs))
		for _, r := range s.Redirs {
			if isStderrDup(r) {
				removed = true
			} else {
				newRedirs = append(newRedirs, r)
			}
		}
		s.Redirs = newRedirs
	})

	return removed
}

// isStderrDup reports whether a Redirect represents "2>&1" (dup stderr to fd 1).
func isStderrDup(r *syntax.Redirect) bool {
	if r == nil || r.N == nil {
		return false
	}
	return r.Op == syntax.DplOut && r.N.Value == "2" && wordLitStr(r.Word) == "1"
}

// detectHeadTailPipe walks the AST and detects if any pipe chain ends with
// head or tail. Returns true when detected.
func detectHeadTailPipe(f *syntax.File) bool {
	for _, stmt := range f.Stmts {
		// Only detect head/tail at the end of pipe chains, not as standalone commands.
		if _, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
			if pipeEndsHeadTail(stmt.Cmd) {
				return true
			}
		}
	}
	return false
}

// pipeEndsHeadTail checks if a command node (or its rightmost component in
// a BinaryCmd pipe chain) ends with head or tail.
func pipeEndsHeadTail(c syntax.Command) bool {
	if c == nil {
		return false
	}

	switch cmd := c.(type) {
	case *syntax.BinaryCmd:
		// For pipes (|), check the rightmost Y command.
		// For &&/|| chains, recursively check both sides.
		switch cmd.Op {
		case syntax.Pipe, syntax.PipeAll:
			return pipeEndsHeadTail(cmd.Y.Cmd)
		case syntax.AndStmt, syntax.OrStmt:
			return pipeEndsHeadTail(cmd.X.Cmd) || pipeEndsHeadTail(cmd.Y.Cmd)
		default:
			return false
		}

	case *syntax.CallExpr:
		if len(cmd.Args) >= 1 && wordLitStr(cmd.Args[0]) == "head" {
			return true
		}
		if len(cmd.Args) >= 1 && wordLitStr(cmd.Args[0]) == "tail" {
			return true
		}
		return false

	case *syntax.Subshell, *syntax.Block:
		// Don't recurse into subshells for head/tail detection — these are
		// nested contexts where the outer pipeline doesn't directly involve them.
		return false

	default:
		return false
	}
}

// matchToolInterceptor checks the first command against interceptor rules.
// When the command is a pipeline (BinaryCmd), it walks the tree to find all
// CallExpr nodes and checks them in order. When there are semicolon-separated
// statements, it checks each one in sequence.
func matchToolInterceptor(f *syntax.File, compiled []*compiledRule) *InterceptedResult {
	if len(f.Stmts) == 0 {
		return nil
	}

	stmt := f.Stmts[0]
	callExpr, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(callExpr.Args) == 0 {
		// Not a simple command — walk the tree for pipelines/other structures.
		return matchTree(f, compiled)
	}

	cmdName := wordLitStr(callExpr.Args[0])
	hasRedirect := len(stmt.Redirs) > 0

	for _, rule := range compiled {
		if !ruleMatchName(rule.pattern, cmdName) {
			continue
		}

		// MatchAny skips argument checking entirely (rule matches for any args).
		if rule.matchAny {
			return &InterceptedResult{
				TargetTool: rule.targetTool,
				Message:    rule.message,
			}
		}

		// If the rule requires a redirect, check for one.
		if rule.hasRedirect && !hasRedirect {
			continue
		}

		// If the rule has an arg pattern: match only when args exist and the
		// space-joined arg list matches.
		if rule.argRegex != nil {
			// No arguments → no match (rule requires specific args).
			if len(callExpr.Args) < 2 {
				continue
			}
			if !argsMatchRegex(rule.argRegex, callExpr.Args[1:]) {
				continue
			}
		}

		return &InterceptedResult{
			TargetTool: rule.targetTool,
			Message:    rule.message,
		}
	}

	// First statement's command didn't match — if there are additional
	// top-level statements (e.g., "echo a; grep b"), check them too.
	if len(f.Stmts) > 1 {
		return matchTree(f, compiled)
	}

	return nil
}

// matchTree walks the AST tree to find CallExpr nodes and checks them against
// rules. For pipelines, it finds the first matching command in execution order.
func matchTree(f *syntax.File, compiled []*compiledRule) *InterceptedResult {
	// For each top-level statement (separated by ;), check it.
	for _, stmt := range f.Stmts {
		if match := findFirstMatch(stmt.Cmd, len(stmt.Redirs) > 0, compiled); match != nil {
			return match
		}
	}
	return nil
}

// findFirstMatch recursively walks a command tree and returns the first match.
// For pipelines (|), it follows Y (right side) to find the executing command,
// but for chains (&&/||) it follows X (left side) first.
func findFirstMatch(c syntax.Command, hasRedirect bool, compiled []*compiledRule) *InterceptedResult {
	if c == nil {
		return nil
	}

	// If it's a CallExpr, try to match it.
	if call, ok := c.(*syntax.CallExpr); ok {
		if len(call.Args) > 0 {
			cmdName := wordLitStr(call.Args[0])
			for _, rule := range compiled {
				if !ruleMatchName(rule.pattern, cmdName) {
					continue
				}
				if rule.matchAny {
					return &InterceptedResult{
						TargetTool: rule.targetTool,
						Message:    rule.message,
					}
				}
				if rule.argRegex != nil {
					if len(call.Args) < 2 {
						continue
					}
					if !argsMatchRegex(rule.argRegex, call.Args[1:]) {
						continue
					}
				}
				return &InterceptedResult{
					TargetTool: rule.targetTool,
					Message:    rule.message,
				}
			}
		}
		return nil
	}

	// For BinaryCmd, handle chains and pipes differently.
	if bc, ok := c.(*syntax.BinaryCmd); ok {
		switch bc.Op {
		case syntax.Pipe, syntax.PipeAll:
			return findFirstMatch(bc.X.Cmd, hasRedirect, compiled)

		case syntax.AndStmt, syntax.OrStmt:
			if match := findFirstMatch(bc.X.Cmd, hasRedirect, compiled); match != nil {
				return match
			}
			return findFirstMatch(bc.Y.Cmd, hasRedirect, compiled)

		default:
			return nil
		}
	}

	return nil
}

// ruleMatchName checks whether the pattern matches cmdName using simple
// matching when possible, falling back to regex compilation.
func ruleMatchName(pattern, cmdName string) bool {
	if pattern == "" || cmdName == "" {
		return false
	}

	// Try direct match first (most common case).
	if pattern == cmdName {
		return true
	}

	// If the pattern contains regex meta characters, compile and match.
	if strings.ContainsAny(pattern, "|()[]{}^$+*?") {
		return mustCompileRegex(pattern).MatchString(cmdName)
	}

	return false
}

// argMatchRegex checks if a Word argument matches a precompiled regex.
func argsMatchRegex(re *regexp.Regexp, words []*syntax.Word) bool {
	args := make([]string, 0, len(words))
	for _, w := range words {
		lit := wordLitStr(w)
		if lit != "" {
			args = append(args, lit)
		}
	}
	return len(args) > 0 && re.MatchString(strings.Join(args, " "))
}

// walkStmts visits every statement in the AST tree, including those nested
// inside BinaryCmd chains (&&/||), for recursive tree-walking operations.
func walkStmts(stmts []*syntax.Stmt, fn func(*syntax.Stmt)) {
	for _, s := range stmts {
		fn(s)
		if bc, ok := s.Cmd.(*syntax.BinaryCmd); ok {
			walkStmts([]*syntax.Stmt{bc.X}, fn)
			walkStmts([]*syntax.Stmt{bc.Y}, fn)
		}
	}
}

// wordLitStr extracts the literal text from a syntax.Word, returning "" for
// words containing variable expansions or command substitutions.
func wordLitStr(w *syntax.Word) string {
	if w == nil {
		return ""
	}
	return w.Lit()
}
