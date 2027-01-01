// Package updatecheck finds the newest published Pando release on GitHub for
// the running platform. It is shared by the `pando update` command and the
// HTTP API that tells the WebUI whether an update is available.
package updatecheck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"

	"github.com/blang/semver"
	"github.com/digiogithub/pando/pkg/product"
	"github.com/google/go-github/v30/github"
	"github.com/rhysd/go-github-selfupdate/selfupdate"
)

// RepoSlug is the GitHub repository releases are published to.
const RepoSlug = "digiogithub/pando"

// Disabled returns an error with the product's own instructions when this binary
// is not plain Pando: Pando's releases would replace it with another program.
func Disabled() error {
	if msg := product.UpdateMessage(); msg != "" {
		return errors.New(msg)
	}
	return nil
}

// DetectLatest returns the newest stable (non-draft, non-prerelease) GitHub release that ships an asset
// for the running platform. The lookup is abandoned when ctx is done.
func DetectLatest(ctx context.Context) (*Result, error) {
	if err := Disabled(); err != nil {
		return nil, err
	}
	type response struct {
		release *selfupdate.Release
		found   bool
		err     error
	}

	resultCh := make(chan response, 1)
	go func() {
		release, found, err := detectLatestReleaseManual()
		resultCh <- response{release: release, found: found, err: err}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-resultCh:
		if result.err != nil {
			return nil, fmt.Errorf("detect latest release: %w", result.err)
		}
		return &Result{Release: result.release, Found: result.found}, nil
	}
}

// DetectVersion returns the published GitHub release tagged with the given
// version (with or without the "v" prefix) when it ships an asset for the
// running platform. Found is false when the tag exists but carries no asset for
// this platform; a tag that does not exist is reported as an error.
func DetectVersion(ctx context.Context, requested string) (*Result, error) {
	if err := Disabled(); err != nil {
		return nil, err
	}
	want, ok := parseReleaseVersion(requested)
	if !ok {
		return nil, fmt.Errorf("invalid release version %q", requested)
	}

	repo := strings.Split(RepoSlug, "/")
	if len(repo) != 2 {
		return nil, fmt.Errorf("invalid repository slug %q", RepoSlug)
	}
	client := github.NewClient(nil)

	var lastErr error
	for _, tag := range releaseTagCandidates(requested) {
		rel, resp, err := client.Repositories.GetReleaseByTag(ctx, repo[0], repo[1], tag)
		if err != nil {
			if resp != nil && resp.StatusCode == http.StatusNotFound {
				continue
			}
			lastErr = err
			continue
		}
		release, found, err := selectReleaseForTargets([]*github.RepositoryRelease{rel}, repo[0], repo[1], releaseArchAliases(runtime.GOOS, runtime.GOARCH))
		if err != nil {
			return nil, err
		}
		if found && !release.Version.Equals(want) {
			return nil, fmt.Errorf("release tag %q resolves to version v%s, not v%s", tag, release.Version, want)
		}
		return &Result{Release: release, Found: found}, nil
	}
	if lastErr != nil {
		return nil, fmt.Errorf("lookup release v%s: %w", want, lastErr)
	}
	return nil, fmt.Errorf("release v%s not found in %s", want, RepoSlug)
}

// releaseTagCandidates lists the tag spellings tried for a requested version:
// the "v"-prefixed form first (the project's tagging convention), then the
// bare form.
func releaseTagCandidates(requested string) []string {
	bare := strings.TrimPrefix(strings.TrimSpace(requested), "v")
	return []string{"v" + bare, bare}
}

func detectLatestReleaseManual() (*selfupdate.Release, bool, error) {
	client := github.NewClient(nil)
	repo := strings.Split(RepoSlug, "/")
	if len(repo) != 2 {
		return nil, false, fmt.Errorf("invalid repository slug %q", RepoSlug)
	}

	releases, _, err := client.Repositories.ListReleases(context.Background(), repo[0], repo[1], nil)
	if err != nil {
		return nil, false, err
	}

	return selectReleaseForTargets(stableReleases(releases), repo[0], repo[1], releaseArchAliases(runtime.GOOS, runtime.GOARCH))
}

