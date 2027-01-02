# The file tree runs git without the project's programs

**Not public.** Keep local until the fix and its advisory are published together.

The terminal file tree runs `git status`, `check-ignore` and `ls-files` when a project opens. A folder that came with its
own `.git` (an archive, not a clone) can name programs there: `core.fsmonitor`, a filter, the `post-index-change` hook and
the transport of a partial clone. Plain git 2.56.1 ran each of them.

`gitCommand` in `internal/tui/components/filetree/git.go` turns them off through the environment, and looks at no submodule
content. Filters of the user's own config (Git LFS) keep working; a filter defined in the repository does not, so its
files can show as modified in the tree.

Tests: `git_test.go` for the first three, and check that plain git does run each one. The partial clone was tried by hand.

Open: the shell tool approves `git status`, `git diff` and others without asking, and those run with the project's config.
