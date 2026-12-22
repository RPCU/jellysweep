package jellyfin

import (
	"net/http"
	"testing"

	"github.com/jon4hz/jellysweep/internal/httptestutil"
	jellyfinAPI "github.com/sj14/jellyfin-go/api"
	"github.com/stretchr/testify/require"
)

func serveFolders(t *testing.T, server *httptestutil.Server) {
	server.Handle("GET /Library/MediaFolders", func(w http.ResponseWriter, _ *http.Request) {
		httptestutil.WriteJSON(t, w, queryResult([]jellyfinAPI.BaseItemDto{
			item("lib-tv", "TV", jellyfinAPI.BASEITEMKIND_COLLECTION_FOLDER),
			item("lib-movies", "Movies", jellyfinAPI.BASEITEMKIND_COLLECTION_FOLDER),
			item("lib-music", "Music", jellyfinAPI.BASEITEMKIND_COLLECTION_FOLDER),
		}, 3))
	})
}

// Jellyfin ignores ParentId when Ids is set: the library must come from the
// item's ancestors, not from the first library queried.
func TestGetLibraryItemResolvesLibraryFromAncestors(t *testing.T) {
	client, server := newTestClient(t)
	serveFolders(t, server)
	server.Handle("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		var items []jellyfinAPI.BaseItemDto
		switch r.URL.Query().Get("ids") {
		case "movie-1":
			items = append(items, item("movie-1", "Ferrari", jellyfinAPI.BASEITEMKIND_MOVIE))
		case "song-1":
			items = append(items, item("song-1", "Song", jellyfinAPI.BASEITEMKIND_MOVIE))
		}
		httptestutil.WriteJSON(t, w, queryResult(items, int32(len(items))))
	})
	server.Handle("GET /Items/movie-1/Ancestors", func(w http.ResponseWriter, _ *http.Request) {
		httptestutil.WriteJSON(t, w, []jellyfinAPI.BaseItemDto{
			item("folder-f", "F", jellyfinAPI.BASEITEMKIND_FOLDER),
			item("lib-movies", "Movies", jellyfinAPI.BASEITEMKIND_COLLECTION_FOLDER),
			item("root", "root", jellyfinAPI.BASEITEMKIND_AGGREGATE_FOLDER),
		})
	})
	server.Handle("GET /Items/song-1/Ancestors", func(w http.ResponseWriter, _ *http.Request) {
		httptestutil.WriteJSON(t, w, []jellyfinAPI.BaseItemDto{
			item("lib-music", "Music", jellyfinAPI.BASEITEMKIND_COLLECTION_FOLDER),
		})
	})

	got, err := client.GetLibraryItem(t.Context(), "movie-1")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "Movies", got.ParentLibraryName)
	require.Equal(t, "Ferrari", got.GetName())

	got, err = client.GetLibraryItem(t.Context(), "song-1")
	require.NoError(t, err)
	require.Nil(t, got, "items in a disabled library cannot be requested")

	got, err = client.GetLibraryItem(t.Context(), "missing")
	require.NoError(t, err)
	require.Nil(t, got)
}
