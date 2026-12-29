package conclusion

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/digiogithub/pando/pkg/mesnada/models"
)

func TestNewMemoryRefResolver_NilLookup(t *testing.T) {
	if NewMemoryRefResolver(nil) != nil {
		t.Fatal("nil lookup must yield a nil resolver")
	}
}

func TestNewMemoryRefResolver_Renders(t *testing.T) {
	long := strings.Repeat("x", 200)
	store := map[string]string{
		"doc/a.md":  "\n\n## Heading A\nbody",
		"key.empty": "   \n\n",
		"doc/long":  long,
	}
	res := NewMemoryRefResolver(func(ref string) (string, bool, error) {
		switch ref {
		case "boom":
			return "", false, errors.New("db locked")
		case "panic":
			panic("bad")
		}
		c, ok := store[ref]
		return c, ok, nil
	})
	cases := map[string]string{
		"doc/a.md":  "doc/a.md (Heading A)",
		"key.empty": "key.empty (found)",
		"gone":      "gone (missing)",
		"boom":      "boom (unresolved)",
		"panic":     "panic (unresolved)",
		"":          "",
	}
	for in, want := range cases {
		if got := res(in); got != want {
			t.Errorf("res(%q) = %q, want %q", in, got, want)
		}
	}
	got := res("doc/long")
	title := strings.TrimSuffix(strings.TrimPrefix(got, "doc/long ("), ")")
	if n := len([]rune(title)); n != maxMemoryTitleRunes || !strings.HasSuffix(title, "…") {
		t.Fatalf("long title not capped: %d runes %q", n, title)
	}
}

func TestNewMemoryRefResolver_BoundedLookups(t *testing.T) {
	calls := 0
	res := NewMemoryRefResolver(func(ref string) (string, bool, error) {
		calls++
		return "t", true, nil
	})
	for i := 0; i < maxResolvedMemoryRefs+5; i++ {
		ref := fmt.Sprintf("k%d", i)
		got := res(ref)
		if i >= maxResolvedMemoryRefs && got != ref {
			t.Fatalf("ref beyond cap must render bare, got %q", got)
		}
	}
	if calls != maxResolvedMemoryRefs {
		t.Fatalf("lookups = %d, want %d", calls, maxResolvedMemoryRefs)
	}
}

func TestFormatForParent_MemoryResolverWired(t *testing.T) {
	opts := &ResolveOptions{Memory: NewMemoryRefResolver(func(ref string) (string, bool, error) {
		if ref == "k1" {
			return "Title one", true, nil
		}
		return "", false, nil
	})}
	task := &models.Task{
		ID:         "task-m1",
		Engine:     models.EnginePando,
		Conclusion: &models.Conclusion{Status: "success", Summary: "ok", MemoryRefs: []string{"k1", "k2"}},
	}
	out := FormatForParent(task, opts)
	if !strings.Contains(out, "memory_refs:\n  - k1 (Title one)\n  - k2 (missing)") {
		t.Fatalf("unexpected rendering:\n%s", out)
	}
}
