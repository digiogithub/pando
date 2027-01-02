package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// "git status" and the other git commands that run without a question can run
// programs that the repository's own configuration names: a file system monitor,
// a filter, a hook, a diff driver. A clone does not bring that configuration,
// but an archive does, and so does a bare repository committed inside another.
// Here the command is approved only when every setting of the repository is
// known to be harmless. An unknown one, or any doubt, asks.

// harmlessGitKeys lists the settings that start nothing. Git gives section and
// name in lower case; what is between them is free text.
var harmlessGitKeys = regexp.MustCompile(`^(` + strings.Join([]string{
	`core\.(repositoryformatversion|filemode|bare|logallrefupdates|ignorecase|precomposeunicode|symlinks|autocrlf|eol|safecrlf|abbrev|quotepath|longpaths|protecthfs|protectntfs|untrackedcache|sparsecheckout|sparsecheckoutcone|commentchar|compression|fscache|preloadindex|bigfilethreshold|hookspath|worktree)`,
	`extensions\.(objectformat|compatobjectformat|worktreeconfig|refstorage|partialclone|preciousobjects|noop|relativeworktrees)`,
	`remote\.(?s:.+)\.(url|pushurl|fetch|push|tagopt|prune|prunetags|mirror|skipfetchall|skipdefaultupdate|promisor|partialclonefilter|followremotehead|gh-resolved|glab-resolved|glab-resolved-head)`,
	`remote\.pushdefault`,
	`branch\.(?s:.+)`,
	`submodule\.(?s:.+)\.(url|active|branch)`, `submodule\.active`,
	`user\.(name|email|signingkey|useconfigonly)`, `(commit|tag)\.gpgsign`,
	`include\.path`, `includeif\.(?s:.+)\.path`, // what they include is listed too
	`pull\.(rebase|ff)`, `push\.(default|autosetupremote|followtags)`, `fetch\.(prune|prunetags|parallel)`, `init\.defaultbranch`,
	`merge\.(ff|conflictstyle)`, `rebase\.(autostash|autosquash|updaterefs)`, `rerere\.(enabled|autoupdate)`,
	`gc\.auto`, `maintenance\.(auto|strategy)`, `index\.version`, `feature\.manyfiles`, `color\.(?s:.+)`, `alias\.(?s:.+)`, `gitflow\.(?s:.+)`,
	`lfs\.repositoryformatversion`, `lfs\.(?s:.+)\.(access|locksverify)`,
}, "|") + `)$`)

// gitLFSFilter is what "git lfs install --local" writes.
var gitLFSFilter = map[string][]string{
	"filter.lfs.clean":    {"git-lfs clean -- %f"},
	"filter.lfs.smudge":   {"git-lfs smudge -- %f", "git-lfs smudge --skip -- %f"},
	"filter.lfs.process":  {"git-lfs filter-process", "git-lfs filter-process --skip"},
	"filter.lfs.required": {"true"},
}

// harmlessGitSetting reports whether a setting of the repository cannot start
// a program in a command that only reads.
func harmlessGitSetting(key, value string) bool {
	if values, ok := gitLFSFilter[key]; ok {
		for _, v := range values {
			if value == v {
				return true
			}
		}
		return false
	}
	if key == "core.fsmonitor" {
		return value == "true" || value == "false" // git's own monitor; anything else is a program
	}
	if !harmlessGitKeys.MatchString(key) {
		return false
	}
	switch name := key[strings.LastIndex(key, ".")+1:]; {
	case strings.HasPrefix(key, "remote."), strings.HasPrefix(key, "branch."), key == "extensions.partialclone":
		if name == "url" || name == "pushurl" || name == "remote" || name == "pushremote" || name == "pushdefault" || name == "partialclone" {
			// "ext::sh -c ..." is a transport that runs a command.
			return !strings.Contains(value, "::") && !strings.HasPrefix(value, "-")
		}
	}
	return true
}

