package filetree

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// gitCommand runs git in the project without running anything the project
// brings. A folder that came with its own .git can name programs there: a file
// system monitor, hooks, filters and the transport of a partial clone. The tree
// runs git as soon as the project opens, so none of them may start.
func gitCommand(projectPath string, args ...string) *exec.Cmd {
	set := [][2]string{{"core.fsmonitor", "false"}, {"core.hooksPath", os.DevNull}}
	for _, name := range projectFilters(projectPath) {
		for _, key := range []string{"clean", "smudge", "process"} {
			set = append(set, [2]string{"filter." + name + "." + key, ""})
		}
		set = append(set, [2]string{"filter." + name + ".required", "false"})
	}
	cmd := exec.Command("git", append([]string{"-C", projectPath}, args...)...)
	// The environment wins over the project's file, and unlike -c it takes names
	// with an equals sign.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none")
	for i, kv := range set {
		at := strconv.Itoa(n + i)
		cmd.Env = append(cmd.Env, "GIT_CONFIG_KEY_"+at+"="+kv[0], "GIT_CONFIG_VALUE_"+at+"="+kv[1])
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT="+strconv.Itoa(n+len(set)))
	return cmd
}

// projectFilters returns the filters that the repository itself defines. Those
// of the user, such as Git LFS, keep working.
func projectFilters(projectPath string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", projectPath, "config", "--includes", "--show-scope", "-z", "--name-only", "--get-regexp", `^filter\.`).Output()
	if err != nil {
		return nil // no filters, or not a repository
	}
	var names []string
	seen := map[string]bool{}
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		scope, key := fields[i], strings.TrimPrefix(fields[i+1], "filter.")
		dot := strings.LastIndex(key, ".")
		if dot < 0 || scope == "system" || scope == "global" || scope == "command" || seen[key[:dot]] {
			continue
		}
		seen[key[:dot]] = true
		names = append(names, key[:dot])
	}
	return names
}
