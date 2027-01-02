package tools

import (
	"context"
	"fmt"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools/shell"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/mesnada/acp"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/runtime"
	"github.com/digiogithub/pando/internal/safety"
	"github.com/digiogithub/pando/internal/sandbox"
	"github.com/digiogithub/pando/internal/savings"
)

// getRuntimeResolver extracts a RuntimeResolver from the context if one was
// injected (Phase 2+). Returns nil when running on the default host path.
func getRuntimeResolver(ctx context.Context) runtime.RuntimeResolver {
	if v := ctx.Value(RuntimeResolverContextKey); v != nil {
		if r, ok := v.(runtime.RuntimeResolver); ok {
			return r
		}
	}
	return runtime.NewResolver()
}

type BashParams struct {
	Command   string `json:"command"`
	Timeout   int    `json:"timeout"`
	HeadLimit int    `json:"head_limit"` // Max output lines to return (0 = no limit)
	TailLines int    `json:"tail_lines"` // Only return last N lines (0 = no limit)
	// SandboxPermissions is SandboxPermissionsDefault (or empty) or
	// SandboxPermissionsEscalated to ask the user to run this one command
	// outside the host sandbox. A no-op when the sandbox is not active.
	SandboxPermissions string `json:"sandbox_permissions,omitempty"`
	// Justification explains an escalation; required with
	// SandboxPermissionsEscalated while the sandbox is active.
	Justification string `json:"justification,omitempty"`
}

// Values of BashParams.SandboxPermissions.
const (
	SandboxPermissionsDefault   = "use_default"
	SandboxPermissionsEscalated = "require_escalated"
)

type BashPermissionsParams struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
	// Justification is the agent's reason for an escalation request.
	Justification string `json:"justification,omitempty"`
	// Unsandboxed is true for an escalation request: the command would run
	// outside the host sandbox.
	Unsandboxed bool `json:"unsandboxed,omitempty"`
}

type BashResponseMetadata struct {
	StartTime  int64 `json:"start_time"`
	EndTime    int64 `json:"end_time"`
	TotalLines int   `json:"total_lines"`
	Truncated  bool  `json:"truncated"`
	// OutputFilter is the name of the RTK-style filter or native parser that
	// compressed the command output, empty when no compression was applied.
	OutputFilter string `json:"output_filter,omitempty"`
	// OutputFilterCharsBefore / OutputFilterCharsAfter record the byte sizes
	// before and after compression so the UI can show the token/char savings.
	OutputFilterCharsBefore int `json:"output_filter_chars_before,omitempty"`
	OutputFilterCharsAfter  int `json:"output_filter_chars_after,omitempty"`
	// SandboxBackend is the host sandbox backend that confined the shell
	// (e.g. "landlock+seccomp", "seatbelt"); empty when the command did not
	// run in the host shell or the sandbox policy is off.
	SandboxBackend string `json:"sandbox_backend,omitempty"`
	// SandboxMode is the sandbox mode of the shell's policy
	// (workspace-write, read-only, strict); empty when off or not applicable.
	SandboxMode string `json:"sandbox_mode,omitempty"`
	// ApprovedBySandbox is true when the permission prompt was skipped
	// because the command ran confined by an enforced sandbox.
	ApprovedBySandbox bool `json:"approved_by_sandbox,omitempty"`
	// SandboxDenied is true when the command failed and its output looks like
	// the sandbox blocked it (see sandbox.Classify); the tool output then
	// carries a "[sandbox]" hint for the model.
	SandboxDenied bool `json:"sandbox_denied,omitempty"`
	// SandboxDenialKind is "fs" or "net" when SandboxDenied.
	SandboxDenialKind string `json:"sandbox_denial_kind,omitempty"`
	// SandboxDenialPath is the blocked path, when one was identified.
	SandboxDenialPath string `json:"sandbox_denial_path,omitempty"`
	// Unsandboxed is true when the user approved an escalation and the
	// command ran once outside the sandbox.
	Unsandboxed bool `json:"unsandboxed,omitempty"`
}
type bashTool struct {
	// permissions asks the user. Nil denies every command that needs a
	// permission instead of panicking.
	permissions permission.Service
}

const (
	BashToolName = "bash"

	DefaultTimeout  = 1 * 60 * 1000  // 1 minutes in milliseconds
	MaxTimeout      = 10 * 60 * 1000 // 10 minutes in milliseconds
	MaxOutputLength = 30000
)

var defaultBannedCommands = []string{
	"alias", "curl", "curlie", "wget", "axel", "aria2c",
	"nc", "telnet", "lynx", "w3m", "links", "httpie", "xh",
	"http-prompt", "chrome", "firefox", "safari",
}

// effectiveBannedCommands returns the banned commands list, taking into account
// the user configuration: BannedCommands replaces the default list entirely if set,
// and AllowedCommands removes specific entries from the default list.
func effectiveBannedCommands() []string {
	cfg := config.Get()
	if cfg == nil {
		return defaultBannedCommands
	}

	// If the user explicitly set a custom banned list, use it as-is.
	if len(cfg.Bash.BannedCommands) > 0 {
		return cfg.Bash.BannedCommands
	}

	// Otherwise start from the default list and remove anything the user allowed.
	if len(cfg.Bash.AllowedCommands) == 0 {
		return defaultBannedCommands
	}

	allowed := make(map[string]struct{}, len(cfg.Bash.AllowedCommands))
	for _, cmd := range cfg.Bash.AllowedCommands {
		allowed[strings.ToLower(cmd)] = struct{}{}
	}

	result := make([]string, 0, len(defaultBannedCommands))
	for _, cmd := range defaultBannedCommands {
		if _, ok := allowed[strings.ToLower(cmd)]; !ok {
			result = append(result, cmd)
		}
	}
	return result
}

// bannedCommands is kept for backward compatibility with bashDescription.
var bannedCommands = defaultBannedCommands

