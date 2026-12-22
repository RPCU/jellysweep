package jellyfin

import (
	"net/http"
	"testing"

	jellyfinAPI "github.com/sj14/jellyfin-go/api"
	"github.com/stretchr/testify/require"

	"github.com/jon4hz/jellysweep/internal/httptestutil"
)

func virtualFolder(name string, locations ...string) jellyfinAPI.VirtualFolderInfo {
	folder := jellyfinAPI.NewVirtualFolderInfo()
	folder.SetName(name)
	folder.SetLocations(locations)
	return *folder
}

// Jellyfin ignores ParentId when Ids is set and an item's ancestors do not
// include its library: the library must come from the item's path.
func TestGetLibraryItemResolvesLibraryFromPath(t *testing.T) {
	client, server := newTestClient(t)
	server.Handle("GET /Library/VirtualFolders", func(w http.ResponseWriter, _ *http.Request) {
		httptestutil.WriteJSON(t, w, []jellyfinAPI.VirtualFolderInfo{
			virtualFolder("TV", "/media/tvshows"),
			virtualFolder("Movies", "/media/movies/"),
			virtualFolder("Music", "/media/music"),
		})
	})
	server.Handle("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		var items []jellyfinAPI.BaseItemDto
		add := func(id, name, path string) {
			dto := item(id, name, jellyfinAPI.BASEITEMKIND_MOVIE)
			dto.SetPath(path)
			items = append(items, dto)
		}
		switch r.URL.Query().Get("ids") {
		case "movie-1":
			add("movie-1", "Ferrari", "/media/movies/Ferrari (2023)/Ferrari.mkv")
		case "movie-2":
			add("movie-2", "Prefix Trap", "/media/movies-old/Trap.mkv")
		case "song-1":
			add("song-1", "Song", "/media/music/song.flac")
		}
		httptestutil.WriteJSON(t, w, queryResult(items, int32(len(items))))
	})

	got, err := client.GetLibraryItem(t.Context(), "movie-1")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, "Movies", got.ParentLibraryName)
	require.Equal(t, "Ferrari", got.GetName())

	got, err = client.GetLibraryItem(t.Context(), "movie-2")
	require.NoError(t, err)
	require.Nil(t, got, "a sibling folder sharing a name prefix is not the library")

	got, err = client.GetLibraryItem(t.Context(), "song-1")
	require.NoError(t, err)
	require.Nil(t, got, "items in a disabled library cannot be requested")

	got, err = client.GetLibraryItem(t.Context(), "missing")
	require.NoError(t, err)
	require.Nil(t, got)
}
