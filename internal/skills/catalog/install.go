package catalog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/digiogithub/pando/pkg/extension"
)

// InstallRequest names one catalogue skill to install.
type InstallRequest struct {
	Name    string
	Source  string
	SkillID string
	// Project installs into the project's skills directory instead of the
	// user's.
	Project bool
	// Replace reinstalls a skill that is already installed (an update).
	Replace bool
}

// InstallResult reports where a skill went and where its content came from.
type InstallResult struct {
	Dir      string
	Origin   string
	Checksum string
}

// RefusedError is an installation the policy refused. Its message is the
// policy's own, which says who can change the decision.
type RefusedError struct{ Err error }

func (e *RefusedError) Error() string { return e.Err.Error() }
func (e *RefusedError) Unwrap() error { return e.Err }

// ErrNoContent means neither the catalogue nor the GitHub fallback produced
// the skill, or the fallback was refused.
var ErrNoContent = errors.New("catalog: no content for the skill")

// Install is the one path every surface uses to install or update a skill
// from the catalogue (CORE-9). It replaces three copies that fetched straight
// from GitHub and never asked the configured catalogue for content.
//
// The content comes from the configured catalogue's content endpoint when the
// skill has a catalogue id, and from the skill's GitHub repository otherwise or
// when the catalogue has nothing; the fallback is itself subject to the
// installation policy. The policy is then consulted with the content's origin
// and checksum, and only after it agrees is anything written.
func Install(ctx context.Context, client *Client, req InstallRequest) (InstallResult, error) {
	if err := validateSkillName(req.Name); err != nil {
		return InstallResult{}, err
	}
	scope := "global"
	if req.Project {
		scope = "project"
	}
	inst := extension.SkillInstall{
		Name: req.Name, SkillID: req.SkillID, Source: req.Source, Scope: scope,
	}
	if client != nil {
		inst.CatalogURL = client.BaseURL()
	}

	content, origin, err := fetchForInstall(ctx, client, inst)
	if err != nil {
		return InstallResult{}, err
	}
	inst.Origin, inst.Checksum = origin, ChecksumContent(content)
	if err := checkPolicy(ctx, inst); err != nil {
		return InstallResult{}, &RefusedError{Err: err}
	}

	dir := ResolveSkillsDir(req.Project)
	if req.Replace && IsSkillInstalled(req.Name, dir) {
		if err := UninstallSkill(req.Name, dir); err != nil {
			return InstallResult{}, err
		}
	}
	if err := InstallSkill(content, req.Name, dir); err != nil {
		return InstallResult{}, err
	}
	_ = AddLockEntry(dir, LockEntry{ // best effort, as before
		Name: req.Name, Source: req.Source, SkillID: req.SkillID, Scope: scope,
		InstalledAt: time.Now(), Checksum: inst.Checksum,
	})
	return InstallResult{Dir: dir, Origin: origin, Checksum: inst.Checksum}, nil
}

// fetchForInstall gets the content: the catalogue first, GitHub only if the
// policy allows the fallback.
func fetchForInstall(ctx context.Context, client *Client, inst extension.SkillInstall) (string, string, error) {
	var catalogErr error
	if client != nil && inst.SkillID != "" {
		content, err := client.GetContent(ctx, inst.SkillID)
		if err == nil && content != "" {
			return content, extension.SkillOriginCatalog, nil
		}
		catalogErr = err
	}
	if inst.Source == "" {
		return "", "", fmt.Errorf("%w %q: %v", ErrNoContent, inst.Name, catalogErr)
	}
	probe := inst
	probe.Origin = extension.SkillOriginGitHub
	if err := checkPolicy(ctx, probe); err != nil {
		return "", "", &RefusedError{Err: err}
	}
	content, err := FetchSkillContent(ctx, inst.Source, inst.Name)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrNoContent, err)
	}
	return content, extension.SkillOriginGitHub, nil
}
