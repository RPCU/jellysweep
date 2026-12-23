package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jon4hz/jellysweep/internal/config"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine/arr"
	"github.com/jon4hz/jellysweep/internal/notify/discord"
	"github.com/stretchr/testify/require"
)

func (h *harness) requestDeletion(m *mediaRef, isAdmin bool) (bool, error) {
	h.t.Helper()
	userID, username := h.user.ID, h.user.Username
	if isAdmin {
		userID, username = h.admin.ID, h.admin.Username
	}
	return h.e.RequestDeletion(h.t.Context(), m.jellyfinID, userID, username, isAdmin)
}

func (h *harness) deletionRequest(m *mediaRef) database.DeletionRequest {
	h.t.Helper()
	var request database.DeletionRequest
	require.NoError(h.t, h.gdb.Where("jellyfin_id = ?", m.jellyfinID).Order("id DESC").First(&request).Error)
	return request
}

// A protected-by-tag item is never picked up by the filters, but an approved
// deletion request queues it with the library's regular cleanup delay. Streams
// and exclude tags do not dequeue it, and it is deleted once the delay passes.
func TestDeletionRequestApprovedQueuedAndDeleted(t *testing.T) {
	h := newHarness(t)
	h.cfg.Libraries["Movies"].Filter.ExcludeTags = []string{"keep"}
	movie := h.addMovie("Watched Movie", withArrTags("keep"))

	h.mustRunCleanup()
	h.assertNotMarked(movie)

	autoApproved, err := h.requestDeletion(movie, false)
	require.NoError(t, err)
	require.False(t, autoApproved)

	_, err = h.requestDeletion(movie, false)
	require.ErrorIs(t, err, ErrDeletionAlreadyRequested)

	// Pending requests are not queued.
	h.mustRunCleanup()
	h.assertNotMarked(movie)

	request := h.deletionRequest(movie)
	require.NoError(t, h.e.HandleDeletionRequest(t.Context(), h.admin.ID, request.ID, true))
	require.ErrorIs(t, h.e.HandleDeletionRequest(t.Context(), h.admin.ID, request.ID, false), ErrDeletionRequestNotPending)

	h.stream(movie, time.Now())
	h.mustRunCleanup()
	row := h.assertMarked(movie)
	require.True(t, row.UserRequested)
	delay := time.Duration(h.cfg.GetLibraryConfig("Movies").GetCleanupDelay()) * 24 * time.Hour
	require.WithinDuration(t, time.Now().Add(delay), row.DefaultDeleteAt, time.Minute,
		"requested items wait the library's cleanup delay")
	h.assertHistory(movie, database.HistoryEventDeletionRequested)

	request = h.deletionRequest(movie)
	require.Equal(t, database.RequestStatusQueued, request.Status)
	require.NotNil(t, request.MediaID)
	require.Equal(t, row.ID, *request.MediaID)

	_, err = h.requestDeletion(movie, false)
	require.ErrorIs(t, err, ErrAlreadyScheduled)

	// Still queued after another run, despite the stream and the exclude tag.
	h.mustRunCleanup()
	h.assertMarked(movie)
	h.assertNotDeletedAnywhere(movie)

	h.elapseDeleteDelay(movie)
	h.mustRunCleanup()
	h.assertDeletedEverywhere(movie)
}

func TestDeletionRequestDenied(t *testing.T) {
	h := newHarness(t)
	h.cfg.Libraries["Movies"].Filter.ExcludeTags = []string{"keep"}
	movie := h.addMovie("Kept Movie", withArrTags("keep"))

	_, err := h.requestDeletion(movie, false)
	require.NoError(t, err)
	request := h.deletionRequest(movie)
	require.NoError(t, h.e.HandleDeletionRequest(t.Context(), h.admin.ID, request.ID, false))

	h.mustRunCleanup()
	h.assertNotMarked(movie)
	require.Equal(t, database.RequestStatusDenied, h.deletionRequest(movie).Status)

	// A denied request can be asked again.
	_, err = h.requestDeletion(movie, false)
	require.NoError(t, err)
}

