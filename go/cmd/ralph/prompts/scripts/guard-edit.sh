#!/bin/sh
# PreToolUse hook (Edit|Write|NotebookEdit) installed into a ralph task
# session's worktree. Usage: guard-edit.sh <project-dir>, with the hook JSON
# payload on stdin.
#
# Blocks the tool call (exit 2 — Claude Code's "deny and show stderr to the
# model" code) when the target path is inside <project-dir> but outside
# <project-dir>/.ralph/worktrees and <project-dir>/.claude/worktrees, i.e. the
# protected main checkout. A malformed payload fails open (exit 0) so a hook
# glitch never wedges legitimate editing.
set -u

project_dir=$1

resolved=$(jq -r --arg project "$project_dir" --arg pwd "$PWD" '
  def norm:
    split("/")
    | reduce .[] as $c ([];
        if $c == "" or $c == "." then .
        elif $c == ".." then (if length > 0 then .[:-1] else . end)
        else . + [$c] end)
    | "/" + join("/");
  def within($parent): $parent == "/" or . == $parent or startswith($parent + "/");

  (.tool_input.file_path // "") as $file
  | (if $file == "" then (.tool_input.notebook_path // "") else $file end) as $target
  | ((.cwd // "") | if . == "" then $pwd else . end) as $cwd
  | ($project | norm) as $root
  | if $target == "" then empty
    else
      (if ($target | startswith("/")) then $target else $cwd + "/" + $target end | norm)
      | select(within($root)
          and (within($root + "/.ralph/worktrees") | not)
          and (within($root + "/.claude/worktrees") | not))
    end
' 2>/dev/null) || exit 0

[ -z "$resolved" ] && exit 0

printf '%s\n' "ralph: refusing to edit $resolved — it is inside the main project checkout $project_dir. ralph task sessions must only edit files inside their assigned worktree (under .ralph/worktrees/ or .claude/worktrees/). Use the worktree path, not an absolute path into the main checkout." >&2
exit 2
