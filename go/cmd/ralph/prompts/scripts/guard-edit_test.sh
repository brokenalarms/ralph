#!/usr/bin/env bash
# Verify guard-edit.sh blocks task-session edits into the main checkout and
# allows edits in worktrees, outside the project, and on malformed payloads.
set -uo pipefail

guard="$(cd "$(dirname "$0")" && pwd)/guard-edit.sh"
project="/Users/dev/project"

failures=0
fail() { echo "FAIL: $1"; failures=$((failures + 1)); }

# expect <want-exit-code> <description> <payload> [project-dir]
expect() {
  local want=$1 desc=$2 payload=$3 dir=${4:-$project}
  local stderr code
  stderr=$(printf '%s' "$payload" | sh "$guard" "$dir" 2>&1 >/dev/null)
  code=$?
  [[ $code -eq $want ]] || fail "$desc: exit $code, want $want"
  if [[ $want -eq 2 ]]; then
    [[ $stderr == *"refusing to edit"* ]] || fail "$desc: refusal missing from stderr: $stderr"
  else
    [[ -z $stderr ]] || fail "$desc: unexpected stderr: $stderr"
  fi
}

edit() { printf '{"cwd":"/tmp","tool_name":"Edit","tool_input":{"file_path":"%s"}}' "$1"; }

expect 2 "main-checkout path blocked" "$(edit "$project/src/main.go")"
expect 2 "project root itself blocked" "$(edit "$project")"
expect 0 ".ralph/worktrees path allowed" "$(edit "$project/.ralph/worktrees/ralph-task-20260710-01/src/main.go")"
expect 0 ".claude/worktrees path allowed" "$(edit "$project/.claude/worktrees/some-theme/src/main.go")"
expect 0 "path outside project allowed" "$(edit "/Users/dev/other/file.go")"
expect 0 "sibling-prefix path not inside project" "$(edit "/Users/dev/projectile/file.go")"
expect 2 "dotdot escaping a worktree into the main checkout blocked" "$(edit "$project/.ralph/worktrees/../../src/main.go")"
expect 2 "relative path resolved against cwd blocked" "{\"cwd\":\"$project\",\"tool_input\":{\"file_path\":\"src/main.go\"}}"
expect 0 "relative path resolved against worktree cwd allowed" "{\"cwd\":\"$project/.ralph/worktrees/w1\",\"tool_input\":{\"file_path\":\"src/main.go\"}}"
expect 2 "notebook_path blocked" "{\"tool_input\":{\"notebook_path\":\"$project/analysis.ipynb\"}}"
expect 0 "payload without a path allowed" '{"tool_input":{}}'
expect 0 "malformed payload fails open" 'not json'

# A relative path with no cwd in the payload resolves against the hook's own
# working directory.
tmp=$(mktemp -d)
code=$(cd "$tmp"; printf '{"tool_input":{"file_path":"a.go"}}' | sh "$guard" "$tmp" 2>/dev/null; echo $?)
rm -rf "$tmp"
[[ $code -eq 2 ]] || fail "relative path without cwd resolved against PWD: exit $code, want 2"

if [[ $failures -gt 0 ]]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "PASS"
