package extension

import (
	"context"
	"testing"
)

func TestTurnMetadataRoundTrip(t *testing.T) {
	src := map[string]string{"a.example/k": "v", "": "dropped"}
	ctx := WithTurnMetadata(context.Background(), src)

	got := TurnMetadata(ctx)
	if len(got) != 1 || got["a.example/k"] != "v" {
		t.Fatalf("metadata = %v, want only a.example/k=v", got)
	}

	// The host's copy is isolated from the caller's map and from readers.
	src["a.example/k"] = "changed"
	got["a.example/k"] = "tampered"
	if again := TurnMetadata(ctx)["a.example/k"]; again != "v" {
		t.Errorf("metadata leaked a mutation: %q", again)
	}
}

func TestTurnMetadataAbsent(t *testing.T) {
	ctx := context.Background()
	if WithTurnMetadata(ctx, nil) != ctx {
		t.Error("an empty map must leave the context unchanged")
	}
	if WithTurnMetadata(ctx, map[string]string{"": "x"}) != ctx {
		t.Error("a map of empty keys must leave the context unchanged")
	}
	if TurnMetadata(ctx) != nil {
		t.Error("a plain context has no turn metadata")
	}
	if TurnMetadata(nil) != nil { //nolint:staticcheck // nil context is part of the contract
		t.Error("a nil context has no turn metadata")
	}
}

func TestCommandSessionRoundTrip(t *testing.T) {
	ctx := WithCommandSession(context.Background(), "s-1")
	if got := CommandSession(ctx); got != "s-1" {
		t.Errorf("CommandSession = %q, want s-1", got)
	}
	// The innermost value wins: a host that re-wraps names the new session.
	if got := CommandSession(WithCommandSession(ctx, "s-2")); got != "s-2" {
		t.Errorf("re-wrapped CommandSession = %q, want s-2", got)
	}
}

func TestCommandSessionAbsent(t *testing.T) {
	if got := CommandSession(context.Background()); got != "" {
		t.Errorf("CommandSession of a bare context = %q", got)
	}
	//nolint:staticcheck // a nil context must not panic
	if got := CommandSession(nil); got != "" {
		t.Errorf("CommandSession(nil) = %q", got)
	}
	ctx := context.Background()
	if WithCommandSession(ctx, "") != ctx {
		t.Error("an empty session id must leave the context unchanged")
	}
}