// isGitCommand reports whether a read-only command, possibly behind timeout,
// time or nice, runs git.
func isGitCommand(command string) bool {
	command = strings.TrimSpace(command)
	for range 5 {
		inner, wrapped := unwrapReadOnlyCommand(command)
		if !wrapped {
			break
		}
		command = inner
	}
	return strings.HasPrefix(strings.ToLower(command), "git")
}

// gitRepositoryRisk says why git should not run in dir without a question, or
// returns "". key changes with the configuration, so that an answer for this
// repository is not taken for another.
func gitRepositoryRisk(ctx context.Context, dir string) (reason, key string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hash := sha256.New()
	checked := 0
	reason = gitRisk(ctx, dir, func(s string) { hash.Write([]byte(s + "\x00")) }, &checked)
	if reason == "" {
		return "", ""
	}
	return reason, "git-config:" + hex.EncodeToString(hash.Sum(nil))
}

const maxCheckedRepositories = 50

func gitRisk(ctx context.Context, dir string, seen func(string), checked *int) string {
	if *checked++; *checked > maxCheckedRepositories {
		return "this repository has too many submodules to check"
	}
	seen(dir)
	// None of these starts a program of the repository. The setting makes git
	// refuse a bare repository that nobody named.
	run := func(args ...string) (string, string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "safe.bareRepository=explicit", "-c", "core.fsmonitor=false"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		return string(out), stderr.String(), err
	}

	out, stderr, err := run("rev-parse", "--is-bare-repository", "--is-inside-work-tree", "--git-path", "hooks")
	if err != nil {
		if strings.Contains(stderr, "not a git repository") {
			return "" // git has nothing to read here
		}
		return "git could not say which repository this is"
	}
	lines := strings.SplitN(strings.TrimRight(out, "\n"), "\n", 3)
	if len(lines) != 3 || lines[0] != "false" || lines[1] != "true" {
		return "this folder is inside a git repository without a working tree"
	}

	settings, _, err := run("config", "--list", "--includes", "--show-scope", "-z")
	if err != nil {
		return "the git configuration of this repository cannot be read"
	}
	risk := ""
	fields := strings.Split(settings, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		scope := fields[i]
		if scope == "system" || scope == "global" || scope == "command" {
			continue
		}
		seen(fields[i+1])
		name, value, hasValue := strings.Cut(fields[i+1], "\n")
		if !hasValue {
			value = "true"
		}
		if risk == "" && !harmlessGitSetting(name, value) {
			risk = "this repository sets " + quoteForPrompt(name)
		}
	}
	if risk != "" {
		return risk
	}

	hooks := lines[2]
	if !filepath.IsAbs(hooks) {
		hooks = filepath.Join(dir, hooks)
	}
	if _, err := os.Lstat(filepath.Join(hooks, "post-index-change")); !os.IsNotExist(err) {
		return "this repository has a post-index-change hook"
	}

	// git looks into the submodules, and each has its own configuration. Only
	// now, as this reads the index with the settings just checked.
	top, _, err := run("rev-parse", "--show-toplevel")
	if err != nil {
		return "git could not say which repository this is"
	}
	root := strings.TrimRight(top, "\n")
	index, _, err := run("-C", root, "ls-files", "--stage", "-z")
	if err != nil {
		return "the files of this repository cannot be listed"
	}
	for _, entry := range strings.Split(index, "\x00") {
		if !strings.HasPrefix(entry, "160000 ") {
			continue
		}
		_, path, _ := strings.Cut(entry, "\t")
		sub := filepath.Join(root, filepath.FromSlash(path))
		if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
			continue // not checked out
		}
		if risk := gitRisk(ctx, sub, seen, checked); risk != "" {
			return risk + " (in the submodule " + quoteForPrompt(path) + ")"
		}
	}
	return ""
}

// quoteForPrompt keeps text of the repository from passing for text of Pando.
func quoteForPrompt(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r > 0x7e {
			return '?'
		}
		return r
	}, s)
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return "\"" + s + "\""
}
