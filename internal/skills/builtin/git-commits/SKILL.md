---
name: git-commits
description: Use when the user asks to create a git commit or open a pull request — including staging changes, drafting commit messages, handling pre-commit hooks, and generating PR descriptions via `gh`.
---

# Git Commits and Pull Requests

## Creating Commits

When the user asks to create a git commit:

1. **Gather context** in a single message with three tool_use blocks (important for speed):
   - `git status` (untracked files)
   - `git diff` (staged/unstaged changes)
   - `git log` (recent commit message style)

2. **Stage relevant files**. Add untracked files to staging. Don't commit files already modified at conversation start unless they are relevant to the current change.

3. **Analyze staged changes** in `<commit_analysis>` tags:
   - List changed/added files and summarize the nature of the change (feature, enhancement, bug fix, refactoring, test, docs).
   - Brainstorm the purpose/motivation and assess project impact.
   - Check for sensitive information.
   - Don't use tools beyond the git context.
   - Draft a concise (1-2 sentences) message focusing on *why*, not *what*.
   - Use clear language and accurate verbs ("add" = new feature, "update" = enhancement, "fix" = bug fix).
   - Avoid generic messages; review the draft before committing.

4. **Create the commit** using a HEREDOC:
   ```sh
   git commit -m "$(cat <<'EOF'
   Commit message here.

   EOF
   )"
   ```
   If the project is configured with attribution trailers (e.g., "Generated with Crush", `Assisted-by:`, or `Co-Authored-By:`), include them in the commit message body per project conventions.

5. **Handle pre-commit hooks**: If a pre-commit hook fails, retry once. If it fails again, the hook is preventing the commit — don't force past it. If the hook succeeds but modifies files, amend the commit to include those changes.

6. **Verify** with `git status`.

### Commit Notes

- Use `git commit -am` when possible.
- Don't stage unrelated files.
- Never update config files as part of a feature commit.
- Don't push to remote unless explicitly asked.
- Use no `-i` flags and no empty commits.
- Return an empty response after committing — the user sees the output.
- When rebasing, always use `-m` or `GIT_EDITOR=true`.

## Creating Pull Requests

Use the `gh` command for all GitHub tasks. When the user asks to create a PR:

1. **Gather context** in a single message with multiple tool_use blocks (very important for speed):
   - `git status` (untracked files)
   - `git diff` (staged/unstaged changes)
   - Check if the branch tracks a remote and is up to date
   - `git log` and `git diff main...HEAD` (full commit history from main divergence)

2. **Create a new branch** if needed.

3. **Commit changes** if needed (follow the commit guidelines above).

4. **Push to remote** with the `-u` flag if needed.

5. **Analyze changes** in `<pr_analysis>` tags:
   - List commits since diverging from main.
   - Summarize the nature of the changes.
   - Brainstorm purpose/motivation and assess project impact.
   - Don't use tools beyond the git context.
   - Check for sensitive information.
   - Draft a concise (1-2 bullet points) PR summary focusing on *why*.
   - Ensure the summary reflects ALL changes since main divergence.
   - Use clear, concise language that accurately reflects the changes and purpose.
   - Avoid generic summaries; review the draft before creating the PR.

6. **Create the PR** with `gh pr create` using a HEREDOC:
   ```sh
   gh pr create --title "title" --body "$(cat <<'EOF'

   ## Summary

   <1-3 bullet points>

   ## Test plan

   [Checklist of TODOs...]

   EOF
   )"
   ```
   If the project is configured with attribution (e.g., "Generated with Crush"), include it in the PR body per project conventions.

### PR Notes

- Return an empty response — the user sees the `gh` output.
- Never update git config.
