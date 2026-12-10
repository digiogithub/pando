package extension

import "context"

// Skill catalogue capabilities (CORE-9).
//
// Pando installs skills from a remote catalogue (`[SkillsCatalog] BaseURL`)
// and, when the catalogue has no content for a skill, from the skill's GitHub
// repository. Two capabilities let an extension take part:
//
//   - SkillCatalogDecorator adds headers to the requests Pando makes to the
//     catalogue, typically the credential a private catalogue requires.
//   - SkillInstallPolicy decides whether one installation may go ahead,
//     typically to allow only skills an organisation approved.
//
// A standalone Pando loads neither and behaves as before.

// Skill origins: where the content of an installation came from.
const (
	// SkillOriginCatalog is the configured catalogue's content endpoint.
	SkillOriginCatalog = "catalog"
	// SkillOriginGitHub is the GitHub fallback (raw.githubusercontent.com).
	SkillOriginGitHub = "github"
)

// SkillInstall describes one installation about to happen.
type SkillInstall struct {
	// Name is the skill's directory name.
	Name string
	// SkillID is the catalogue's id for the skill, empty for a skill installed
	// straight from a repository.
	SkillID string
	// Source is what the catalogue reported as the skill's source
	// (`owner/repo` on skills.sh).
	Source string
	// Scope is "global" or "project".
	Scope string
	// Origin says where the content was fetched from: SkillOriginCatalog or
	// SkillOriginGitHub. It is empty when the policy is asked before the
	// content is fetched, which is how the host asks whether falling back to
	// GitHub is allowed at all.
	Origin string
	// CatalogURL is the configured catalogue base URL.
	CatalogURL string
	// Checksum is the SHA-256 of the content, hex encoded, once fetched.
	Checksum string
}

// SkillInstallPolicy is consulted before a skill is installed or updated. A
// non-nil error refuses the installation, and its message is shown to the user
// as the reason, so it should say who can change the decision.
//
// The host consults it twice per installation: once with Origin
// SkillOriginGitHub and no checksum before it falls back to GitHub (a refusal
// there stops the fallback and the catalogue's own error stands), and once
// with the fetched content's origin and checksum right before writing.
type SkillInstallPolicy interface {
	Extension
	CheckSkillInstall(ctx context.Context, inst SkillInstall) error
}

// SkillCatalogRequest is one request to the skill catalogue.
type SkillCatalogRequest struct {
	// URL is the full request URL.
	URL string
}

// SkillCatalogDecorator adds headers to the requests Pando sends to the
// configured skill catalogue (search and content). It is not called for the
// GitHub fallback. Errors and panics are contained: the request goes out
// undecorated.
type SkillCatalogDecorator interface {
	Extension
	DecorateSkillCatalogRequest(ctx context.Context, req SkillCatalogRequest) (map[string]string, error)
}
