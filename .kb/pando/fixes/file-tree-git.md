# The file tree runs git without the project's programs

Security fix of v1.31.1. Its advisory has the affected versions and the severity.

The terminal file tree runs `git status`, `check-ignore` and `ls-files` when a project opens. A folder that came with its
own `.git` (an archive, not a clone) can name programs there: `core.fsmonitor`, a filter, the `post-index-change` hook and
the transport of a partial clone. Plain git 2.56.1 ran each of them.

`gitCommand` in `internal/tui/components/filetree/git.go` turns them off through the environment, and looks at no submodule
content. Filters of the user's own config (Git LFS) keep working; a filter defined in the repository does not, so its
files can show as modified in the tree.

Tests: `git_test.go` for the first three, and check that plain git does run each one. The partial clone was tried by hand.

The shell tool has its own check, see `git-config-check.md`.