// safeReadOnlyCommands are command prefixes that run without a permission
// prompt when the whole command is one simple command (see isSimpleCommand),
// writes no file through a redirection and passes safeReadOnlyArgs.
//
// Command wrappers (timeout, env, nice, nohup, xargs, sudo, command, exec,
// time, stdbuf, ionice, watch) are never on this list: they run another
// command. timeout, time and nice are unwrapped by unwrapReadOnlyCommand and
// the wrapped command is judged instead; the others always ask.
var safeReadOnlyCommands = []string{
	"ls", "echo", "pwd", "date", "cal", "uptime", "whoami", "id", "groups", "printenv", "which", "type", "whereis",
	"whatis", "uname", "hostname", "df", "du", "free", "top", "ps",

	"git status", "git log", "git diff", "git show", "git branch", "git tag", "git remote", "git ls-files", "git ls-remote",
	"git rev-parse", "git config --get", "git config --list", "git describe", "git blame", "git grep", "git shortlog",

	// Go: only subcommands that read. go test, go build, go run, go install,
	// go generate, go tool, go clean, go fmt, go get and go mod
	// download/tidy/vendor/edit/init are not listed: they run repo code
	// (tests, //go:generate lines, cgo-built test binaries), write files
	// (binaries, go.mod/go.sum, vendor/, caches) or fetch from the network on
	// the repository's say-so, so they ask.
	//
	// go vet stays: it type-checks the packages and runs the analyzers that
	// ship with the toolchain, and never runs the package's own code, tests
	// or //go:generate lines. Its only external steps are cgo preprocessing,
	// whose #cgo flags the go command restricts to an allowlist, and the
	// tools named by -vettool / -toolexec / -exec, which safeReadOnlyArgs
	// refuses. gofmt is listed only with -l or -d (see safeReadOnlyArgs):
	// plain gofmt prints, and gofmt -w rewrites files.
	"go version", "go help", "go list", "go env", "go doc", "go vet",
	"go mod graph", "go mod why", "go mod verify",
	"gofmt",
}

// isReadOnlyCommand reports whether command runs without a permission prompt:
// one simple command, with no output redirection to a file other than
// /dev/null, that starts with an entry of safeReadOnlyCommands (possibly
// behind timeout, time or nice) and has no argument that makes it write.
func isReadOnlyCommand(command string) bool {
	simple, writes := scanSimpleCommand(command)
	if !simple || writes {
		return false
	}
	return isReadOnlyWords(strings.TrimSpace(command), 0)
}

func isReadOnlyWords(command string, depth int) bool {
	if depth > 4 || command == "" {
		return false
	}
	if inner, wrapped := unwrapReadOnlyCommand(command); wrapped {
		return isReadOnlyWords(inner, depth+1)
	}
	lower := strings.ToLower(command)
	if lower == "env" {
		return true // prints the environment; "env CMD" runs CMD and asks
	}
	for _, safe := range safeReadOnlyCommands {
		safe = strings.ToLower(safe)
		if !strings.HasPrefix(lower, safe) {
			continue
		}
		if len(lower) == len(safe) || lower[len(safe)] == ' ' || lower[len(safe)] == '\t' {
			return safeReadOnlyArgs(safe, strings.Fields(command[len(safe):]))
		}
	}
	return false
}

// nextShellWord splits off the first whitespace-separated word of s. ok is
// false when the word carries quoting or expansions, which a plain split
// cannot read with certainty.
func nextShellWord(s string) (word, rest string, ok bool) {
	s = strings.TrimLeft(s, " \t")
	i := strings.IndexAny(s, " \t")
	if i < 0 {
		word, rest = s, ""
	} else {
		word, rest = s[:i], strings.TrimLeft(s[i:], " \t")
	}
	return word, rest, !strings.ContainsAny(word, "'\"\\$`")
}

// unwrapReadOnlyCommand strips a leading timeout, time or nice (with their
// own options) and returns the wrapped command. wrapped is false when command
// does not start with one of them. An option it cannot read returns an empty
// inner command, which is never read-only.
func unwrapReadOnlyCommand(command string) (inner string, wrapped bool) {
	word, rest, ok := nextShellWord(command)
	if !ok {
		return "", false
	}
	switch strings.ToLower(word) {
	case "time":
		for {
			w, r, ok := nextShellWord(rest)
			if !ok {
				return "", true
			}
			if w != "-p" {
				return rest, true
			}
			rest = r
		}
	case "nice":
		for {
			w, r, ok := nextShellWord(rest)
			if !ok {
				return "", true
			}
			switch {
			case w == "-n" || w == "--adjustment":
				if _, r2, ok := nextShellWord(r); ok {
					rest = r2
					continue
				}
				return "", true
			case strings.HasPrefix(w, "-n") || strings.HasPrefix(w, "--adjustment=") || isSignedNumber(w):
				rest = r
				continue
			case strings.HasPrefix(w, "-"):
				return "", true
			}
			return rest, true
		}
	case "timeout":
		for {
			w, r, ok := nextShellWord(rest)
			if !ok {
				return "", true
			}
			switch {
			case w == "--preserve-status" || w == "--foreground" || w == "-v" || w == "--verbose" ||
				strings.HasPrefix(w, "--signal=") || strings.HasPrefix(w, "--kill-after=") ||
				(len(w) > 2 && (strings.HasPrefix(w, "-s") || strings.HasPrefix(w, "-k"))):
				rest = r
				continue
			case w == "-s" || w == "-k" || w == "--signal" || w == "--kill-after":
				if _, r2, ok := nextShellWord(r); ok {
					rest = r2
					continue
				}
				return "", true
			case strings.HasPrefix(w, "-") || w == "":
				return "", true
			}
			return r, true // w is the duration
		}
	}
	return "", false
}

