package static

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"
	"sync"
)

// versions holds a hash of every embedded file, by its path under /static/.
var versions = sync.OnceValue(func() map[string]string {
	hashes := map[string]string{}
	_ = fs.WalkDir(StaticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := StaticFS.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		hashes[strings.TrimPrefix(path, "static/")] = hex.EncodeToString(sum[:6])
		return nil
	})
	return hashes
})

// URL returns the address of a static file, which changes with its content so
// that browsers can keep it for good.
func URL(name string) string {
	return "/static/" + name + "?v=" + versions()[name]
}

// SetCacheHeaders lets browsers keep the file name: for good at its versioned
// address (fonts have theirs in the file name), else only after asking whether it changed.
func SetCacheHeaders(h http.Header, name, version string) {
	hash, ok := versions()[strings.TrimPrefix(name, "/")]
	if !ok {
		return
	}
	h.Set("ETag", `"`+hash+`"`)
	if version == hash || strings.HasPrefix(strings.TrimPrefix(name, "/"), "fonts/inter-") {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
}
