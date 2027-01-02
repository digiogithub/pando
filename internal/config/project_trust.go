package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/viper"

	"github.com/digiogithub/pando/internal/logging"
)

// A project config file comes with the folder, so it may be written by somebody
// else. Until the user trusts it, only settings that cannot run a program, send
// data or keys somewhere, or remove a question are taken from it.
//
// Trust is given to the content, not to the folder: when the restricted
// settings change outside Pando (a pull, for example), it has to be given again.

// EnvTrustProject trusts every project config of the process. It is for
// automation that runs on repositories it already trusts.
const EnvTrustProject = "PANDO_TRUST_PROJECT"

// openProjectSettings are the top-level sections an untrusted project may set.
// A section that is not listed is restricted, so a new one is safe by default.
var openProjectSettings = map[string]bool{
	"tui": true, "desktop": true, "watchexclude": true, "nestedcontextfiles": true,
	"edittools": true, "autocompact": true, "contextstrategy": true,
	"compactprofile": true, "contextbudgettokens": true, "toolresultclearing": true,
	"llmcache": true, "caveman": true, "ponytail": true, "persona": true,
	"tokenoptimization": true, "image": true, "debug": true,
	// A project can only tighten this one; see tightenSandboxConfig.
	"sandbox": true,
}

var trustMu sync.Mutex

// UntrustedFile is a file, or a folder of engine templates, that came with the
// project and is not used until the user trusts it.
type UntrustedFile struct {
	Path string `json:"path"`
	// Settings are the lines left out, ready to show: "lua.scriptpath = x.lua".
	Settings []string `json:"settings"`
	// Hash identifies the content the user was shown. Only that is trusted.
	Hash string `json:"hash"`
}

var untrusted []UntrustedFile

// UntrustedProject returns what the last load left out.
func UntrustedProject() []UntrustedFile {
	trustMu.Lock()
	defer trustMu.Unlock()
	return append([]UntrustedFile(nil), untrusted...)
}

func addUntrusted(path string, content map[string]any, hash string) {
	file := UntrustedFile{Path: path, Settings: settingLines("", content), Hash: hash}
	logging.Warn("Ignoring part of a project that is not trusted", "path", path, "settings", len(file.Settings))
	trustMu.Lock()
	untrusted = append(untrusted, file)
	trustMu.Unlock()
}

// settingLines writes every value on its own line, quoted so that a file cannot
// draw over the question with control characters. Literal secrets are hidden.
func settingLines(prefix string, value any) []string {
	var lines []string
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			name := key
			if quoted := strconv.QuoteToASCII(key); quoted != `"`+key+`"` {
				name = quoted
			}
			if prefix != "" {
				name = prefix + "." + name
			}
			lines = append(lines, settingLines(name, v[key])...)
		}
	case []map[string]any:
		for i, item := range v {
			lines = append(lines, settingLines(fmt.Sprintf("%s[%d]", prefix, i), item)...)
		}
	case []any:
		for i, item := range v {
			if _, nested := item.(map[string]any); nested {
				lines = append(lines, settingLines(fmt.Sprintf("%s[%d]", prefix, i), item)...)
				continue
			}
			data, _ := json.Marshal(v)
			return append(lines, prefix+" = "+strconv.QuoteToASCII(string(data)))
		}
	default:
		text := fmt.Sprint(v)
		if secretSetting.MatchString(prefix[strings.LastIndex(prefix, ".")+1:]) && !strings.Contains(text, "env:") && !strings.Contains(text, "$") {
			return []string{fmt.Sprintf("%s = (hidden, %d characters)", prefix, len([]rune(text)))}
		}
		lines = append(lines, prefix+" = "+strconv.QuoteToASCII(text))
	}
	return lines
}

var secretSetting = regexp.MustCompile(`(?i)(key|token|secret|password|authorization)"?$`)

