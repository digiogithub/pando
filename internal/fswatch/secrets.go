package fswatch

import (
	"path/filepath"
	"strings"

	"github.com/digiogithub/pando/pkg/product"
)

// secretStems and secretExts name the usual credential files, such as
// secrets.yaml. Source code and documentation about secrets is not one.
var (
	secretStems = map[string]bool{"secret": true, "secrets": true, "credential": true, "credentials": true}
	secretExts  = map[string]bool{".toml": true, ".yaml": true, ".yml": true, ".json": true, ".txt": true, ".ini": true}
)

// IsSecretFile reports whether path is a file that usually holds keys: the
// config file of this program, in any format and anywhere, an .env file, or a
// credentials file. Those are never indexed, since indexing sends the text to
// the embedding provider and lets searches return it.
func IsSecretFile(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	dir := strings.ToLower(filepath.ToSlash(filepath.Dir(path)))
	for _, name := range []string{"pando", strings.ToLower(product.Name())} {
		if strings.HasPrefix(base, "."+name+".") ||
			strings.HasPrefix(base, "config.") && strings.HasSuffix(dir, ".config/"+name) {
			return true
		}
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") {
		return true
	}
	stem, _, _ := strings.Cut(base, ".")
	return secretStems[stem] && secretExts[filepath.Ext(base)]
}