func isSignedNumber(s string) bool {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "-"), "+")
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// shellUnquote removes quotes and backslashes from a word, the way the shell
// would before the command sees it, so a quoted flag is still recognised.
func shellUnquote(word string) string {
	return strings.NewReplacer(`"`, "", `'`, "", `\`, "").Replace(word)
}

// flagName returns the name of a long or single-dash flag without dashes and
// without an "=value" part, or "" for a positional argument.
func flagName(arg string) string {
	if !strings.HasPrefix(arg, "-") || arg == "-" || arg == "--" {
		return ""
	}
	name := strings.TrimLeft(arg, "-")
	if i := strings.IndexByte(name, '='); i >= 0 {
		name = name[:i]
	}
	return name
}

// shortCluster reports whether arg is a cluster of short flags ("-dr")
// containing one of letters.
func shortCluster(arg, letters string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.ContainsAny(arg[1:], letters)
}

// safeReadOnlyArgs rejects the arguments that turn a listed read-only command
// into one that writes, deletes or runs other programs.
func safeReadOnlyArgs(safe string, rawArgs []string) bool {
	args := make([]string, len(rawArgs))
	positional := 0
	for i, a := range rawArgs {
		args[i] = shellUnquote(a)
		if flagName(args[i]) == "" {
			positional++
		}
	}
	has := func(names ...string) bool {
		for _, a := range args {
			n := flagName(a)
			for _, want := range names {
				if a == want || (n != "" && n == strings.TrimLeft(want, "-") && strings.HasPrefix(want, "--")) {
					return true
				}
			}
		}
		return false
	}
	anyCluster := func(letters string) bool {
		for _, a := range args {
			if shortCluster(a, letters) {
				return true
			}
		}
		return false
	}
	listing := func() bool {
		return anyCluster("l") || has("--list", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at")
	}
	switch safe {
	case "git branch":
		if anyCluster("dDmMcCfut") || has("--delete", "--move", "--copy", "--force", "--set-upstream-to", "--unset-upstream", "--edit-description", "--track", "--no-track", "--create-reflog", "--set-upstream") {
			return false
		}
		return positional == 0 || listing()
	case "git tag":
		if anyCluster("dasufmFe") || has("--delete", "--annotate", "--sign", "--local-user", "--force", "--message", "--file", "--edit", "--create-reflog") {
			return false
		}
		return positional == 0 || listing()
	case "git remote":
		for _, a := range args {
			if n := flagName(a); n != "" {
				if n != "v" && n != "verbose" {
					return false
				}
				continue
			}
			return a == "show" || a == "get-url"
		}
		return true
	case "git diff", "git log", "git show", "git shortlog", "git blame":
		return !has("--output")
	case "git ls-remote":
		// --upload-pack and --exec name a program to run.
		for _, a := range args {
			switch flagName(a) {
			case "", "h", "t", "q", "heads", "branches", "tags", "refs", "quiet", "symref", "get-url", "sort", "exit-code":
			default:
				return false
			}
		}
		return true
	case "git grep":
		return !has("--open-files-in-pager") && !anyCluster("O")
	case "git config --get", "git config --list":
		return !has("--add", "--unset", "--unset-all", "--replace-all", "--rename-section", "--remove-section", "--edit", "-e")
	case "go vet", "go list":
		for _, a := range args {
			switch flagName(a) {
			case "o", "exec", "toolexec", "vettool", "coverprofile", "cpuprofile", "memprofile", "blockprofile",
				"mutexprofile", "trace", "outputdir", "overlay", "modfile":
				return false
			}
		}
		return true
	case "go env":
		return !has("-w", "-u")
	case "gofmt":
		// Read-only only when it lists (-l) or diffs (-d). Every flag must be a
		// cluster of the output-only letters l, d, e, s, x: -w rewrites files,
		// -cpuprofile writes one, and -r takes a value this check does not read.
		listsOrDiffs := false
		for _, a := range args {
			if flagName(a) == "" {
				continue
			}
			letters := strings.TrimPrefix(a, "-")
			if strings.HasPrefix(letters, "-") || strings.Trim(letters, "ldesx") != "" {
				return false
			}
			listsOrDiffs = listsOrDiffs || strings.ContainsAny(letters, "ld")
		}
		return listsOrDiffs
	case "date":
		return !anyCluster("s") && !has("--set")
	case "hostname":
		return positional == 0 && !anyCluster("bF") && !has("--file", "--boot")
	}
	return true
}

// isSimpleCommand reports whether command is a single shell command: no
// separators, pipes, background jobs, subshells or command substitutions
// outside quotes. Redirections are allowed.
func isSimpleCommand(command string) bool {
	simple, _ := scanSimpleCommand(command)
	return simple
}

// scanSimpleCommand reports whether command is a single shell command (see
// isSimpleCommand) and whether one of its redirections writes a file: any
// unquoted '>' whose target is not /dev/null or a file descriptor (2>&1).
// The scan is conservative: anything it cannot read with certainty
// (unbalanced quotes, escapes inside single quotes, which $'...' gives a
// meaning) counts as not simple.
func scanSimpleCommand(command string) (simple, writes bool) {
	command = strings.TrimSpace(command)
	at := func(i int) byte {
		if i < 0 || i >= len(command) {
			return 0
		}
		return command[i]
	}
	var quote byte
	redirect := -1 // index of the last unquoted, unescaped '>' or '<'
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote == '\'' {
			if c == '\\' {
				return false, writes
			}
			if c == '\'' {
				quote = 0
			}
			continue
		}
		// Active both unquoted and inside double quotes.
		switch c {
		case '\\':
			if i+1 == len(command) {
				return false, writes
			}
			i++
			continue
		case '`':
			return false, writes
		case '$':
			if next := at(i + 1); next == '(' {
				return false, writes
			} else if next == '{' && strings.IndexByte(" \t\n|", at(i+2)) >= 0 {
				return false, writes // ${ cmd; } and ${| cmd; }
			}
			continue
		case '"':
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
			continue
		}
		if quote == '"' {
			continue
		}
		switch c {
		case '\'':
			quote = '\''
		case ';', '|', '\n', '\r', '(', ')':
			// '|' right after '>' is the ">|" clobber redirection.
			if c == '|' && redirect >= 0 && redirect == i-1 && command[redirect] == '>' {
				continue
			}
			return false, writes
		case '&':
			// Only as part of a redirection such as 2>&1 or <&3. "&>file" is
			// left out: a POSIX sh reads it as a background job.
			if redirect < 0 || redirect != i-1 {
				return false, writes
			}
		case '>':
			if redirect != i-1 || command[redirect] != '>' { // the first '>' of ">>" judges the target
				if redirectWritesFile(command, i) {
					writes = true
				}
			}
			redirect = i
		case '<':
			redirect = i
		}
	}
	return quote == 0, writes
}

// redirectWritesFile reports whether the output redirection whose '>' is at
// command[i] writes a file: anything but /dev/null or a descriptor
// duplication (>&2, >&-).
func redirectWritesFile(command string, i int) bool {
	j := i + 1
	if j < len(command) && (command[j] == '>' || command[j] == '|') {
		j++
	}
	if j < len(command) && command[j] == '&' {
		j++
		k := j
		for k < len(command) && (command[k] >= '0' && command[k] <= '9' || command[k] == '-') {
			k++
		}
		return k == j || (k < len(command) && strings.IndexByte(" \t", command[k]) < 0)
	}
	for j < len(command) && (command[j] == ' ' || command[j] == '\t') {
		j++
	}
	k := j
	for k < len(command) && strings.IndexByte(" \t;|&<>()", command[k]) < 0 {
		k++
	}
	return command[j:k] != "/dev/null"
}

// commandSegments splits command at the points where a new command can
// start: unquoted ; & | newline ( ), and command substitutions ($( and `)
// outside single quotes. It is a best-effort split for the banned-command
// check, not a shell parser.
func commandSegments(command string) []string {
	var segs []string
	var quote byte
	start := 0
	cut := func(i, skip int) {
		segs = append(segs, command[start:i])
		start = i + skip
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		switch {
		case c == '\\':
			i++
			continue
		case c == '`':
			cut(i, 1)
			continue
		case c == '$' && i+1 < len(command) && command[i+1] == '(':
			cut(i, 2)
			i++
			continue
		case c == '"':
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
			continue
		}
		if quote == '"' {
			continue
		}
		switch c {
		case '\'':
			quote = '\''
		case ';', '&', '|', '\n', '\r', '(', ')', '{', '}':
			cut(i, 1)
		}
	}
	return append(segs, command[start:])
}