// splitProjectSettings separates what any project may set from the rest. Keys
// are lower case, as viper returns them.
func splitProjectSettings(all map[string]any) (open, restricted map[string]any) {
	open, restricted = map[string]any{}, map[string]any{}
	for key, value := range all {
		if openProjectSettings[key] {
			open[key] = value
			continue
		}
		section, _ := value.(map[string]any)
		rest := map[string]any{}
		for name, v := range section {
			switch {
			case key == "mcpserver" && name == "permissions", // a project can only tighten it
				(key == "permissions" && name == "autoapprovetools" || key == "goal" && name == "autoapprove") && v == false:
				open[key] = map[string]any{name: v}
			default:
				rest[name] = v
			}
		}
		if section == nil {
			restricted[key] = value
		} else if len(rest) > 0 {
			restricted[key] = rest
		}
	}
	return open, restricted
}

func readProjectSettings(file string) (map[string]any, error) {
	v := viper.New()
	v.SetConfigFile(file)
	if err := v.ReadInConfig(); err != nil {
		return nil, err
	}
	return v.AllSettings(), nil
}

// filterProjectSettings returns the settings of file that apply, and records
// what was left out.
func filterProjectSettings(cfg *Config, file string, all map[string]any) map[string]any {
	open, restricted := splitProjectSettings(all)
	if len(restricted) == 0 || projectTrusted(cfg, file, restricted) {
		return all
	}
	addUntrusted(file, restricted, settingsHash(cfg, file, restricted))
	return open
}

// projectEnginesDir returns the folder of custom engines when it is inside the
// project. Each template in it names a program to run.
func projectEnginesDir(c *Config) string {
	dir := strings.TrimSpace(c.Mesnada.Orchestrator.EnginesDir)
	if logDir := strings.TrimSpace(c.Mesnada.Orchestrator.LogDir); dir == "" && logDir != "" {
		dir = filepath.Join(filepath.Dir(filepath.Clean(logDir)), "engines")
	}
	if dir == "" || strings.HasPrefix(dir, "~") {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if filepath.IsAbs(dir) {
		rel, err := filepath.Rel(c.WorkingDir, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "" // a folder the user chose outside the project
		}
	}
	return abs
}

// projectPromptDirs are the folders whose files replace parts of the system
// prompt, the safety instructions included.
func projectPromptDirs(workingDir string) []string {
	return []string{
		filepath.Join(workingDir, pandoDirName(), "templates"),
		filepath.Join(workingDir, pandoDirName(), "prompts", "variants"),
	}
}

// folderContent returns the text of every file in dir, by name. It follows links,
// like the code that uses the files. The README that Pando writes in the engines
// folder is left out.
func folderContent(dir string) map[string]any {
	files := map[string]any{}
	addFolder(files, map[string]string{}, dir, ".")
	delete(files, "README.md")
	return files
}

// addFolder reads each folder once, so links in a circle come to an end.
func addFolder(files map[string]any, seen map[string]string, dir, name string) {
	real, err := filepath.EvalSymlinks(dir)
	if err == nil {
		if first, ok := seen[real]; ok {
			files[name] = "the same folder as " + first
			return
		}
		seen[real] = name
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		files[name] = err.Error()
	}
	for _, entry := range entries {
		path, name := filepath.Join(dir, entry.Name()), filepath.Join(name, entry.Name())
		info, err := os.Stat(path)
		switch {
		case err != nil:
			files[name] = err.Error()
		case info.IsDir():
			addFolder(files, seen, path, name)
		case !info.Mode().IsRegular():
			files[name] = "not a regular file" // reading a pipe would never end
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				data = []byte(err.Error())
			}
			files[name] = string(data)
		}
	}
}

// ProjectFolderTrusted reports whether the files of dir, a folder inside the
// project at workingDir, can be used.
func ProjectFolderTrusted(workingDir, dir string) bool {
	if home, err := os.UserHomeDir(); err == nil && sameDirectory(workingDir, home) {
		return true
	}
	files := folderContent(dir)
	return len(files) == 0 || trusted(dir, contentHash(files))
}

// ProjectEnginesTrusted reports whether the custom engines of c can be used.
func ProjectEnginesTrusted(c *Config) bool {
	dir := projectEnginesDir(c)
	return dir == "" || ProjectFolderTrusted(c.WorkingDir, dir)
}

