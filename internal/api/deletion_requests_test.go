package api_test

import (
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/httptestutil"
	jellyfinAPI "github.com/sj14/jellyfin-go/api"
	"github.com/stretchr/testify/require"
)

// withLibrary makes the fake Jellyfin serve a "Movies" library holding the
// given titles, with IDs "jf-<title>". It answers searches and ID lookups.
func (f *fixture) withLibrary(titles ...string) {
	f.jellyfin.Handle("GET /Library/MediaFolders", func(w http.ResponseWriter, _ *http.Request) {
		folder := jellyfinAPI.NewBaseItemDto()
		folder.SetId("lib-movies")
		folder.SetName("Movies")
		result := jellyfinAPI.NewBaseItemDtoQueryResult()
		result.SetItems([]jellyfinAPI.BaseItemDto{*folder})
		httptestutil.WriteJSON(f.t, w, result)
	})
	f.jellyfin.Handle("GET /Library/VirtualFolders", func(w http.ResponseWriter, _ *http.Request) {
		folder := jellyfinAPI.NewVirtualFolderInfo()
		folder.SetName("Movies")
		folder.SetLocations([]string{"/movies"})
		httptestutil.WriteJSON(f.t, w, []jellyfinAPI.VirtualFolderInfo{*folder})
	})
	f.jellyfin.Handle("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		query := strings.ToLower(r.URL.Query().Get("searchTerm"))
		ids := r.URL.Query().Get("ids")
		var items []jellyfinAPI.BaseItemDto
		for _, title := range titles {
			id := "jf-" + title
			if ids == id || (ids == "" && strings.Contains(strings.ToLower(title), query)) {
				item := jellyfinAPI.NewBaseItemDto()
				item.SetId(id)
				item.SetName(title)
				item.SetType(jellyfinAPI.BASEITEMKIND_MOVIE)
				item.SetProductionYear(2001)
				item.SetPath("/movies/" + title + ".mkv")
				items = append(items, *item)
			}
		}
		result := jellyfinAPI.NewBaseItemDtoQueryResult()
		result.SetItems(items)
		result.SetTotalRecordCount(int32(len(items)))
		httptestutil.WriteJSON(f.t, w, result)
	})
}

func TestDeletionRequestFlowOverRealRoutes(t *testing.T) {
	f := newFixture(t)
	f.withLibrary("Old Movie", "Other Film")
	alice := f.loggedIn("alice")
	admin := f.loggedIn("admin")

	resp, body := alice.get("/api/library/items")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	page := body["page"].(map[string]any)
	require.Len(t, page["items"], 2, "browsing without a search lists the library")
	require.Equal(t, []any{"Movies"}, page["libraries"])

	resp, body = alice.get("/api/library/items?q=old&library=Movies&sort=title")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	results := body["page"].(map[string]any)["items"].([]any)
	require.Len(t, results, 1)
	result := results[0].(map[string]any)
	require.Equal(t, "jf-Old Movie", result["jellyfinId"])
	require.Equal(t, "Movies", result["libraryName"])
	require.Equal(t, false, result["requested"])

	resp, body = alice.postJSON("/api/library/jf-Old%20Movie/request-delete", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, false, body["autoApproved"])

	resp, _ = alice.postJSON("/api/library/jf-Old%20Movie/request-delete", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	resp, _ = alice.postJSON("/api/library/jf-missing/request-delete", nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	resp, body = alice.get("/api/deletion-requests")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	mine := body["requests"].([]any)
	require.Len(t, mine, 1)
	require.Equal(t, "pending", mine[0].(map[string]any)["status"])
	require.NotContains(t, mine[0].(map[string]any), "username")

	resp, _ = alice.get("/admin/api/deletion-requests")
	require.NotEqual(t, http.StatusOK, resp.StatusCode, "the admin list is admin-only")

	resp, body = admin.get("/admin/api/deletion-requests")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	pending := body["requests"].([]any)
	require.Len(t, pending, 1)
	request := pending[0].(map[string]any)
	require.Equal(t, "alice", request["username"])
	id := mediaPath(uint(request["id"].(float64)))

	resp, _ = admin.postJSON("/admin/api/deletion-requests/"+id+"/accept", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	resp, _ = admin.postJSON("/admin/api/deletion-requests/"+id+"/decline", nil)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "a decided request cannot be decided again")

	resp, body = admin.get("/admin/api/deletion-requests")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Empty(t, body["requests"])
	recent := body["recent"].([]any)
	require.Len(t, recent, 1, "decided requests stay visible to admins")
	require.Equal(t, "approved", recent[0].(map[string]any)["status"])
	require.Equal(t, "alice", recent[0].(map[string]any)["username"])

	got, err := f.db.GetDeletionRequestByID(t.Context(), uint(request["id"].(float64)))
	require.NoError(t, err)
	require.Equal(t, database.RequestStatusApproved, got.Status)

	// Admin requests skip the review.
	resp, body = admin.postJSON("/api/library/jf-Other%20Film/request-delete", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, true, body["autoApproved"])

	// Posters come from Jellyfin through the image cache; only Jellyfin IDs are accepted.
	resp, _ = alice.get("/api/library/not-a-jellyfin-id/image")
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	const posterID = "0123456789abcdef0123456789abcdef"
	f.jellyfin.Handle("GET /Items/"+posterID+"/Images/Primary", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		require.NoError(t, png.Encode(w, image.NewRGBA(image.Rect(0, 0, 4, 6))))
	})
	resp, _ = alice.get("/api/library/" + posterID + "/image")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "image/")

	// Both pages render the new UI.
	_, html := alice.getHTML("/")
	require.Contains(t, html, "deletion-search-input")
	_, html = admin.getHTML("/admin")
	require.Contains(t, html, "admin-deletion-requests")
}

func TestDeletionRequestFromJellyfin(t *testing.T) {
	f := newFixture(t)
	f.withLibrary("Old Movie", "Other Film")
	plugin, alice := f.anonymous(), f.loggedIn("alice")
	ask := func(title string, body map[string]any, headers ...string) (*http.Response, map[string]any) {
		return plugin.postJSON("/plugin/library/jf-"+title+"/request-delete", body, headers...)
	}

	resp, _ := ask("Old%20Movie", map[string]any{"username": "alice"})
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	resp, _ = ask("Old%20Movie", map[string]any{"username": " "}, "X-API-Key", pluginAPIKey)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	resp, _ = ask("Unknown", map[string]any{"username": "alice"}, "X-API-Key", pluginAPIKey)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	resp, body := ask("Old%20Movie", map[string]any{"username": "alice"}, "X-API-Key", pluginAPIKey)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, false, body["autoApproved"], "an admin decides")
	_, body = alice.get("/api/deletion-requests")
	require.Len(t, body["requests"], 1, "it is among the person's own requests")

	resp, _ = ask("Old%20Movie", map[string]any{"username": "bob"}, "X-API-Key", pluginAPIKey)
	require.Equal(t, http.StatusConflict, resp.StatusCode)

	// Someone who never opened Jellysweep, and is a Jellyfin administrator.
	resp, body = ask("Other%20Film", map[string]any{"username": "carol", "is_admin": true}, "X-API-Key", pluginAPIKey)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, true, body["autoApproved"])
}