func TestDeletionRequestByAdminIsAutoApproved(t *testing.T) {
	h := newHarness(t)
	h.cfg.Libraries["TV"].Filter.ExcludeTags = []string{"ongoing"}
	series := h.addSeries("Admin Series", withArrTags("ongoing"))

	autoApproved, err := h.requestDeletion(series, true)
	require.NoError(t, err)
	require.True(t, autoApproved)

	h.mustRunCleanup()
	require.True(t, h.assertMarked(series).UserRequested)
}

// Every new deletion request, from users and admins, is posted to Discord.
// Rejected requests are not.
func TestDeletionRequestNotifiesDiscord(t *testing.T) {
	var titles []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Embeds []struct {
				Title string `json:"title"`
			} `json:"embeds"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&p))
		titles = append(titles, p.Embeds[0].Title)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	h := newHarness(t)
	h.e.discord = discord.NewClient(&config.DiscordConfig{WebhookURL: srv.URL, Timeout: 5}, "")
	movie := h.addMovie("Requested Movie")
	series := h.addSeries("Admin Series")

	_, err := h.requestDeletion(movie, false)
	require.NoError(t, err)
	_, err = h.requestDeletion(movie, false)
	require.ErrorIs(t, err, ErrDeletionAlreadyRequested)
	_, err = h.requestDeletion(series, true)
	require.NoError(t, err)

	require.Len(t, titles, 2)
	require.Contains(t, titles[0], "Requested Movie")
	require.Contains(t, titles[1], "Admin Series")
}

// An item already picked up by the filters keeps its date but becomes sticky.
func TestDeletionRequestForItemQueuedByFilters(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Old Movie")
	h.mustRunCleanup()
	before := h.assertMarked(movie)

	_, err := h.requestDeletion(movie, false)
	require.ErrorIs(t, err, ErrAlreadyScheduled)

	// Approved while the item was not queued yet, then the filters picked it up.
	require.NoError(t, h.db.CreateDeletionRequest(t.Context(), &database.DeletionRequest{
		JellyfinID: movie.jellyfinID, Title: movie.title, UserID: h.user.ID, Status: database.RequestStatusApproved,
	}))
	h.stream(movie, time.Now())
	h.mustRunCleanup()
	after := h.assertMarked(movie)
	require.Equal(t, before.ID, after.ID)
	require.True(t, after.UserRequested)
	require.Equal(t, database.RequestStatusQueued, h.deletionRequest(movie).Status)
}

func TestDeletionRequestItemMissingInArr(t *testing.T) {
	h := newHarness(t)
	h.addJellyfinItem("jf-orphan", "Orphan Movie", "Movies")
	orphan := &mediaRef{jellyfinID: "jf-orphan", title: "Orphan Movie", mediaType: database.MediaTypeMovie}

	autoApproved, err := h.requestDeletion(orphan, true)
	require.NoError(t, err)
	require.True(t, autoApproved)

	h.mustRunCleanup()
	h.assertNotMarked(orphan)
	require.Equal(t, database.RequestStatusUnavailable, h.deletionRequest(orphan).Status)
}

func TestDeletionRequestUnknownItem(t *testing.T) {
	h := newHarness(t)
	_, err := h.e.RequestDeletion(t.Context(), "does-not-exist", h.user.ID, h.user.Username, false)
	require.ErrorIs(t, err, ErrItemNotInLibrary)
}

func TestBrowseLibrary(t *testing.T) {
	h := newHarness(t)
	h.cfg.Libraries["Movies"].Filter.ExcludeTags = []string{"keep"}
	queued := h.addMovie("Alpha Queued")
	requested := h.addMovie("Alpha Requested", withArrTags("keep"))
	h.addMovie("Beta Other", withArrTags("keep"))
	show := h.addSeries("Gamma Show", withArrTags("keep"))
	h.cfg.Libraries["TV"].Filter.ExcludeTags = []string{"keep"}
	h.mustRunCleanup()

	_, err := h.requestDeletion(requested, false)
	require.NoError(t, err)
	watched := time.Now().Add(-48 * time.Hour)
	h.stream(show, watched)

	page, err := h.e.BrowseLibrary(t.Context(), LibraryQuery{Query: "alpha"})
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	require.Equal(t, 1, page.Page)
	require.Equal(t, []string{"Movies", "TV"}, page.Libraries)
	byID := map[string]LibraryItem{}
	for _, item := range page.Items {
		byID[item.JellyfinID] = item
	}
	require.True(t, byID[queued.jellyfinID].Scheduled)
	require.NotNil(t, byID[queued.jellyfinID].DeleteAt)
	require.False(t, byID[queued.jellyfinID].Requested)
	require.True(t, byID[requested.jellyfinID].Requested)
	require.False(t, byID[requested.jellyfinID].Scheduled)
	require.Equal(t, "Movies", byID[requested.jellyfinID].LibraryName)

	// Browsing one library without a search, with the last stream filled in.
	page, err = h.e.BrowseLibrary(t.Context(), LibraryQuery{Library: "TV"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, show.jellyfinID, page.Items[0].JellyfinID)
	require.NotNil(t, page.Items[0].LastPlayed)
	require.WithinDuration(t, watched, *page.Items[0].LastPlayed, time.Second)

	// Paging past the end returns no items but keeps the total.
	page, err = h.e.BrowseLibrary(t.Context(), LibraryQuery{Page: 2})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Equal(t, 4, page.Total)
}

func withMovieSize(bytes int64) mediaOpt {
	return func(item *arr.MediaItem) { item.MovieResource.SetSizeOnDisk(bytes) }
}

func withSeriesSize(bytes int64) mediaOpt {
	return func(item *arr.MediaItem) {
		stats := item.SeriesResource.GetStatistics()
		stats.SetSizeOnDisk(bytes)
		item.SeriesResource.SetStatistics(stats)
	}
}

// Sorting by size orders every library by size on disk, largest first, with
// series sizes from Sonarr, and pages, filters and searches like the others.
func TestBrowseLibraryBySize(t *testing.T) {
	h := newHarness(t)
	small := h.addMovie("Small Movie", withMovieSize(1<<30))
	big := h.addMovie("Big Movie", withMovieSize(40<<30))
	show := h.addSeries("Medium Show", withSeriesSize(12<<30))
	h.addJellyfinItem("jf-unmanaged", "Zed Unmanaged", "Movies") // no arr, no size

	page, err := h.e.BrowseLibrary(t.Context(), LibraryQuery{Sort: "size"})
	require.NoError(t, err)
	require.Equal(t, 4, page.Total)
	ids := make([]string, len(page.Items))
	for i, item := range page.Items {
		ids[i] = item.JellyfinID
	}
	require.Equal(t, []string{big.jellyfinID, show.jellyfinID, small.jellyfinID, "jf-unmanaged"}, ids)
	require.Equal(t, int64(12<<30), page.Items[1].FileSize)

	// Library filter and search.
	page, err = h.e.BrowseLibrary(t.Context(), LibraryQuery{Sort: "size", Library: "Movies", Query: "movie"})
	require.NoError(t, err)
	require.Equal(t, 2, page.Total)
	require.Equal(t, big.jellyfinID, page.Items[0].JellyfinID)

	// Other sorts carry series sizes too.
	page, err = h.e.BrowseLibrary(t.Context(), LibraryQuery{Library: "TV"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, int64(12<<30), page.Items[0].FileSize)

	// Past the end: no items, same total.
	page, err = h.e.BrowseLibrary(t.Context(), LibraryQuery{Sort: "size", Page: 2})
	require.NoError(t, err)
	require.Empty(t, page.Items)
	require.Equal(t, 4, page.Total)
}