func checkProjectFolders(c *Config) {
	dirs := projectPromptDirs(c.WorkingDir)
	if dir := projectEnginesDir(c); dir != "" && c.Mesnada.Enabled {
		dirs = append(dirs, dir)
	}
	for _, dir := range dirs {
		if !ProjectFolderTrusted(c.WorkingDir, dir) {
			files := folderContent(dir)
			addUntrusted(dir, files, contentHash(files))
		}
	}
}

// UserKey returns a secret of this user, created the first time. Without one
// it returns a key of this process only.
func UserKey() []byte {
	fresh := make([]byte, 32)
	_, _ = rand.Read(fresh)
	dir := GlobalConfigDir()
	if dir == "" {
		return fresh
	}
	path := filepath.Join(dir, "tasks.key")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fresh
	}
	// Link never replaces a file, so two processes agree on one complete key.
	if tmp, err := os.CreateTemp(dir, "key-*"); err == nil {
		defer os.Remove(tmp.Name())
		if _, err := tmp.Write(fresh); errors.Join(err, tmp.Close()) == nil {
			_ = os.Link(tmp.Name(), path)
		}
	}
	if key, err := os.ReadFile(path); err == nil && len(key) == len(fresh) {
		return key
	}
	logging.Warn("Cannot keep the key that signs subagent tasks; unfinished tasks will not survive a restart", "path", path)
	return fresh
}

func trustFilePath() string {
	dir := GlobalConfigDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "trusted-projects.json")
}

func trustKey(file string) string {
	if real, err := filepath.EvalSymlinks(file); err == nil {
		file = real
	}
	return filepath.Clean(file)
}

// settingsHash identifies the settings of path and the content of every file
// they name, so that a changed script is asked about again. What those files
// load in turn is not covered, nor a file named inside a longer command.
func settingsHash(cfg *Config, path string, restricted map[string]any) string {
	data, err := json.Marshal(restricted) // map keys come out sorted
	if err != nil {
		return ""
	}
	dirs := []string{filepath.Dir(path)}
	if cfg != nil && cfg.WorkingDir != "" && !sameDirectory(cfg.WorkingDir, dirs[0]) {
		dirs = append(dirs, cfg.WorkingDir)
	}
	sum := sha256.New()
	sum.Write(data)
	hashNamedFiles(sum, dirs, restricted)
	return hex.EncodeToString(sum.Sum(nil))
}

func hashNamedFiles(sum io.Writer, dirs []string, value any) {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			hashNamedFiles(sum, dirs, v[key])
		}
	case []map[string]any:
		for _, item := range v {
			hashNamedFiles(sum, dirs, item)
		}
	case []any:
		for _, item := range v {
			hashNamedFiles(sum, dirs, item)
		}
	case string:
		if v == "" || len(v) > 4096 || strings.ContainsRune(v, 0) {
			return
		}
		for _, dir := range dirs {
			name := v
			if !filepath.IsAbs(name) {
				name = filepath.Join(dir, name)
			}
			// Only files of the project: a program of the system changes with every update.
			if rel, err := filepath.Rel(dir, name); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			if info, err := os.Stat(name); err != nil || !info.Mode().IsRegular() {
				continue
			}
			file, err := os.Open(name)
			if err != nil {
				continue
			}
			content := sha256.New()
			_, _ = io.Copy(content, file)
			file.Close()
			fmt.Fprintf(sum, "\n%s %x", v, content.Sum(nil))
		}
	}
}

func readTrusted() (map[string]string, error) {
	trusted := map[string]string{}
	data, err := os.ReadFile(trustFilePath())
	if errors.Is(err, os.ErrNotExist) {
		return trusted, nil
	}
	if err != nil {
		return nil, err
	}
	return trusted, json.Unmarshal(data, &trusted)
}

