package message

import "testing"

// A display-only server tool result (provider-executed web search/fetch)
// survives the database part encoding with its marker metadata.
func TestServerToolResultPartsRoundTrip(t *testing.T) {
	in := []ContentPart{ToolResult{
		ToolCallID: "srvtoolu_01",
		Name:       "web_search",
		Content:    "1 result(s):\n- Claude Shannon - Wikipedia — https://en.wikipedia.org/wiki/Claude_Shannon",
		Metadata:   `{"server_tool":true}`,
		Input:      `{"query":"q"}`,
	}}
	raw, err := marshallParts(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := unmarshallParts(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("parts = %d", len(out))
	}
	got, ok := out[0].(ToolResult)
	if !ok {
		t.Fatalf("part type %T", out[0])
	}
	want := in[0].(ToolResult)
	want.Input = "" // not persisted
	if got.ToolCallID != want.ToolCallID || got.Name != want.Name || got.Content != want.Content ||
		got.Metadata != want.Metadata || got.IsError || got.Input != "" {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
}
