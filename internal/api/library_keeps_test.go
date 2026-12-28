package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLibraryKeepFlowOverRealRoutes(t *testing.T) {
	f := newFixture(t)
	f.withLibrary("Old Movie", "Other Film")
	alice, bob, admin := f.loggedIn("alice"), f.loggedIn("bob"), f.loggedIn("admin")
	idOf := func(body map[string]any) string {
		return mediaPath(uint(body["requests"].([]any)[0].(map[string]any)["id"].(float64)))
	}

	resp, body := alice.postJSON("/api/library/jf-Old%20Movie/request-keep", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.Equal(t, false, body["autoApproved"])
	resp, _ = bob.postJSON("/api/library/jf-Old%20Movie/request-keep", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	resp, _ = alice.postJSON("/api/library/jf-missing/request-keep", nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	_, body = alice.get("/api/library-keeps")
	id := idOf(body)
	require.NotContains(t, body["requests"].([]any)[0], "username")
	_, body = bob.get("/api/library-keeps")
	require.Empty(t, body["requests"])

	// Someone else's request cannot be canceled, and deciding is admin-only.
	resp, _ = bob.postJSON("/api/library-keeps/"+id+"/cancel", nil)
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	for _, action := range []string{"accept", "forever", "decline", "end"} {
		resp, _ = alice.postJSON("/admin/api/library-keeps/"+id+"/"+action, nil)
		require.NotEqual(t, http.StatusOK, resp.StatusCode, action)
	}
	resp, _ = alice.postJSON("/admin/api/library/jf-Other%20Film/keep-forever", nil)
	require.NotEqual(t, http.StatusOK, resp.StatusCode)
	resp, _ = alice.get("/admin/api/library-keeps")
	require.NotEqual(t, http.StatusOK, resp.StatusCode)

	_, body = admin.get("/admin/api/library-keeps")
	require.Equal(t, id, idOf(body))
	require.Equal(t, "alice", body["requests"].([]any)[0].(map[string]any)["username"])
	resp, _ = admin.postJSON("/admin/api/library-keeps/"+id+"/accept", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)

	_, body = alice.get("/api/library/items?q=old")
	item := body["page"].(map[string]any)["items"].([]any)[0].(map[string]any)
	require.Equal(t, true, item["protected"])
	require.NotEmpty(t, item["protectedUntil"])
	resp, _ = alice.postJSON("/api/library/jf-Old%20Movie/request-delete", nil)
	require.Equal(t, http.StatusConflict, resp.StatusCode)

	resp, _ = admin.postJSON("/admin/api/library-keeps/"+id+"/end", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	resp, _ = admin.postJSON("/admin/api/library-keeps/"+id+"/end", nil)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)

	// Withdrawing a deletion request.
	resp, _ = alice.postJSON("/api/library/jf-Other%20Film/request-delete", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_, body = alice.get("/api/deletion-requests")
	resp, _ = alice.postJSON("/api/deletion-requests/"+idOf(body)+"/cancel", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestKeepAndStatusFromJellyfin(t *testing.T) {
	f := newFixture(t)
	f.withLibrary("Old Movie", "Other Film")
	plugin := f.anonymous()
	key := []string{"X-API-Key", pluginAPIKey}
	status := func(id string) map[string]any {
		resp, body := plugin.get("/plugin/library/"+id, key...)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return body
	}

	resp, _ := plugin.get("/plugin/library/jf-Old%20Movie")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	require.Equal(t, false, status("jf-Old%20Movie")["keepRequested"])

	resp, body := plugin.postJSON("/plugin/library/jf-Old%20Movie/request-keep", map[string]any{"username": "alice"}, key...)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, false, body["autoApproved"])
	require.Equal(t, true, status("jf-Old%20Movie")["keepRequested"])

	resp, body = plugin.postJSON("/plugin/library/jf-Other%20Film/request-keep?forever=1", map[string]any{"username": "root", "is_admin": true}, key...)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, true, body["autoApproved"])
	require.Equal(t, true, status("jf-Other%20Film")["forever"])

	media := f.createMedia(t, "Leaving", 2001)
	leaving := status(media.JellyfinID)
	require.NotNil(t, leaving["deleteAt"])
	require.Equal(t, false, leaving["deletionRequested"])
}

func TestJellyfinTellsPeopleTheAnswer(t *testing.T) {
	f := newFixture(t)
	f.withLibrary("Old Movie", "Other Film")
	alice, admin := f.loggedIn("alice"), f.loggedIn("admin")
	plugin := f.anonymous()
	key := []string{"X-API-Key", pluginAPIKey}
	yours := func(id, who string) any {
		resp, body := plugin.get("/plugin/library/"+id+"?username="+who, key...)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return body["yours"]
	}
	answer := func(wants, status string) map[string]any { return map[string]any{"wants": wants, "status": status} }
	first := func(path string) string {
		_, body := admin.get(path)
		return mediaPath(uint(body["requests"].([]any)[0].(map[string]any)["id"].(float64)))
	}

	require.Nil(t, yours("jf-Old%20Movie", "alice"))
	require.Nil(t, yours("jf-Old%20Movie", "nobody"))

	resp, _ := alice.postJSON("/api/library/jf-Old%20Movie/request-keep", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, answer("keep", "pending"), yours("jf-Old%20Movie", "alice"))
	require.Nil(t, yours("jf-Old%20Movie", "admin"), "someone else's request")
	require.Nil(t, yours("jf-Other%20Film", "alice"), "another title")
	keep := first("/admin/api/library-keeps")
	resp, _ = admin.postJSON("/admin/api/library-keeps/"+keep+"/accept", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, answer("keep", "accepted"), yours("jf-Old%20Movie", "alice"))
	resp, _ = admin.postJSON("/admin/api/library-keeps/"+keep+"/end", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Nil(t, yours("jf-Old%20Movie", "alice"), "the protection was ended")

	resp, _ = alice.postJSON("/api/library/jf-Other%20Film/request-delete", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	resp, _ = admin.postJSON("/admin/api/deletion-requests/"+first("/admin/api/deletion-requests")+"/decline", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, answer("delete", "declined"), yours("jf-Other%20Film", "alice"))

	// The latest request counts.
	resp, _ = alice.postJSON("/api/library/jf-Other%20Film/request-keep", nil)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, answer("keep", "pending"), yours("jf-Other%20Film", "alice"))

	// In the deletion queue, the request lives on the media row.
	media := f.createMedia(t, "Leaving", 2001)
	resp, _ = plugin.postJSON("/plugin/library/"+media.JellyfinID+"/request-keep", map[string]any{"username": "alice"}, key...)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, answer("keep", "pending"), yours(media.JellyfinID, "alice"))
}

func TestJellyfinListsWhatLeavesSoon(t *testing.T) {
	f := newFixture(t)
	plugin := f.anonymous()
	key := []string{"X-API-Key", pluginAPIKey}
	resp, _ := plugin.get("/plugin/leaving")
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)

	soon, later, kept := f.createMedia(t, "Soon", 2001), f.createMedia(t, "Later", 2002), f.createMedia(t, "Kept", 2003)
	ctx := t.Context()
	require.NoError(t, f.db.SetMediaEstimatedDeleteAt(ctx, soon.ID, time.Now().Add(3*24*time.Hour)))
	require.NoError(t, f.db.SetMediaEstimatedDeleteAt(ctx, later.ID, time.Now().Add(40*24*time.Hour)))
	require.NoError(t, f.db.SetMediaEstimatedDeleteAt(ctx, kept.ID, time.Now().Add(24*time.Hour)))
	until := time.Now().Add(90 * 24 * time.Hour)
	require.NoError(t, f.db.SetMediaProtectedUntil(ctx, kept.ID, &until))

	leaving := func() []any {
		resp, body := plugin.get("/plugin/leaving", key...)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return body["titles"].([]any)
	}
	require.Len(t, leaving(), 1)
	first := leaving()[0].(map[string]any)
	require.Equal(t, soon.JellyfinID, first["id"])
	require.Equal(t, false, first["keepRequested"])

	resp, _ = plugin.postJSON("/plugin/library/"+soon.JellyfinID+"/request-keep", map[string]any{"username": "alice"}, key...)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, true, leaving()[0].(map[string]any)["keepRequested"])
}