// contentHash identifies content alone. settingsHash adds the files it names.
func contentHash(content map[string]any) string {
	data, err := json.Marshal(content) // map keys come out sorted
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func projectTrusted(cfg *Config, file string, restricted map[string]any) bool {
	if home, err := os.UserHomeDir(); err == nil && sameDirectory(filepath.Dir(file), home) {
		return true // the user's own config, found by the search in parent folders
	}
	return trusted(file, settingsHash(cfg, file, restricted))
}

func trusted(path, hash string) bool {
	if parseEnvBool(os.Getenv(EnvTrustProject)) {
		return true
	}
	list, err := readTrusted()
	return err == nil && hash != "" && list[trustKey(path)] == hash
}

// trustKnownProjects runs once, when there is no trust file yet: the projects the
// user registered before this existed keep working.
func trustKnownProjects(cfg *Config) {
	path := trustFilePath()
	if path == "" {
		return
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return
	}
	known := map[string]string{}
	var files []string
	projects, _ := LoadGlobalProjects()
	for _, p := range projects {
		file := readWritableConfigIn(p.Path)
		if file == "" {
			continue
		}
		if all, err := readProjectSettings(file); err == nil {
			if _, restricted := splitProjectSettings(all); len(restricted) > 0 {
				known[trustKey(file)] = settingsHash(cfg, file, restricted)
				files = append(files, file)
			}
		}
	}
	if err := changeTrusted(func(t map[string]string) {
		for file, hash := range known {
			t[file] = hash
		}
	}); err != nil {
		logging.Warn("Cannot create the list of trusted projects", "error", err)
		return
	}
	trustMu.Lock()
	adopted = files
	trustMu.Unlock()
}

var adopted []string

// AdoptedProjects returns the config files trusted in this run only because the
// user had registered their projects before trust existed.
func AdoptedProjects() []string {
	trustMu.Lock()
	defer trustMu.Unlock()
	return append([]string(nil), adopted...)
}

// TrustedPaths lists everything the user trusts.
func TrustedPaths() ([]string, error) {
	trusted, err := readTrusted()
	paths := make([]string, 0, len(trusted))
	for path := range trusted {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, err
}

// Trust trusts the content that files were shown with.
func Trust(files []UntrustedFile) error {
	return changeTrusted(func(t map[string]string) {
		for _, file := range files {
			t[trustKey(file.Path)] = file.Hash
		}
	})
}

// RevokeProjectTrust forgets everything trusted for the project of c.
func RevokeProjectTrust(c *Config) error {
	return changeTrusted(func(t map[string]string) {
		delete(t, trustKey(FindLocalConfigFile(c.WorkingDir)))
		delete(t, trustKey(c.WorkingDir)) // its links
		for _, dir := range append(projectPromptDirs(c.WorkingDir), projectEnginesDir(c)) {
			delete(t, trustKey(dir))
		}
	})
}

func changeTrusted(change func(map[string]string)) error {
	path := trustFilePath()
	if path == "" {
		return errors.New("no user configuration directory")
	}
	trustMu.Lock()
	defer trustMu.Unlock()
	trusted, err := readTrusted()
	if err != nil {
		return err
	}
	change(trusted)
	data, err := json.MarshalIndent(trusted, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "trusted-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// keepProjectTrust runs write, which is Pando saving what the user chose, and
// trusts the result unless file already had settings that are not trusted.
func keepProjectTrust(cfg *Config, file string, write func() error) error {
	clean := true
	if all, err := readProjectSettings(file); err == nil {
		_, restricted := splitProjectSettings(all)
		clean = len(restricted) == 0 || projectTrusted(cfg, file, restricted)
	} else if !errors.Is(err, os.ErrNotExist) {
		clean = false
	}
	if err := write(); err != nil {
		return err
	}
	if clean {
		all, err := readProjectSettings(file)
		if err == nil {
			_, restricted := splitProjectSettings(all)
			err = Trust([]UntrustedFile{{Path: file, Hash: settingsHash(cfg, file, restricted)}})
		}
		if err != nil {
			logging.Warn("Cannot record the trust in the project config", "file", file, "error", err)
		}
	}
	return nil
}

// KeepProjectTrust writes a file with the keys of the configuration in effect.
func KeepProjectTrust(file string, write func() error) error {
	return keepProjectTrust(Get(), file, write)
}
