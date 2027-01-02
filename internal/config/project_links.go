package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
)

// A project can bring links, and Pando writes files with known names in its
// state folder. Through a link that leaves the project it would write, or
// clean up, in a folder of the user. Such a link needs the user's trust like a
// setting that runs a program, and nothing is written before the check.

// UntrustedLinksError is returned by Load when the project has links that leave
// it and the user has not trusted them.
type UntrustedLinksError struct{ File UntrustedFile }

func (e *UntrustedLinksError) Error() string {
	return fmt.Sprintf("the project %q has links that lead out of it, and writing through them would change other files:\n  %s\nIf you did not create them, do not use this folder. To allow them, run \"%s trust\" in it",
		e.File.Path, strings.Join(e.File.Settings, "\n  "), appName())
}

// checkProjectLinks checks the state folder, dataDirectory and the config file
// of the project at workingDir.
func checkProjectLinks(workingDir, dataDirectory string) error {
	links, err := projectLinks(workingDir, dataDirectory)
	if err != nil {
		return fmt.Errorf("cannot check the links of the project: %w", err)
	}
	project := trustKey(workingDir)
	hash := contentHash(links)
	if len(links) == 0 || trusted(project, hash) {
		return nil
	}
	return &UntrustedLinksError{UntrustedFile{Path: project, Settings: settingLines("", links), Hash: hash}}
}

func projectLinks(workingDir, dataDirectory string) (map[string]any, error) {
	links := map[string]any{}
	if workingDir == "" {
		return links, nil
	}
	if home, err := os.UserHomeDir(); err == nil && sameDirectory(workingDir, home) {
		return links, nil // the links in the home folder belong to the user
	}
	root, err := filepath.EvalSymlinks(workingDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return links, nil
		}
		return nil, err
	}
	w := linkWalk{root: root, links: links, seen: map[string]bool{}}
	if err := w.visit(filepath.Join(root, pandoDirName())); err != nil {
		return nil, err
	}
	if dataDirectory != "" && !filepath.IsAbs(dataDirectory) && !strings.HasPrefix(dataDirectory, "~") {
		if err := w.visit(filepath.Join(root, dataDirectory)); err != nil {
			return nil, err
		}
	}
	// A link to a file that does not exist yet is not found as a config file,
	// but saving the settings would create it.
	for _, name := range ConfigFileNames() {
		if err := w.visit(filepath.Join(root, name)); err != nil {
			return nil, err
		}
	}
	// The config file can be in a folder above, and is saved in place.
	if file := findLocalConfigFile(root); file != "" && filepath.Dir(file) != root {
		dir, err := filepath.EvalSymlinks(filepath.Dir(file))
		if err != nil {
			return nil, err
		}
		if home, err := os.UserHomeDir(); err != nil || !sameDirectory(dir, home) {
			w.root = dir
			if err := w.visit(filepath.Join(dir, filepath.Base(file))); err != nil {
				return nil, err
			}
		}
	}
	return links, nil
}

type linkWalk struct {
	root  string
	links map[string]any
	seen  map[string]bool
}

// visit records path when it leads out of the project, and otherwise looks
// inside it. What cannot be read is an error: not being able to look is not
// the same as finding nothing.
func (w *linkWalk) visit(path string) error {
	target, err := resolveLinks(path)
	if err != nil {
		return err
	}
	if !w.inside(target) {
		name, err := filepath.Rel(w.root, path)
		if err != nil {
			name = path
		}
		w.links[filepath.ToSlash(name)] = "link to " + target
		return nil
	}
	if w.seen[target] {
		return nil
	}
	w.seen[target] = true
	info, err := os.Lstat(target)
	if err != nil || !info.IsDir() {
		return ignoreNotExist(err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return ignoreNotExist(err) // another process works in this folder too
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			if err := w.visit(filepath.Join(target, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func ignoreNotExist(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// inside reports whether target is a file of the project. The folder of a
// version control system holds scripts that it runs, so it is not.
func (w *linkWalk) inside(target string) bool {
	rel, err := filepath.Rel(w.root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		switch strings.ToLower(part) {
		case ".git", ".jj", ".hg", ".svn":
			return false
		}
	}
	return true
}

// resolveLinks is filepath.EvalSymlinks for a path that may not exist yet: it
// says where a file created at path would be.
func resolveLinks(path string) (string, error) {
	for range 255 {
		target, err := filepath.EvalSymlinks(path)
		if err == nil || !errors.Is(err, fs.ErrNotExist) {
			return target, err
		}
		next, err := os.Readlink(path)
		if err != nil {
			parent := filepath.Dir(path)
			if parent == path {
				return path, nil
			}
			dir, err := resolveLinks(parent)
			return filepath.Join(dir, filepath.Base(path)), err
		}
		if !filepath.IsAbs(next) {
			dir, err := resolveLinks(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			next = filepath.Join(dir, next)
		}
		path = next
	}
	return "", fmt.Errorf("too many links at %q", path)
}

// refuseLoad undoes what Load did so far, so that the next call starts again
// instead of returning a configuration that was refused.
func refuseLoad(err error) (*Config, error) {
	cfg = nil
	viper.Reset()
	return nil, err
}
