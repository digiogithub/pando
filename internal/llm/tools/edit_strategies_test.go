package tools

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestEditStrategies_PreserveOriginalBytes(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		old      string
		new      string
		want     string
		strategy string
	}{
		{
			name:     "reproduced whitespace case",
			content:  "first   \nsecond\nfoo()  \nbar()\n",
			old:      "foo()\nbar()",
			new:      "baz()",
			want:     "first   \nsecond\nbaz()\n",
			strategy: "line-trimmed",
		},
		{
			name:     "reproduced case via whitespace-normalised",
			content:  "first   \nsecond\nfoo()  \nbar()\n",
			old:      "foo( )\nbar()",
			new:      "baz()",
			want:     "first   \nsecond\nfoo()  \nbar()\n", // "foo( )" != "foo()" even collapsed: no match
			strategy: "",
		},
		{
			name:     "exact keeps everything else",
			content:  "a  \r\n\tbé\r\nc\n",
			old:      "bé",
			new:      "X",
			want:     "a  \r\n\tX\r\nc\n",
			strategy: "exact",
		},
		{
			name:     "quote normalised with unicode before match",
			content:  "café — x = “hello”;\ntail  \n",
			old:      "x = \"hello\";",
			new:      "x = \"bye\";",
			want:     "café — x = \"bye\";\ntail  \n",
			strategy: "quote-normalized",
		},
		{
			name:     "quote normalised ellipsis spans whole rune",
			content:  "say(“wait…”)\nnext\n",
			old:      "say(\"wait...\")",
			new:      "say(\"ok\")",
			want:     "say(\"ok\")\nnext\n",
			strategy: "quote-normalized",
		},
		{
			name:     "line trimmed keeps CRLF and other trailing whitespace",
			content:  "keep  \r\nfoo()\t \r\nbar()\r\nlast \t\r\n",
			old:      "foo()\nbar()",
			new:      "x()\ny()",
			want:     "keep  \r\nx()\r\ny()\r\nlast \t\r\n",
			strategy: "line-trimmed",
		},
		{
			name:     "line trimmed with trailing newline in old_string",
			content:  "a\nfoo()  \nb\n",
			old:      "foo()\n",
			new:      "",
			want:     "a\nb\n",
			strategy: "line-trimmed",
		},
		{
			name:     "indent flex reindents new_string and keeps tabs elsewhere",
			content:  "func f() {\n\tif x {\n\t\treturn 1\n\t}\n}\n",
			old:      "if x {\n\treturn 1\n}",
			new:      "if y {\n\treturn 2\n}",
			want:     "func f() {\n\tif y {\n\t\treturn 2\n\t}\n}\n",
			strategy: "indent-flex",
		},
		{
			name:     "whitespace normalised inner runs",
			content:  "über  \nx  :=   1 +  2\nend\t\n",
			old:      "x := 1 + 2",
			new:      "x := 3",
			want:     "über  \nx := 3\nend\t\n",
			strategy: "whitespace-normalized",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := matchAndReplace(tt.content, tt.old, tt.new)
			if tt.strategy == "" {
				if m.count != 0 {
					t.Fatalf("expected no match, got %d via %s: %q", m.count, m.strategy, m.content)
				}
				return
			}
			if m.count != 1 {
				t.Fatalf("expected 1 match, got %d (strategy %q)", m.count, m.strategy)
			}
			if m.strategy != tt.strategy {
				t.Errorf("strategy = %q, want %q", m.strategy, tt.strategy)
			}
			if m.content != tt.want {
				t.Errorf("content =\n%q\nwant\n%q", m.content, tt.want)
			}
		})
	}
}

func TestEditStrategies_EachStrategySpansAreExact(t *testing.T) {
	// Every span a strategy returns must be a valid range of the original
	// content, and splicing must leave bytes outside it untouched.
	content := "  head \t\r\n“q” … é\n\tfoo  bar\t\n\tbaz()\r\ntail end"
	olds := []string{"\"q\" ...", "foo bar\nbaz()", "foo  bar\nbaz()", "  foo  bar\n  baz()", "tail end"}
	for _, s := range defaultStrategies() {
		for _, old := range olds {
			for _, sp := range s.Find(content, old, "NEW") {
				if sp.start < 0 || sp.end > len(content) || sp.start > sp.end {
					t.Fatalf("%s: invalid span %+v for %q", s.Name(), sp, old)
				}
				if !utf8Boundary(content, sp.start) || !utf8Boundary(content, sp.end) {
					t.Fatalf("%s: span %+v splits a rune for %q", s.Name(), sp, old)
				}
			}
		}
	}
}

