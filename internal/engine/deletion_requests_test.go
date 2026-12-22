package engine

import (
	"testing"
	"time"

	"github.com/jon4hz/jellysweep/internal/database"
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

func TestSearchLibrary(t *testing.T) {
	h := newHarness(t)
	h.cfg.Libraries["Movies"].Filter.ExcludeTags = []string{"keep"}
	queued := h.addMovie("Alpha Queued")
	requested := h.addMovie("Alpha Requested", withArrTags("keep"))
	h.addMovie("Beta Other", withArrTags("keep"))
	h.mustRunCleanup()

	_, err := h.requestDeletion(requested, false)
	require.NoError(t, err)

	results, err := h.e.SearchLibrary(t.Context(), "alpha")
	require.NoError(t, err)
	require.Len(t, results, 2)
	byID := map[string]LibrarySearchResult{}
	for _, r := range results {
		byID[r.JellyfinID] = r
	}
	require.True(t, byID[queued.jellyfinID].Scheduled)
	require.NotNil(t, byID[queued.jellyfinID].DeleteAt)
	require.False(t, byID[queued.jellyfinID].Requested)
	require.True(t, byID[requested.jellyfinID].Requested)
	require.False(t, byID[requested.jellyfinID].Scheduled)
	require.Equal(t, "Movies", byID[requested.jellyfinID].LibraryName)

	empty, err := h.e.SearchLibrary(t.Context(), "   ")
	require.NoError(t, err)
	require.Empty(t, empty)
}