// wrapperArgFlags lists, per command wrapper, the short options that take a
// separate argument, so the wrapped command can be found after them.
var wrapperArgFlags = map[string]string{
	"env": "uCS", "nohup": "", "command": "", "exec": "a", "sudo": "ugpChUrtD",
	"xargs": "InLPsdEa", "stdbuf": "ioe", "ionice": "cnp", "watch": "nd", "doas": "uC",
	"builtin": "", "chroot": "",
}

// commandWord returns the program a command segment runs, looking through
// variable assignments (FOO=1 cmd) and command wrappers (timeout, time, nice,
// env, sudo, xargs, nohup, ...), unquoted and reduced to its base name.
func commandWord(segment string) string {
	rest := strings.TrimSpace(segment)
	for depth := 0; depth < 8 && rest != ""; depth++ {
		if inner, wrapped := unwrapReadOnlyCommand(rest); wrapped {
			if inner == "" {
				// Options unwrapReadOnlyCommand cannot read: fall back to
				// skipping the wrapper word and its flags.
				_, r, _ := nextShellWord(rest)
				inner = skipFlags(r, "")
			}
			rest = inner
			continue
		}
		word, r, _ := nextShellWord(rest)
		plain := shellUnquote(word)
		if i := strings.IndexByte(plain, '='); i > 0 && !strings.HasPrefix(plain, "-") {
			rest = r // FOO=1 cmd
			continue
		}
		base := strings.ToLower(path.Base(plain))
		if argFlags, ok := wrapperArgFlags[base]; ok {
			rest = skipFlags(r, argFlags)
			continue
		}
		return base
	}
	return ""
}

// skipFlags drops leading options (and the argument of a short option listed
// in argFlags) and variable assignments from s.
func skipFlags(s, argFlags string) string {
	for {
		w, r, _ := nextShellWord(s)
		w = shellUnquote(w)
		switch {
		case w == "--":
			return r
		case strings.HasPrefix(w, "-") && len(w) > 1:
			if len(w) == 2 && strings.IndexByte(argFlags, w[1]) >= 0 {
				_, r, _ = nextShellWord(r)
			}
			s = r
		case strings.IndexByte(w, '=') > 0:
			s = r
		default:
			return s
		}
	}
}

// bannedCommandIn returns the first banned program that command runs in any
// of its segments, also behind wrappers and assignments, or "".
func bannedCommandIn(command string, banned []string) string {
	for _, seg := range commandSegments(command) {
		word := commandWord(seg)
		if word == "" {
			continue
		}
		for _, b := range banned {
			if strings.EqualFold(word, b) {
				return word
			}
		}
	}
	return ""
}

func bashDescription() string {
	bannedCommandsStr := strings.Join(effectiveBannedCommands(), ", ")
	return fmt.Sprintf(`Executes a bash command in a persistent shell session with an optional timeout.

Some commands are limited or banned to limit prompt-injection risk; a disallowed command returns an error explaining the restriction, which you should relay to the user. Banned commands: %s.
%s
Output longer than %d characters is truncated before it is returned.

Parameters and behavior:
- command is required. timeout is optional, in milliseconds: the default is 1 minute and the maximum is 600000 (10 minutes).
- head_limit returns only the first N lines of output and tail_lines only the last N (useful for logs).
- Output over 300 lines or 15000 characters is cached in session memory: the response header carries a cache_id, and the rest is read with the cache_read tool.
- All commands share one shell session: environment variables, virtual environments and the working directory persist between calls. Prefer absolute paths over cd (use cd when the user asks for it), for example "pytest /foo/bar/tests" rather than "cd /foo/bar && pytest tests".
- Chain commands with ';' or '&&'; newlines are only safe inside quoted strings.
- Use the dedicated grep, glob, view and ls tools for searching and reading files; reserve bash for work that needs a shell. This keeps results structured and permission checks narrow.
- Interactive commands are not supported, so avoid flags that wait for input (such as git rebase -i or git add -i).

# Committing changes with git

Create a commit only when the user asks. Check git status, git diff and git log in parallel first, so the message follows the repository's style and only files relevant to the change are staged; leave unrelated modified or untracked files out, and do not commit likely secrets. Write a concise message (1-2 sentences) that explains why the change was made, not just what changed, and is specific rather than generic. Do not create an empty commit. Do not update git config and do not push unless the user asks.

Pass the message through a HEREDOC so formatting is preserved, ending with the attribution trailer:
git commit -m "$(cat <<'EOF'
Commit message here.

🤖 Generated with pando
Co-Authored-By: pando <noreply@github.com/digiogithub/pando>
EOF
)"

If a pre-commit hook rejects the commit or changes files, fix the cause or include the hook's changes with one retry (amend only a commit you just created). Run git status afterwards to confirm the commit succeeded.

# Creating pull requests
Use the gh command via this tool for all GitHub work (issues, pull requests, checks, releases), including when given a GitHub URL.

When the user asks for a pull request: check git status, git diff, whether the branch tracks an up-to-date remote, and the full history since it diverged from main (git log and git diff main...HEAD), in parallel. Create a branch, commit and push with -u as needed. Write a summary of 1-3 bullet points covering all commits in the PR (not only the latest), focused on why, and a test plan checklist. Create it with gh pr create, passing the body through a HEREDOC:
gh pr create --title "the pr title" --body "$(cat <<'EOF'
## Summary
<1-3 bullet points>

## Test plan
[Checklist of TODOs for testing the pull request...]

🤖 Generated with pando
EOF
)"

Do not update git config.`, bannedCommandsStr, bashSandboxDescription(), MaxOutputLength)
}

// usesHostShell reports whether bash commands run in the persistent host
// shell, the only execution path the host sandbox confines. Docker and Podman
// isolate commands themselves, and "auto"/"embedded" may resolve to them, so
// they are not considered sandboxed here (the embedded runtime wraps its own
// commands through sandbox.WrapCmd, but without the auto-approval shortcut).
func usesHostShell(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	rt := strings.TrimSpace(strings.ToLower(cfg.Container.Runtime))
	return rt == "" || rt == string(runtime.RuntimeHost)
}