func utf8Boundary(s string, i int) bool {
	return i == len(s) || (s[i]&0xC0) != 0x80
}

func TestEditStrategies_Ambiguous(t *testing.T) {
	tests := []struct {
		name, content, old string
		count              int
		lines              []int
	}{
		{"exact", "x = 1\ny = 2\nx = 1\n", "x = 1", 2, []int{1, 3}},
		{"line-trimmed", "a  \nb\na\t\nb \n", "a\nb", 2, []int{1, 3}},
		{"whitespace", "x  =  1\nz\nx = 1\n", "x =   1", 2, []int{1, 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := matchAndReplace(tt.content, tt.old, "N")
			if m.count != tt.count {
				t.Fatalf("count = %d, want %d", m.count, tt.count)
			}
			if m.content != "" {
				t.Fatalf("ambiguous match must not produce content, got %q", m.content)
			}
			msg := ambiguousMatchMessage(m)
			if !strings.Contains(msg, "ambiguous") || !strings.Contains(msg, "matches 2 locations") || !strings.Contains(msg, "lines 1, 3") {
				t.Fatalf("unexpected message: %s", msg)
			}
		})
	}
}

func TestEditStrategies_NoMatchFailsClosed(t *testing.T) {
	tests := []struct{ name, content, old string }{
		{"absent", "alpha\nbeta\n", "gamma"},
		{"blank old", "a\n \nb\n", "\n\n"},
		{"partial ellipsis", "x…y", "x."},
		{"line count differs", "foo() bar()\n", "foo()\nbar()"},
		{"trailing newline at eof without one", "a\nfoo()  ", "foo()\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if m := matchAndReplace(tt.content, tt.old, "N"); m.count != 0 {
				t.Fatalf("expected no match, got %d via %s -> %q", m.count, m.strategy, m.content)
			}
		})
	}
}

// --- Run-level tests (create/delete/replace branches) ---

func TestEditRun_CreateFileDoesNotFallThrough(t *testing.T) {
	wd := setupReadHistory(t)
	p := wd + "/new/created.txt"
	resp := runEdit(t, p, "", "hello\n")
	if resp.IsError {
		t.Fatalf("create reported error: %s", resp.Content)
	}
	if !strings.Contains(resp.Content, "File created") {
		t.Fatalf("unexpected response: %s", resp.Content)
	}
	data, err := os.ReadFile(p)
	if err != nil || string(data) != "hello\n" {
		t.Fatalf("file = %q, %v", data, err)
	}
}

func TestEditRun_DeleteContentDoesNotFallThrough(t *testing.T) {
	wd := setupReadHistory(t)
	p := writeTemp(t, wd, "d.txt", "keep\nremove me\nkeep2\n")
	installSource(viewRead(t, "view", p, "keep\nremove me\nkeep2\n", time.Now().Add(time.Minute)))
	resp := runEdit(t, p, "remove me\n", "")
	if resp.IsError {
		t.Fatalf("delete reported error: %s", resp.Content)
	}
	if !strings.Contains(resp.Content, "Content deleted") {
		t.Fatalf("unexpected response: %s", resp.Content)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "keep\nkeep2\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestEditRun_AmbiguousReported(t *testing.T) {
	wd := setupReadHistory(t)
	p := writeTemp(t, wd, "a.txt", "dup\nx\ndup\n")
	installSource(viewRead(t, "view", p, "dup\nx\ndup\n", time.Now().Add(time.Minute)))
	resp := runEdit(t, p, "dup", "one")
	if !resp.IsError || !strings.Contains(resp.Content, "matches 2 locations") || strings.Contains(resp.Content, "not found") {
		t.Fatalf("expected ambiguity error, got %q", resp.Content)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "dup\nx\ndup\n" {
		t.Fatalf("file modified on ambiguity: %q", data)
	}
}

func TestEditRun_FuzzyReplacePreservesFile(t *testing.T) {
	wd := setupReadHistory(t)
	orig := "first   \nsecond\nfoo()  \nbar()\n"
	p := writeTemp(t, wd, "f.txt", orig)
	installSource(viewRead(t, "view", p, orig, time.Now().Add(time.Minute)))
	resp := runEdit(t, p, "foo()\nbar()", "baz()")
	if resp.IsError {
		t.Fatalf("edit failed: %s", resp.Content)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "first   \nsecond\nbaz()\n" {
		t.Fatalf("file = %q", data)
	}
}
