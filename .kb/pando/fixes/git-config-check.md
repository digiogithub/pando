# The shell tool asks before git runs a program of the repository

Security fix of v1.31.1. Its advisory has the affected versions and the severity.

`git status`, `git diff` and the other git commands on the read-only list ran without a question, with the configuration
of the repository: a monitor, filter, hook or diff driver named there ran too.

`gitRepositoryRisk` in `internal/llm/tools/git_config_check.go` looks at the repository of the folder the shell is in
(it changes with `cd`) before such a command is approved. It asks, and says which setting is the reason, when:
- a local, worktree or included setting is not on the list of harmless ones, or a remote uses a `::` transport;
- there is a `post-index-change` hook, also through `core.hooksPath`;
- the folder is a bare repository that nobody named, a submodule has one of the above, or something cannot be read.
Git LFS passes only with its own default values. An "allow for this session" answer holds for that configuration only.
Looking starts no program of the repository. `git ls-remote` no longer passes with `--upload-pack` or `--exec`.

Of 200 repositories on a development machine, 28 asked at first; 24 were git-flow and glab settings, now on the list.
The other 4 had their own filters, credentials or network settings. The slowest check took 67 ms.

Not covered: an ACP client's own terminal, where the client decides, and a shell in a container, where only the working
folder is looked at. A change to the repository between the check and the command.