// bashSandboxDescription is the Security Check bullet describing the host
// sandbox; empty unless commands really run confined (host shell and an
// enforced backend). In ACP mode commands run in the client's terminal and
// the client's own rules apply.
func bashSandboxDescription() string {
	if !usesHostShell(config.Get()) || !sandbox.Active() {
		return ""
	}
	p := sandbox.Current()
	var limits string
	switch p.Mode {
	case sandbox.ModeReadOnly:
		limits = "writes are limited to temp dirs"
	case sandbox.ModeStrict:
		limits = "writes are limited to the workspace and temp dirs, and reads to the workspace and system/toolchain dirs"
	default:
		limits = "writes are limited to the workspace, temp dirs and package caches"
	}
	desc := fmt.Sprintf(" - Commands run inside Pando's sandbox (mode %s): %s; Pando's config/data and git hooks/config stay read-only; credential environment variables (API keys, tokens) are removed", p.Mode, limits)
	if p.RestrictsNetwork() {
		desc += "; network access is blocked"
	}
	return desc + ". A \"Permission denied\", \"Operation not permitted\" or \"Read-only file system\" error outside those limits comes from the sandbox (the output then ends with a [sandbox] note): do not look for workarounds. Prefer a path inside the workspace or a temp dir; if access outside the sandbox is truly required, call bash again with sandbox_permissions: \"require_escalated\" and a one-line justification. The User must approve that, and the command then runs once outside the sandbox, in the current directory but without the persistent shell's state (exports, functions).\n"
}

func NewBashTool(permission permission.Service) BaseTool {
	return &bashTool{
		permissions: permission,
	}
}

func (b *bashTool) Info() ToolInfo {
	return ToolInfo{
		Name:        BashToolName,
		Description: bashDescription(),
		Parameters: map[string]any{
			"command": map[string]any{
				"type":        "string",
				"description": "The command to execute",
			},
			"timeout": map[string]any{
				"type":        "number",
				"description": "Optional timeout in milliseconds (max 600000)",
			},
			"head_limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of output lines to return (0 = no limit, subject to 30000 char cap)",
			},
			"tail_lines": map[string]any{
				"type":        "integer",
				"description": "Return only the last N lines of output (useful for log tails). Overrides head_limit.",
			},
			"sandbox_permissions": map[string]any{
				"type":        "string",
				"enum":        []string{SandboxPermissionsDefault, SandboxPermissionsEscalated},
				"description": "Only meaningful while Pando's host sandbox is active (ignored otherwise). \"require_escalated\" asks the user to run this command once outside the sandbox; use it only after a command failed because of the sandbox and the access is truly needed. Requires justification.",
			},
			"justification": map[string]any{
				"type":        "string",
				"description": "One line explaining why the command must run outside the sandbox. Required with sandbox_permissions \"require_escalated\"; shown to the user in the approval prompt.",
			},
		},
		Required: []string{"command"},
	}
}

func (b *bashTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params BashParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("invalid parameters"), nil
	}

	if params.Timeout > MaxTimeout {
		params.Timeout = MaxTimeout
	} else if params.Timeout <= 0 {
		params.Timeout = DefaultTimeout
	}

	if strings.TrimSpace(params.Command) == "" {
		return NewTextErrorResponse("missing command"), nil
	}

	escalate := false
	switch strings.TrimSpace(params.SandboxPermissions) {
	case "", SandboxPermissionsDefault:
	case SandboxPermissionsEscalated:
		escalate = true
	default:
		return NewTextErrorResponse(fmt.Sprintf("invalid sandbox_permissions %q: use %q or %q", params.SandboxPermissions, SandboxPermissionsDefault, SandboxPermissionsEscalated)), nil
	}

	logging.Debug("bash tool called", "command", params.Command, "timeout", params.Timeout)

	// Check if we're in ACP context and should use client callbacks
	if acpConn := ctx.Value(ACPClientConnContextKey); acpConn != nil {
		return b.runWithACP(ctx, params, acpConn)
	}

	// The banned list applies to every command the line runs, also behind
	// wrappers (timeout, env, nice, sudo, xargs, ...) and after ;, &&, |.
	if banned := bannedCommandIn(params.Command, effectiveBannedCommands()); banned != "" {
		return NewTextErrorResponse(fmt.Sprintf("command '%s' is not allowed", banned)), nil
	}

	isSafeReadOnly := isReadOnlyCommand(params.Command)

	sessionID, messageID := GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return ToolResponse{}, fmt.Errorf("session ID and message ID are required for creating a new file")
	}
	isDangerous := false
	if cfg := config.Get(); cfg != nil {
		isDangerous = safety.IsDangerousShellCommand(params.Command, cfg.Goal.DangerousPatterns)
	} else {
		isDangerous = safety.IsDangerousShellCommand(params.Command, nil)
	}
	// A simple command on the read-only list can still match a configured
	// dangerous pattern, such as "git branch -d". A dangerous command is never
	// auto-approved by the read-only list, in any session mode: it always goes
	// through the permission request below (which denies without a service).
	if isDangerous {
		isSafeReadOnly = false
	}
	// The persistent host shell is resolved before the permission check so
	// the auto-approval below is based on the confinement of the very shell
	// that will run the command.
	cfg := config.Get()
	if cfg == nil {
		return ToolResponse{}, fmt.Errorf("config not loaded")
	}
	container := cfg.Container
	var hostShell *shell.PersistentShell
	var sbx shell.SandboxInfo
	if usesHostShell(cfg) {
		hostShell = shell.GetPersistentShell(config.WorkingDirectory())
		sbx = hostShell.Sandbox()
	}
	// git runs in the folder the shell is in now, which "cd" changes.
	gitRisk, grantKey := "", ""
	if isSafeReadOnly && isGitCommand(params.Command) {
		dir := config.WorkingDirectory()
		if hostShell != nil {
			dir = hostShell.Cwd()
		}
		if gitRisk, grantKey = gitRepositoryRisk(ctx, dir); gitRisk != "" {
			isSafeReadOnly = false
			gitRisk = " (" + gitRisk + ", which can run a program)"
		}
	}
	// An escalation only means something while the shell is really confined;
	// otherwise the command takes the regular path below.
	if escalate && sbx.Active() {
		return b.runEscalated(ctx, sessionID, params, hostShell, container, sbx, isDangerous)
	}
	// An enforced sandbox replaces the prompt for ordinary commands; the
	// floor stays: dangerous commands always ask (with explicit approval), and
	// banned commands were rejected above.
	approvedBySandbox := !isSafeReadOnly && !isDangerous && sbx.AutoAllowBash()
	if !isSafeReadOnly && !approvedBySandbox {
		p := b.permissions != nil && b.permissions.RequestWithContext(
			ctx,
			permission.CreatePermissionRequest{
				SessionID:               sessionID,
				Path:                    config.WorkingDirectory(),
				ToolName:                BashToolName,
				Action:                  "execute",
				Description:             fmt.Sprintf("Execute command: %s%s", params.Command, gitRisk),
				GrantKey:                grantKey,
				RequireExplicitApproval: isDangerous,
				// A dangerous command always asks, also in a session in
				// auto-approve without explicit approval. Global
				// auto-approve (--yolo, ACP stdio, MCP server) and headless
				// runs with nobody to ask keep approving it.
				ForcePrompt: isDangerous,
				Params: BashPermissionsParams{
					Command: params.Command,
				},
			},
		)
		if !p {
			return ToolResponse{}, permission.ErrorPermissionDenied
		}
	}
	// Where it runs is part of what was approved, and the answer can take a while.
	if placeChanged(container) {
		return NewTextErrorResponse(placeChangedMessage), nil
	}
	logging.Debug("bash executing", "command", params.Command, "isSafeReadOnly", isSafeReadOnly, "approvedBySandbox", approvedBySandbox)
	startTime := time.Now()
	stdout, stderr, exitCode, interrupted, err := b.executeCommand(ctx, sessionID, params, hostShell, container)
	if err != nil {
		return ToolResponse{}, fmt.Errorf("error executing command: %w", err)
	}

	metadata := BashResponseMetadata{ApprovedBySandbox: approvedBySandbox}
	if sbx.Policy.Covers(sandbox.PurposeBash) {
		metadata.SandboxMode = string(sbx.Policy.Mode)
		metadata.SandboxBackend = sbx.Capability.Backend
	}
	// Only a run that was really confined can be blamed on the sandbox.
	var hint string
	if hostShell != nil && sbx.Active() && exitCode != 0 && !interrupted {
		if d, ok := sandbox.ClassifyAt(exitCode, stdout+"\n"+stderr, sbx.Policy, hostShell.Cwd()); ok {
			metadata.SandboxDenied = true
			metadata.SandboxDenialKind = string(d.Kind)
			metadata.SandboxDenialPath = d.Path
			hint = sandboxDenialHint(d, sbx)
			sandbox.Emit(ctx, sandbox.Event{
				Type:      sandbox.EventDenied,
				SessionID: sessionID,
				Backend:   sbx.Capability.Backend,
				Mode:      string(sbx.Policy.Mode),
				Kind:      string(d.Kind),
				Op:        d.Op,
				Path:      d.Path,
				Command:   params.Command,
			})
		}
	}
	return b.buildResult(ctx, call.ID, params, stdout, stderr, exitCode, interrupted, startTime, metadata, hint), nil
}

