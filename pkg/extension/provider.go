package extension

import "context"

// Provider request capability: how an extension adds headers to the requests
// the host sends to a model provider.
//
// The host already supports *static* per-account headers, written in the
// configuration next to the account they belong to. Anything that is fixed for
// the lifetime of an account — a tenant id, a build channel, a device label —
// belongs there and needs no extension at all.
//
// What configuration cannot express is a value that changes from one call to
// the next: which conversation this request belongs to, what kind of work it
// is doing, which budget it should be billed against. Those live in the
// request's context, not in a file, and that is the only reason this
// capability exists. An extension that only needs constants should use the
// configuration overlay to write them and stop here.

// ProviderRequest describes the outgoing call a decorator is being asked about.
// It is deliberately thin: it names the destination, not the payload. A
// decorator that wants to know more about the work in flight reads it from the
// context, which is the caller's own request context.
type ProviderRequest struct {
	// Provider is the provider identifier the host resolved for this call
	// ("anthropic", "openai", "ollama", ...).
	Provider string

	// Model is the API model id the request will name.
	Model string

	// Agent is the agent role making the call ("coder", "task", "title",
	// "summarizer", ...). It lets a decorator treat user-driven roles
	// differently from internal ones. Empty when the host cannot tell.
	Agent string

	// Mode is the mode id selected for the calling session, or the user's
	// default, as offered by a ModeProvider. Empty when no ModeProvider is
	// loaded or none applies.
	Mode string

	// SessionID is the id of the host session the request is made for: the
	// conversation, or the sub-agent or title session it started. It lets a
	// decorator apply per-session policy to the exact session behind the call
	// instead of guessing from the last session event. Empty when the call is
	// not made on behalf of a session.
	SessionID string
}

// Mode is a named working preset an extension offers instead of a model choice.
type Mode struct {
	// ID is the stable, locale-independent identifier of the mode.
	ID string
	// Label is the end-user name, already localised by the provider.
	Label string
	// Description is one short sentence shown in the picker.
	Description string
}

// ModeProvider is implemented by an extension that offers named modes. When at
// least one loaded provider returns modes, the host's chat surfaces show a mode
// picker (labels and descriptions only) in place of the model picker, so the
// user chooses how the agent works without learning which model serves it.
type ModeProvider interface {
	Extension
	// Modes returns the modes the current user may pick and the id of the
	// default one ("" means the first). It is called on the UI path, so it
	// must be cheap and must not block.
	Modes(ctx context.Context) (modes []Mode, defaultID string)
}

// ProviderRequestDecorator is implemented by extensions that add headers to
// outgoing provider requests.
//
// DecorateProviderRequest is called once per HTTP request, on the goroutine
// making it, with that request's context. It must be cheap and must not block:
// it sits directly in front of a network call the user is waiting on.
//
// The returned map is a set of header names and values to add. The host
// applies them defensively:
//
//   - Security-relevant and transport-owned headers are never replaceable. A
//     decorator cannot set or overwrite the credential headers, the cookie
//     headers, the provider's own protocol headers, or the framing headers;
//     entries naming one are dropped and logged. This is enforced by the host
//     rather than promised by the contract, because a contract is not a
//     boundary.
//   - An empty name, or an error, means "add nothing to this request". An
//     error is logged and the request proceeds unchanged; it never fails the
//     call, because an optional capability must not be able to break the
//     host's ability to talk to its provider.
//
// With no decorator registered the host sends exactly the bytes it sent
// before this capability existed.
type ProviderRequestDecorator interface {
	Extension
	DecorateProviderRequest(ctx context.Context, req ProviderRequest) (map[string]string, error)
}
