package kb

import "testing"

type anyConverter struct{ DocumentConverter }

func (anyConverter) IsConvertibleDocument(string) bool { return true }

func TestSecretFilesAreNotDocuments(t *testing.T) {
	for path, want := range map[string]bool{
		"/kb/.pando.json":      false,
		"/kb/credentials.json": false,
		"/kb/report.json":      true,
		"/kb/secrets.md":       true,
	} {
		if got := isIndexableFile(path, anyConverter{}); got != want {
			t.Errorf("isIndexableFile(%q) = %v, want %v", path, got, want)
		}
	}
}