// buildResult turns a finished command into the tool response: output
// filtering and truncation, line limits, the error/exit-code trailer and the
// optional [sandbox] hint. metadata carries the caller's sandbox fields; the
// timing and output fields are filled here.
func (b *bashTool) buildResult(ctx context.Context, callID string, params BashParams, stdout, stderr string, exitCode int, interrupted bool, startTime time.Time, metadata BashResponseMetadata, hint string) ToolResponse {
	// RTK-style output compression: map the command to a declarative filter
	// and strip noise before truncation/caching. Fail-safe (returns raw on any
	// issue) and never touches the exit code or stderr handling below.
	filterResult := applyOutputFilter(params.Command, stdout)
	stdout = filterResult.Output
	if filterResult.Name != "" {
		recordSaving(savings.SourceBash, bashSavingDetail(params.Command), filterResult.Name, filterResult.Before, filterResult.After)
	}

	stdout = truncateOutputRecoverable(ctx, callID, stdout)
	stderr = truncateOutputRecoverable(ctx, callID, stderr)

	// Apply line-based limits if requested
	totalLines := countLines(stdout)
	truncated := false
	if params.TailLines > 0 {
		newStdout := tailLines(stdout, params.TailLines)
		if newStdout != stdout {
			truncated = true
		}
		stdout = newStdout
	} else if params.HeadLimit > 0 {
		newStdout := headLines(stdout, params.HeadLimit)
		if newStdout != stdout {
			truncated = true
		}
		stdout = newStdout
	}

	logging.Debug("bash completed", "command", params.Command, "exitCode", exitCode, "interrupted", interrupted, "stdoutLen", len(stdout), "stderrLen", len(stderr))

	errorMessage := stderr
	if interrupted {
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += "Command was aborted before completion"
	} else if exitCode != 0 {
		if errorMessage != "" {
			errorMessage += "\n"
		}
		errorMessage += fmt.Sprintf("Exit code %d", exitCode)
	}

	hasBothOutputs := stdout != "" && stderr != ""

	if hasBothOutputs {
		stdout += "\n"
	}

	if errorMessage != "" {
		stdout += "\n" + errorMessage
	}
	if hint != "" {
		stdout += "\n\n" + hint
	}

	metadata.StartTime = startTime.UnixMilli()
	metadata.EndTime = time.Now().UnixMilli()
	metadata.TotalLines = totalLines
	metadata.Truncated = truncated
	metadata.OutputFilter = filterResult.Name
	metadata.OutputFilterCharsBefore = filterResult.Before
	metadata.OutputFilterCharsAfter = filterResult.After
	if stdout == "" {
		return WithResponseMetadata(NewTextResponse("no output"), metadata)
	}
	return WithResponseMetadata(NewTextResponse(stdout), metadata)
}

// runEscalated handles sandbox_permissions "require_escalated" while the
// shell is confined: it asks for an execute_unsandboxed permission and, when
// granted, runs the command once outside the sandbox in the shell's current
// directory (not in the persistent shell, whose state is not shared).
//
// Unless the policy allows auto-escalation (and the command is not
// dangerous), the request is NeverAutoApprove
// with RequireExplicitApproval: per-session and global auto-approve (auto,
// yolo, goal/autopilot, headless modes) never grant it, and an "allow for
// session" answer is stored scoped to escalationGrantKey (the command prefix),
// so it only covers later escalations of the same command prefix.
func (b *bashTool) runEscalated(ctx context.Context, sessionID string, params BashParams, hostShell *shell.PersistentShell, container config.ContainerConfig, sbx shell.SandboxInfo, isDangerous bool) (ToolResponse, error) {
	justification := strings.TrimSpace(params.Justification)
	if justification == "" {
		return NewTextErrorResponse(`justification is required with sandbox_permissions "require_escalated": explain in one line why the command must run outside the sandbox`), nil
	}
	// Dangerous commands keep the floor even with auto-escalation.
	auto := sbx.Policy.AllowAutoEscalation && !isDangerous
	grantKey := escalationGrantKey(params.Command)

	sandbox.Emit(ctx, sandbox.Event{
		Type:        sandbox.EventEscalationRequested,
		SessionID:   sessionID,
		Backend:     sbx.Capability.Backend,
		Mode:        string(sbx.Policy.Mode),
		Command:     params.Command,
		Reason:      justification,
		AutoAllowed: auto,
	})
	// A tool built without a permission service denies: a missing prompt is
	// never consent.
	granted := b.permissions != nil && b.permissions.RequestWithContext(ctx, permission.CreatePermissionRequest{
		SessionID:               sessionID,
		Path:                    config.WorkingDirectory(),
		ToolName:                BashToolName,
		Action:                  permission.ActionExecuteUnsandboxed,
		Description:             escalationDescription(params.Command, justification, grantKey),
		RequireExplicitApproval: !auto,
		NeverAutoApprove:        !auto,
		Justification:           justification,
		GrantKey:                grantKey,
		Params: BashPermissionsParams{
			Command:       params.Command,
			Timeout:       params.Timeout,
			Justification: justification,
			Unsandboxed:   true,
		},
	})
	if !granted {
		sandbox.Emit(ctx, sandbox.Event{
			Type:      sandbox.EventEscalationDenied,
			SessionID: sessionID,
			Backend:   sbx.Capability.Backend,
			Command:   params.Command,
		})
		return ToolResponse{}, permission.ErrorPermissionDenied
	}
	if placeChanged(container) {
		return NewTextErrorResponse(placeChangedMessage), nil
	}
	sandbox.Emit(ctx, sandbox.Event{
		Type:      sandbox.EventEscalationGranted,
		SessionID: sessionID,
		Backend:   sbx.Capability.Backend,
		Command:   params.Command,
	})

	cwd := hostShell.Cwd()
	if cwd == "" {
		cwd = config.WorkingDirectory()
	}
	startTime := time.Now()
	stdout, stderr, exitCode, interrupted, err := shell.ExecUnsandboxed(ctx, cwd, params.Command, params.Timeout)
	if err != nil {
		return ToolResponse{}, fmt.Errorf("error executing command: %w", err)
	}
	return b.buildResult(ctx, "", params, stdout, stderr, exitCode, interrupted, startTime, BashResponseMetadata{Unsandboxed: true}, ""), nil
}

