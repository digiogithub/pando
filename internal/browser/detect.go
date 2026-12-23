// Package browser resolves which Chromium-family browser Pando should drive.
//
// It is deliberately dependency-free (stdlib only) and shared: the browser_*
// agent tools and the design renderer both need to find a browser, and neither
// package may import the other.
package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type BrowserInstall struct {
	Type       string `json:"type"`
	Label      string `json:"label"`
	Executable string `json:"executable"`
	// UserDataDir and ProfileDir describe the user's own (system) profile of
	// this browser when one was found on disk. They are informational: Pando
	// drives the browser with an isolated profile of its own and only uses
	// the system profile when the user opts in explicitly
	// (browserUseSystemProfile). See IsSystemProfileDir.
	UserDataDir string `json:"userDataDir,omitempty"`
	ProfileDir  string `json:"profileDir,omitempty"`
}

type browserCandidate struct {
	Type      string
	Label     string
	ExecNames []string
	Paths     []string
	Profiles  []string
}

var supportedBrowserCandidates = []browserCandidate{
	{
		Type:      "lightpanda",
		Label:     "Lightpanda",
		ExecNames: []string{"lightpanda"},
		Paths: []string{
			"/usr/local/bin/lightpanda",
			"/usr/bin/lightpanda",
			"~/.local/bin/lightpanda",
		},
		Profiles: []string{}, // Lightpanda has no user profile concept
	},
	{
		Type:      "obscura",
		Label:     "Obscura",
		ExecNames: []string{"obscura", "obscura.exe"},
		Paths: []string{
			"/usr/local/bin/obscura",
			"/usr/bin/obscura",
			"~/.local/bin/obscura",
			"~/bin/obscura",
			"~/.cargo/bin/obscura",
			"/opt/obscura/obscura",
			"/Applications/Obscura.app/Contents/MacOS/obscura",
			`C:\\Program Files\\Obscura\\obscura.exe`,
		},
		Profiles: []string{}, // Obscura has no user profile concept
	},
	{
		Type:      "chrome",
		Label:     "Google Chrome",
		ExecNames: []string{"google-chrome", "google-chrome-stable", "chrome", "chrome.exe"},
		Paths: []string{
			`C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe`,
			`C:\\Program Files (x86)\\Google\\Chrome\\Application\\chrome.exe`,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/snap/bin/chromium",
		},
		Profiles: []string{
			"~/.config/google-chrome/Default",
			"~/Library/Application Support/Google/Chrome",
			`%LOCALAPPDATA%\\Google\\Chrome\\User Data\\Default`,
		},
	},
	{
		Type:      "msedge",
		Label:     "Microsoft Edge",
		ExecNames: []string{"microsoft-edge", "microsoft-edge-stable", "msedge", "msedge.exe"},
		Paths: []string{
			`C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe`,
			`C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe`,
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/usr/bin/microsoft-edge",
			"/usr/bin/microsoft-edge-stable",
		},
		Profiles: []string{
			"~/.config/microsoft-edge/Default",
			"~/Library/Application Support/Microsoft Edge",
			`%LOCALAPPDATA%\\Microsoft\\Edge\\User Data\\Default`,
		},
	},
	{
		Type:      "chromium",
		Label:     "Chromium",
		ExecNames: []string{"chromium", "chromium-browser", "chromium.exe"},
		Paths: []string{
			`C:\\Program Files\\Chromium\\Application\\chrome.exe`,
			`C:\\Program Files (x86)\\Chromium\\Application\\chrome.exe`,
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
		},
		Profiles: []string{
			"~/.config/chromium/Default",
			"~/Library/Application Support/Chromium",
			`%LOCALAPPDATA%\\Chromium\\User Data\\Default`,
		},
	},
	{
		Type:      "opera",
		Label:     "Opera",
		ExecNames: []string{"opera", "opera-stable", "launcher.exe"},
		Paths: []string{
			`C:\\Users\\%USERNAME%\\AppData\\Local\\Programs\\Opera\\launcher.exe`,
			`C:\\Program Files\\Opera\\launcher.exe`,
			"/Applications/Opera.app/Contents/MacOS/Opera",
			"/usr/bin/opera",
			"/usr/bin/opera-stable",
		},
		Profiles: []string{
			"~/.config/opera/Default",
			"~/Library/Application Support/com.operasoftware.Opera",
			`%APPDATA%\\Opera Software\\Opera Stable\\Default`,
		},
	},
}

func DetectInstalledBrowsers() []BrowserInstall {
	installs := make([]BrowserInstall, 0, len(supportedBrowserCandidates))
	seen := make(map[string]struct{}, len(supportedBrowserCandidates))
	for _, candidate := range supportedBrowserCandidates {
		install, ok := detectBrowserInstall(candidate)
		if !ok {
			continue
		}
		if _, exists := seen[install.Type]; exists {
			continue
		}
		seen[install.Type] = struct{}{}
		installs = append(installs, install)
	}
	return installs
}

