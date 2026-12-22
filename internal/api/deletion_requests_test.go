package api_test

import (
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
	f.jellyfin.Handle("GET /Items", func(w http.ResponseWriter, r *http.Request) {
		query := strings.ToLower(r.URL.Query().Get("searchTerm"))
		ids := r.URL.Query().Get("ids")
		var items []jellyfinAPI.BaseItemDto
		for _, title := range titles {
			id := "jf-" + title
			if (query != "" && strings.Contains(strings.ToLower(title), query)) || ids == id {
				item := jellyfinAPI.NewBaseItemDto()
				item.SetId(id)
				item.SetName(title)
				item.SetType(jellyfinAPI.BASEITEMKIND_MOVIE)
				item.SetProductionYear(2001)
				items = append(items, *item)
			}
		}
		result := jellyfinAPI.NewBaseItemDtoQueryResult()
		result.SetItems(items)
		httptestutil.WriteJSON(f.t, w, result)
	})
}

func TestDeletionRequestFlowOverRealRoutes(t *testing.T) {
	f := newFixture(t)
	f.withLibrary("Old Movie", "Other Film")
	alice := f.loggedIn("alice")
	admin := f.loggedIn("admin")

	resp, _ := alice.get("/api/library/search?q=o")
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "one-letter searches are refused")

	resp, body := alice.get("/api/library/search?q=old")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	results := body["results"].([]any)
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

	got, err := f.db.GetDeletionRequestByID(t.Context(), uint(request["id"].(float64)))
	require.NoError(t, err)
	require.Equal(t, database.RequestStatusApproved, got.Status)

	// Admin requests skip the review.
	resp, body = admin.postJSON("/api/library/jf-Other%20Film/request-delete", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, true, body["autoApproved"])

	// Both pages render the new UI.
	_, html := alice.getHTML("/")
	require.Contains(t, html, "deletion-search-input")
	_, html = admin.getHTML("/admin")
	require.Contains(t, html, "admin-deletion-requests")
}