// escalationDescription is the permission prompt text of an escalation.
func escalationDescription(command, justification, grantKey string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Run outside sandbox: %s\nJustification: %s\n", command, justification)
	sb.WriteString("The command runs once without the sandbox, with full access to your files, network and environment (credentials included).")
	if prefix, ok := strings.CutPrefix(grantKey, grantKeyPrefix); ok {
		fmt.Fprintf(&sb, "\n\"Allow for session\" covers later escalations of commands starting with: %s", prefix)
	} else {
		sb.WriteString("\n\"Allow for session\" covers only this exact command.")
	}
	return sb.String()
}

// Grant key tags of escalationGrantKey.
const (
	grantKeyPrefix = "prefix:"
	grantKeyExact  = "exact:"
)

// escalationGrantKey scopes an "allow for session" escalation grant. A simple
// command (plain words, no shell syntax) is keyed by its first two words
// ("npm install", "go test"), or its only word; anything with shell syntax,
// quoting, globs, variables, redirections or a flag in the second position is
// keyed by the exact command. A request only matches a grant with the same
// key, so a prefix grant never covers a command with shell syntax.
func escalationGrantKey(command string) string {
	c := strings.TrimSpace(command)
	if strings.ContainsAny(c, ";&|<>`$(){}[]*?!#~=\\'\"\n\r\t") {
		return grantKeyExact + c
	}
	fields := strings.Fields(c)
	if len(fields) >= 2 && strings.HasPrefix(fields[1], "-") {
		return grantKeyExact + strings.Join(fields, " ")
	}
	if len(fields) > 2 {
		fields = fields[:2]
	}
	return grantKeyPrefix + strings.Join(fields, " ")
}

// sandboxDenialHint is the "[sandbox]" note appended to the output of a
// command the sandbox most likely blocked.
func sandboxDenialHint(d sandbox.Denial, sbx shell.SandboxInfo) string {
	var what string
	switch {
	case d.Kind == sandbox.DenialNet:
		what = "network access (network: restricted)"
	case d.Op == sandbox.OpRead && d.Path != "":
		what = "reading " + d.Path
	case d.Path != "":
		what = "a write to " + d.Path
	case d.Op == sandbox.OpRead:
		what = "a read outside the readable directories"
	default:
		what = "a write outside the writable directories"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[sandbox] This command likely failed because Pando's sandbox (mode %s, backend %s) blocked %s. Evidence: %s", sbx.Policy.Mode, sbx.Capability.Backend, what, d.Evidence)
	if d.WorkspaceRootEntry && sbx.Capability.Backend == sandbox.BackendLandlock {
		sb.WriteString("\nWith the Landlock-only backend (bubblewrap is not available), new files and directories cannot be created directly in the workspace root, because it contains protected entries (.pando, .pando.toml). Create it in a subdirectory instead, or ask the user to install bubblewrap (bwrap).")
	}
	if d.Kind == sandbox.DenialNet {
		sb.WriteString("\nNetwork access is blocked for commands in this sandbox mode.")
	} else {
		sb.WriteString("\nIf possible, use a path inside the workspace or a temp dir instead.")
	}
	sb.WriteString(" If access outside the sandbox is truly needed, call bash again with sandbox_permissions: \"require_escalated\" and a one-line justification; the user will be asked to approve running the command once outside the sandbox.")
	return sb.String()
}

const placeChangedMessage = "The command did not run: the setting of where commands run changed in the meantime. Call bash again to run it there."

// placeChanged reports whether the container settings are no longer approved.
func placeChanged(approved config.ContainerConfig) bool {
	now := config.Get()
	return now == nil || !reflect.DeepEqual(now.Container, approved)
}

// executeCommand runs the command in hostShell when given (the host runtime),
// or through the given container runtime otherwise. The caller decided which
// before asking for permission.
func (b *bashTool) executeCommand(ctx context.Context, sessionID string, params BashParams, hostShell *shell.PersistentShell, containerCfg config.ContainerConfig) (string, string, int, bool, error) {
	if hostShell != nil {
		return hostShell.Exec(ctx, params.Command, params.Timeout)
	}

	resolver := getRuntimeResolver(ctx)
	if resolver == nil {
		return "", "", 0, false, fmt.Errorf("runtime resolver not available")
	}

	executionRuntime, _, err := resolver.Resolve(containerCfg)
	if err != nil {
		return "", "", 0, false, err
	}

	entry, err := runtime.DefaultSessionManager().GetOrCreate(ctx, sessionID, config.WorkingDirectory(), executionRuntime)
	if err != nil {
		runtime.DefaultSessionManager().RecordEvent(runtime.ContainerEvent{
			SessionID:   sessionID,
			RuntimeType: executionRuntime.Type(),
			Event:       "error",
			Details:     err.Error(),
		})
		return "", "", 0, false, err
	}

	result, err := entry.Runtime.Exec(ctx, sessionID, params.Command, nil)
	if err != nil {
		runtime.DefaultSessionManager().RecordEvent(runtime.ContainerEvent{
			SessionID:   sessionID,
			RuntimeType: entry.RuntimeType,
			ContainerID: entry.ContainerID,
			Event:       "error",
			Details:     err.Error(),
		})
		return "", "", 0, false, err
	}
	runtime.DefaultSessionManager().RecordEvent(runtime.ContainerEvent{
		SessionID:   sessionID,
		RuntimeType: entry.RuntimeType,
		ContainerID: entry.ContainerID,
		Event:       "exec",
		Details:     params.Command,
	})
	return result.Stdout, result.Stderr, result.ExitCode, result.Interrupted, nil
}

// headLines returns the first n lines of s.
func headLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if n >= len(lines) {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n\n... [output truncated at %d lines, %d more lines omitted] ...", n, len(lines)-n)
}

// tailLines returns the last n lines of s.
func tailLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if n >= len(lines) {
		return s
	}
	omitted := len(lines) - n
	return fmt.Sprintf("... [first %d lines omitted, showing last %d lines] ...\n\n", omitted, n) + strings.Join(lines[len(lines)-n:], "\n")
}

