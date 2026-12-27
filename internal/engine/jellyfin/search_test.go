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

// Federation plugins put other servers' titles into our libraries as links.
func TestOtherServersTitlesAreIgnored(t *testing.T) {
	client, server := newTestClient(t)
	server.JSON("GET /Library/MediaFolders", queryResult([]jellyfinAPI.BaseItemDto{
		item("lib-movies", "Movies", jellyfinAPI.BASEITEMKIND_COLLECTION_FOLDER),
	}, 1))
	server.JSON("GET /Library/VirtualFolders", []jellyfinAPI.VirtualFolderInfo{virtualFolder("Movies", "/media/movies")})
	server.Handle("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		local := func(id string) jellyfinAPI.BaseItemDto {
			dto := item(id, id, jellyfinAPI.BASEITEMKIND_MOVIE)
			dto.SetPath("/media/movies/" + id + ".mkv")
			dto.SetLocationType(jellyfinAPI.LOCATIONTYPE_FILE_SYSTEM)
			return dto
		}
		remote := item("theirs", "theirs", jellyfinAPI.BASEITEMKIND_MOVIE)
		remote.SetPath("msfp://paired/movie/tmdb/949")
		linked := item("linked", "linked", jellyfinAPI.BASEITEMKIND_MOVIE) // no path in the answer
		linked.SetLocationType(jellyfinAPI.LOCATIONTYPE_REMOTE)
		if r.URL.Query().Get("ids") == "theirs" {
			httptestutil.WriteJSON(t, w, queryResult([]jellyfinAPI.BaseItemDto{remote}, 1))
			return
		}
		httptestutil.WriteJSON(t, w, queryResult([]jellyfinAPI.BaseItemDto{local("a"), remote, local("b"), linked, local("c")}, 5))
	})

	all, err := client.GetJellyfinItems(t.Context())
	require.NoError(t, err)
	require.Len(t, all, 3)

	page, total, err := client.BrowseItems(t.Context(), BrowseOptions{Library: "Movies", Offset: 1, Limit: 2})
	require.NoError(t, err)
	require.EqualValues(t, 3, total, "the count leaves them out too")
	require.Len(t, page, 2, "a page is full even when some titles are left out")
	require.Equal(t, "b", page[0].GetId())
	require.Equal(t, "c", page[1].GetId())

	page, _, err = client.BrowseItems(t.Context(), BrowseOptions{Library: "Movies", Offset: 24, Limit: 24})
	require.NoError(t, err)
	require.Empty(t, page)

	got, err := client.GetLibraryItem(t.Context(), "theirs")
	require.NoError(t, err)
	require.Nil(t, got, "nobody can ask to delete or keep it")
}
