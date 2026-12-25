package prompt

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/digiogithub/pando/internal/config"
)

// MaxNestedContextFileBytes caps how much of one nested instruction file is
// echoed to the model. Larger files are truncated with a note.
const MaxNestedContextFileBytes = 8 * 1024

// NestedContextFile is a project instruction file (AGENTS.md, PANDO.md,
// CLAUDE.md, ...) that lives in a subdirectory of the project, below the root
// whose files are already part of the system prompt.
type NestedContextFile struct {
	// AbsPath is the cleaned absolute path of the file (the dedupe key).
	AbsPath string
	// Path is the file path relative to the project root, slash separated.
	Path string
	// Dir is the directory the instructions apply to, relative to the project
	// root, slash separated, with a trailing slash.
	Dir string
	// Content is the file content, cut to MaxNestedContextFileBytes.
	Content string
	// Size is the full size of the file in bytes.
	Size int
	// Truncated reports that Content is shorter than the file.
	Truncated bool
}

// nestedContextNames returns the file names that count as nested instruction
// files: family is the exclusive project family (AGENTS.md > PANDO.md >
// CLAUDE.md, at most one per directory, like the root); extras are the
// configured bare file names outside that family, such as CLAUDE.local.md.
func nestedContextNames(configured []string) (family []string, extras []string) {
	family = config.PrioritizedProjectContextNames()
	seen := make(map[string]bool, len(family))
	for _, n := range family {
		seen[n] = true
	}
	for _, p := range configured {
		p = strings.TrimSpace(p)
		p = strings.TrimPrefix(p, "./")
		if p == "" || strings.HasSuffix(p, "/") || strings.ContainsAny(p, `/\`) {
			continue
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		extras = append(extras, p)
	}
	return family, extras
}

// FindNestedContextFiles returns the instruction files that apply to
// filePath: those in the directories between the file and workDir, exclusive
// of workDir itself (its files are in the system prompt already). The result
// is ordered from the outermost directory to the nearest one, so the nearest
// file comes last and wins on conflicts. In each directory the first existing
// file of the AGENTS.md > PANDO.md > CLAUDE.md family is used, plus any
// configured extra bare names (configured = Config.ContextPaths, nil for the
// defaults). Files outside workDir yield nothing.
func FindNestedContextFiles(workDir, filePath string, configured []string) []NestedContextFile {
	if workDir == "" || filePath == "" {
		return nil
	}
	root, err := filepath.Abs(workDir)
	if err != nil {
		return nil
	}
	root = filepath.Clean(root)
	target := filePath
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	target = filepath.Clean(target)

	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}

	if configured == nil {
		configured = config.DefaultContextPaths()
	}
	family, extras := nestedContextNames(configured)

	// Directories from the file's parent up to (excluding) the root, nearest first.
	var dirs []string
	dir := target
	if info, statErr := os.Stat(target); statErr != nil || !info.IsDir() {
		dir = filepath.Dir(target)
	}
	for dir != root {
		dirs = append(dirs, dir)
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil // never reached the root: not inside it
		}
		dir = parent
	}

	var out []NestedContextFile
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		for _, name := range family {
			if f, ok := readNestedContextFile(root, d, name); ok {
				out = append(out, f)
				break
			}
		}
		for _, name := range extras {
			if f, ok := readNestedContextFile(root, d, name); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

func readNestedContextFile(root, dir, name string) (NestedContextFile, bool) {
	full := filepath.Join(dir, name)
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		return NestedContextFile{}, false
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return NestedContextFile{}, false
	}
	relFile, _ := filepath.Rel(root, full)
	relDir, _ := filepath.Rel(root, dir)
	f := NestedContextFile{
		AbsPath: full,
		Path:    filepath.ToSlash(relFile),
		Dir:     filepath.ToSlash(relDir) + "/",
		Size:    len(data),
	}
	content := data
	if len(content) > MaxNestedContextFileBytes {
		cut := MaxNestedContextFileBytes
		for cut > 0 && !utf8.RuneStart(content[cut]) {
			cut--
		}
		content = content[:cut]
		f.Truncated = true
	}
	f.Content = string(content)
	return f, true
}

// NestedContextNoteHeader opens every nested instruction note; it marks a tool
// result that carries one.
const NestedContextNoteHeader = "Nested project instructions apply to the file you just touched."

var nestedNoteFileLine = regexp.MustCompile(`(?m)^Instructions from (.+) apply to files under .+/:$`)

// ParseNestedContextNotePaths returns the file paths (relative to the project
// root, slash separated) named by the nested instruction notes in content, a
// tool result that may carry them. It is the fallback used when the tool call
// that carried a note is no longer known (after a restart).
func ParseNestedContextNotePaths(content string) []string {
	var out []string
	for {
		i := strings.Index(content, NestedContextNoteHeader)
		if i < 0 {
			return out
		}
		content = content[i+len(NestedContextNoteHeader):]
		block := content
		if end := strings.Index(block, "</system-reminder>"); end >= 0 {
			block = block[:end]
		}
		for _, m := range nestedNoteFileLine.FindAllStringSubmatch(block, -1) {
			out = append(out, m[1])
		}
	}
}

// FormatNestedContextNote renders nested instruction files as a harness note
// appended to a tool result. files must be ordered outermost first.
func FormatNestedContextNote(files []NestedContextFile) string {
	if len(files) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<system-reminder>\n")
	b.WriteString(NestedContextNoteHeader)
	b.WriteString(" They add to the root project instructions; on conflict the file nearest to the touched file wins.\n")
	for _, f := range files {
		b.WriteString("\nInstructions from ")
		b.WriteString(f.Path)
		b.WriteString(" apply to files under ")
		b.WriteString(f.Dir)
		b.WriteString(":\n")
		b.WriteString(strings.TrimRight(f.Content, "\n"))
		b.WriteString("\n")
		if f.Truncated {
			b.WriteString("[truncated: ")
			b.WriteString(f.Path)
			b.WriteString(" has ")
			b.WriteString(strconv.Itoa(f.Size))
			b.WriteString(" bytes, only the first ")
			b.WriteString(strconv.Itoa(len(f.Content)))
			b.WriteString(" are shown; read the file for the rest]\n")
		}
	}
	b.WriteString("</system-reminder>")
	return b.String()
}