// bashFullOutputMaxBytes bounds how much of an over-long output is kept so the
// model can recover the truncated middle.
const bashFullOutputMaxBytes = 10 << 20

func truncateOutput(content string) string {
	return truncateOutputRecoverable(context.Background(), "", content)
}

// truncateOutputRecoverable keeps the first and last halves of the 30,000
// character budget. The marker tells the model how to get the middle back: the
// full output (up to 10 MB) is stored in the session cache when one is on the
// context, so cache_read can page or search it; otherwise the marker points at
// rerunning with head_limit/tail_lines or redirecting to a file.
func truncateOutputRecoverable(ctx context.Context, toolCallID, content string) string {
	if len(content) <= MaxOutputLength {
		return content
	}

	halfLength := MaxOutputLength / 2
	start := content[:halfLength]
	end := content[len(content)-halfLength:]

	truncatedLinesCount := countLines(content[halfLength : len(content)-halfLength])
	recover := "rerun the command with head_limit or tail_lines, or redirect the output to a file and grep it"
	if cache := GetSessionCache(ctx); cache != nil {
		full := content
		note := ""
		if len(full) > bashFullOutputMaxBytes {
			full = full[:bashFullOutputMaxBytes]
			note = fmt.Sprintf(" (first %d MB only)", bashFullOutputMaxBytes>>20)
		}
		id := cache.Store(toolCallID, BashToolName, full)
		recover = fmt.Sprintf("full output cached%s: cache_read(cache_id=%q, pattern=\"...\") to search it or cache_read(cache_id=%q, offset=N, limit=200) to page it; or rerun with head_limit/tail_lines", note, id, id)
	}
	return fmt.Sprintf("%s\n\n... [%d lines truncated from the middle; %s] ...\n\n%s", start, truncatedLinesCount, recover, end)
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

// runWithACP handles command execution via ACP client callback. The command
// runs in the client's terminal (Zed, VS Code, ...), so Pando's host sandbox
// does not apply: the client owns that host and its own rules.
func (b *bashTool) runWithACP(ctx context.Context, params BashParams, acpConnInterface interface{}) (ToolResponse, error) {
	acpConn, ok := acpConnInterface.(*acp.ACPClientConnection)
	if !ok {
		return ToolResponse{}, fmt.Errorf("invalid ACP client connection type")
	}

	logging.Debug("bash tool using ACP callback", "command", params.Command)

	// Parse command into command and args
	// Simple parsing - split by spaces (this could be improved for quoted args)
	parts := strings.Fields(params.Command)
	if len(parts) == 0 {
		return NewTextErrorResponse("empty command"), nil
	}

	command := parts[0]
	args := parts[1:]

	// Use the working directory from the connection
	cwd := acpConn.GetWorkDir()

	startTime := time.Now()

	// Create terminal on client
	terminalID, err := acpConn.CreateTerminal(ctx, command, args, cwd)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("Failed to create terminal: %s", err)), nil
	}

	logging.Debug("bash ACP terminal created", "terminalID", terminalID)

	// Wait for terminal to exit (with timeout from params)
	timeoutDuration := time.Duration(params.Timeout) * time.Millisecond
	timeoutCtx, cancel := context.WithTimeout(ctx, timeoutDuration)
	defer cancel()

	exitCode, err := acpConn.WaitForTerminalExit(timeoutCtx, terminalID)
	if err != nil {
		// If timeout, try to get output anyway
		if err == context.DeadlineExceeded {
			output, outputErr := acpConn.TerminalOutput(ctx, terminalID)
			if outputErr == nil {
				output = truncateOutput(output)
				output += "\n\nCommand was aborted before completion (timeout)"

				metadata := BashResponseMetadata{
					StartTime: startTime.UnixMilli(),
					EndTime:   time.Now().UnixMilli(),
				}
				return WithResponseMetadata(NewTextResponse(output), metadata), nil
			}
		}
		return NewTextErrorResponse(fmt.Sprintf("Failed to wait for terminal: %s", err)), nil
	}

	// Get the output
	output, err := acpConn.TerminalOutput(ctx, terminalID)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("Failed to get terminal output: %s", err)), nil
	}

	// RTK-style output compression (see Run): fail-safe, applied before truncation.
	filterResult := applyOutputFilter(params.Command, output)
	output = filterResult.Output
	if filterResult.Name != "" {
		recordSaving(savings.SourceBash, bashSavingDetail(params.Command), filterResult.Name, filterResult.Before, filterResult.After)
	}

	// Truncate if needed
	output = truncateOutput(output)

	// Apply line-based limits if requested
	acpTotalLines := countLines(output)
	acpTruncated := false
	if params.TailLines > 0 {
		newOutput := tailLines(output, params.TailLines)
		if newOutput != output {
			acpTruncated = true
		}
		output = newOutput
	} else if params.HeadLimit > 0 {
		newOutput := headLines(output, params.HeadLimit)
		if newOutput != output {
			acpTruncated = true
		}
		output = newOutput
	}

	// Add exit code info if non-zero
	if exitCode != nil && *exitCode != 0 {
		if output != "" {
			output += "\n"
		}
		output += fmt.Sprintf("Exit code %d", *exitCode)
	}

	logging.Debug("bash ACP completed", "command", params.Command, "exitCode", exitCode, "outputLen", len(output))

	metadata := BashResponseMetadata{
		StartTime:               startTime.UnixMilli(),
		EndTime:                 time.Now().UnixMilli(),
		TotalLines:              acpTotalLines,
		Truncated:               acpTruncated,
		OutputFilter:            filterResult.Name,
		OutputFilterCharsBefore: filterResult.Before,
		OutputFilterCharsAfter:  filterResult.After,
	}

	if output == "" {
		return WithResponseMetadata(NewTextResponse("no output"), metadata), nil
	}
	return WithResponseMetadata(NewTextResponse(output), metadata), nil
}
