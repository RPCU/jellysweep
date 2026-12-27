package static

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCacheHeaders(t *testing.T) {
	name := "dist/style.css"
	version := versions()[name]
	require.Len(t, version, 12)
	require.Equal(t, "/static/dist/style.css?v="+version, URL(name))

	h := http.Header{}
	SetCacheHeaders(h, "/"+name, version)
	require.Contains(t, h.Get("Cache-Control"), "immutable")

	// An old or missing version must never be kept for good.
	for _, v := range []string{"", "old"} {
		h = http.Header{}
		SetCacheHeaders(h, "/"+name, v)
		require.Equal(t, "no-cache", h.Get("Cache-Control"))
		require.NotEmpty(t, h.Get("ETag"))
	}
	h = http.Header{}
	SetCacheHeaders(h, "/missing.js", "")
	require.Empty(t, h)
}