func ResolveBrowserInstall(browserType, executable string) (BrowserInstall, bool) {
	browserType = NormalizeBrowserType(browserType)
	if strings.TrimSpace(executable) != "" {
		resolved := expandBrowserPath(executable)
		if fileExists(resolved) {
			userDataDir, profileDir := detectBrowserProfile(browserType)
			return BrowserInstall{Type: browserType, Label: browserLabel(browserType), Executable: resolved, UserDataDir: userDataDir, ProfileDir: profileDir}, true
		}
		if lookedUp, err := exec.LookPath(executable); err == nil {
			userDataDir, profileDir := detectBrowserProfile(browserType)
			return BrowserInstall{Type: browserType, Label: browserLabel(browserType), Executable: lookedUp, UserDataDir: userDataDir, ProfileDir: profileDir}, true
		}
	}
	for _, install := range DetectInstalledBrowsers() {
		if install.Type == browserType {
			return install, true
		}
	}
	return BrowserInstall{}, false
}

func NormalizeBrowserType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "chrome", "google-chrome":
		return "chrome"
	case "msedge", "edge", "microsoft-edge":
		return "msedge"
	case "chromium", "chromium-browser":
		return "chromium"
	case "opera", "opera-stable":
		return "opera"
	case "lightpanda", "light-panda":
		return "lightpanda"
	case "obscura", "obscura-browser":
		return "obscura"
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

// IsRemoteBrowserType returns true for browser types that act as CDP servers
// (launched separately and connected to via WebSocket) rather than local
// executables driven directly, e.g. "lightpanda" or "obscura".
func IsRemoteBrowserType(browserType string) bool {
	switch NormalizeBrowserType(browserType) {
	case "lightpanda", "obscura":
		return true
	default:
		return false
	}
}

func browserLabel(browserType string) string {
	for _, candidate := range supportedBrowserCandidates {
		if candidate.Type == NormalizeBrowserType(browserType) {
			return candidate.Label
		}
	}
	return browserType
}

func detectBrowserInstall(candidate browserCandidate) (BrowserInstall, bool) {
	userDataDir, profileDir := detectBrowserProfile(candidate.Type)
	for _, name := range candidate.ExecNames {
		if lookedUp, err := exec.LookPath(name); err == nil {
			return BrowserInstall{Type: candidate.Type, Label: candidate.Label, Executable: lookedUp, UserDataDir: userDataDir, ProfileDir: profileDir}, true
		}
	}
	for _, path := range candidate.Paths {
		expanded := expandBrowserPath(path)
		if fileExists(expanded) {
			return BrowserInstall{Type: candidate.Type, Label: candidate.Label, Executable: expanded, UserDataDir: userDataDir, ProfileDir: profileDir}, true
		}
	}
	return BrowserInstall{}, false
}

func detectBrowserProfile(browserType string) (string, string) {
	for _, candidate := range supportedBrowserCandidates {
		if candidate.Type != NormalizeBrowserType(browserType) {
			continue
		}
		for _, profile := range candidate.Profiles {
			expanded := expandBrowserPath(profile)
			if dirExists(expanded) {
				return inferBrowserUserDataDir(expanded), inferBrowserProfileDir(expanded)
			}
		}
	}
	return "", ""
}

// IsSystemProfileDir reports whether path is (or lies inside) the user data
// directory of a browser's own profile, as listed in the known profile
// locations, whether or not it exists on this machine. Pando refuses to drive
// such a directory unless the user opted in with browserUseSystemProfile: a
// value that only got there by settings auto-fill must not hand the agent the
// user's cookies and sessions.
func IsSystemProfileDir(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	target := expandBrowserPath(path)
	for _, root := range systemProfileRoots() {
		if pathWithin(target, root) {
			return true
		}
	}
	return false
}

// systemProfileRoots lists the user data directories of every known browser
// profile location, expanded for this machine.
func systemProfileRoots() []string {
	var roots []string
	for _, candidate := range supportedBrowserCandidates {
		for _, profile := range candidate.Profiles {
			expanded := expandBrowserPath(profile)
			if expanded == "" || strings.Contains(expanded, "%") {
				continue // unexpanded Windows variable on another OS
			}
			roots = append(roots, inferBrowserUserDataDir(expanded))
		}
	}
	return roots
}

func pathWithin(path, root string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		path, root = strings.ToLower(path), strings.ToLower(root)
	}
	if path == root {
		return true
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func inferBrowserUserDataDir(path string) string {
	cleaned := filepath.Clean(path)
	base := filepath.Base(cleaned)
	if strings.EqualFold(base, "Default") || strings.HasPrefix(strings.ToLower(base), "profile ") {
		return filepath.Dir(cleaned)
	}
	return cleaned
}

func inferBrowserProfileDir(path string) string {
	cleaned := filepath.Clean(path)
	base := filepath.Base(cleaned)
	if strings.EqualFold(base, "Default") || strings.HasPrefix(strings.ToLower(base), "profile ") {
		return base
	}
	return ""
}

func expandBrowserPath(path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "~/") || path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
		}
	}
	if runtime.GOOS == "windows" {
		path = os.Expand(path, func(key string) string {
			return os.Getenv(key)
		})
	}
	return filepath.Clean(path)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
