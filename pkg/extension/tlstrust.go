package extension

// TLS trust capability: how an extension adds certificate authorities the
// host's outbound HTTPS connections trust.
//
// An organisation that serves its own endpoints behind a private CA (an
// internal ACME, a reverse proxy's local CA, a TLS-inspecting corporate proxy)
// has to make every client trust that CA. Installing it in each machine's
// system store is the usual answer and the one that goes stale: the CA is
// rotated, or a laptop is set up without it, and every model call fails with
// "certificate signed by unknown authority". An extension that already knows
// the CA (because the organisation's configuration delivers it) can supply it
// instead.
//
// The certificates are added to the system roots, never instead of them, and
// verification is otherwise unchanged: the chain must reach a trusted root and
// the certificate must name the host being dialled.

// TLSTrustProvider supplies PEM-encoded CA certificates for the host's
// outbound HTTPS connections, in addition to the system roots.
//
// The host asks on every new TLS connection, so the answer may change while
// the host runs (a CA delivered or rotated by a policy update takes effect on
// the next connection) and TrustedCAs must be fast: it should return memory,
// never do I/O. An empty answer adds nothing.
//
// The host installs the trust only when at least one loaded extension provides
// it, so a host without such an extension verifies exactly as before. It
// covers the clients that use the standard library's default transport,
// which includes the host's model providers and embedders.
type TLSTrustProvider interface {
	Extension
	TrustedCAs() []byte
}