// stableReleases drops drafts, releases flagged prerelease on GitHub and tags
// carrying a semver pre-release suffix, so "latest" never resolves to a
// pre-release. Explicit version pins (DetectVersion) bypass this filter.
func stableReleases(releases []*github.RepositoryRelease) []*github.RepositoryRelease {
	out := make([]*github.RepositoryRelease, 0, len(releases))
	for _, rel := range releases {
		if rel == nil || rel.GetDraft() || rel.GetPrerelease() {
			continue
		}
		if v, ok := parseReleaseVersion(rel.GetTagName()); ok && len(v.Pre) > 0 {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func selectReleaseForTargets(releases []*github.RepositoryRelease, repoOwner, repoName string, targets []releaseTarget) (*selfupdate.Release, bool, error) {
	for _, rel := range releases {
		if rel.GetDraft() {
			continue
		}
		parsed, ok := parseReleaseVersion(rel.GetTagName())
		if !ok {
			continue
		}
		for _, target := range targets {
			assetName := fmt.Sprintf("pando-%s-%s.zip", target.OS, target.Arch)
			for _, asset := range rel.Assets {
				if asset.GetName() != assetName {
					continue
				}
				publishedAt := rel.GetPublishedAt().Time
				return &selfupdate.Release{
					Version:       parsed,
					AssetURL:      asset.GetBrowserDownloadURL(),
					AssetByteSize: asset.GetSize(),
					AssetID:       asset.GetID(),
					URL:           rel.GetHTMLURL(),
					ReleaseNotes:  rel.GetBody(),
					Name:          rel.GetName(),
					PublishedAt:   &publishedAt,
					RepoOwner:     repoOwner,
					RepoName:      repoName,
				}, true, nil
			}
		}
	}

	return nil, false, nil
}

func parseReleaseVersion(tag string) (semver.Version, bool) {
	trimmed := strings.TrimSpace(tag)
	if trimmed == "" {
		return semver.Version{}, false
	}
	if strings.HasPrefix(trimmed, "v") {
		trimmed = trimmed[1:]
	}
	parsed, err := semver.ParseTolerant(trimmed)
	if err != nil {
		return semver.Version{}, false
	}
	return parsed, true
}

// Result is the outcome of a release lookup. Found is false when no release
// carries an asset for the running platform.
type Result struct {
	Release *selfupdate.Release
	Found   bool
}

func updateReleaseFilters() []string {
	targets := releaseArchAliases(runtime.GOOS, runtime.GOARCH)
	filters := make([]string, 0, len(targets))
	for _, target := range targets {
		filters = append(filters, fmt.Sprintf(`^pando[-_]%s[-_]%s\.zip$`, target.OS, target.Arch))
	}
	return filters
}

func releaseAssetPattern() string {
	target := primaryReleaseTarget(runtime.GOOS, runtime.GOARCH)
	return fmt.Sprintf(`^pando[-_]%s[-_]%s\.zip$`, target.OS, target.Arch)
}

type releaseTarget struct {
	OS   string
	Arch string
}

func primaryReleaseTarget(goos, goarch string) releaseTarget {
	aliases := releaseArchAliases(goos, goarch)
	return aliases[0]
}

func releaseArchAliases(goos, goarch string) []releaseTarget {
	normalizedOS := strings.ToLower(strings.TrimSpace(goos))
	normalizedArch := strings.ToLower(strings.TrimSpace(goarch))

	targets := []releaseTarget{{OS: normalizedOS, Arch: normalizedArch}}
	switch normalizedArch {
	case "amd64":
		targets = append([]releaseTarget{{OS: normalizedOS, Arch: "x64"}}, targets...)
	case "arm64":
		if normalizedOS == "darwin" {
			targets = append([]releaseTarget{{OS: normalizedOS, Arch: "arm64"}, {OS: normalizedOS, Arch: "aarch64"}}, targets...)
			return dedupeReleaseTargets(targets)
		}
	}

	return dedupeReleaseTargets(targets)
}

func dedupeReleaseTargets(targets []releaseTarget) []releaseTarget {
	seen := make(map[string]struct{}, len(targets))
	result := make([]releaseTarget, 0, len(targets))
	for _, target := range targets {
		key := target.OS + "/" + target.Arch
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, target)
	}
	return result
}

func releaseArch(goarch string) string {
	return primaryReleaseTarget(runtime.GOOS, goarch).Arch
}
