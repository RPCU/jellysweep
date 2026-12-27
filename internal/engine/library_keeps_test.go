package engine

import (
	"testing"
	"time"

	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/samber/lo"
	jellyfinAPI "github.com/sj14/jellyfin-go/api"
	"github.com/stretchr/testify/require"
)

func (h *harness) requestLibraryKeep(m *mediaRef, isAdmin bool) (bool, error) {
	h.t.Helper()
	user := h.user
	if isAdmin {
		user = h.admin
	}
	return h.e.RequestKeep(h.t.Context(), m.jellyfinID, user.ID, user.Username, isAdmin, false)
}

func (h *harness) libraryKeep(m *mediaRef) database.LibraryKeep {
	h.t.Helper()
	var keep database.LibraryKeep
	require.NoError(h.t, h.gdb.Where("title = ?", m.title).Order("id DESC").First(&keep).Error)
	return keep
}

// An approved keep stops the filters from ever queueing the item, until the
// library's protection period is over.
func TestLibraryKeepProtectsUntilItExpires(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Loved Movie")
	other := h.addMovie("Other Movie")

	autoApproved, err := h.requestLibraryKeep(movie, false)
	require.NoError(t, err)
	require.False(t, autoApproved)
	_, err = h.requestLibraryKeep(movie, false)
	require.ErrorIs(t, err, ErrKeepAlreadyRequested)

	keep := h.libraryKeep(movie)
	require.NoError(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, keep.ID, KeepDecisionAccept))
	require.ErrorIs(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, keep.ID, KeepDecisionDecline), ErrKeepNotPending)
	period := time.Duration(h.cfg.GetLibraryConfig("Movies").GetProtectionPeriod()) * 24 * time.Hour
	require.WithinDuration(t, time.Now().Add(period), *h.libraryKeep(movie).ProtectedUntil, time.Minute)

	h.mustRunCleanup()
	h.assertNotMarked(movie)
	h.assertMarked(other)

	_, err = h.requestLibraryKeep(movie, false)
	require.ErrorIs(t, err, ErrItemProtected)
	_, err = h.requestDeletion(movie, true)
	require.ErrorIs(t, err, ErrItemProtected)

	require.NoError(t, h.gdb.Model(&database.LibraryKeep{}).Where("id = ?", keep.ID).
		Update("protected_until", time.Now().Add(-time.Hour)).Error)
	h.mustRunCleanup()
	h.assertMarked(movie)
}

// Replacing a file gives the title a new Jellyfin ID: it stays protected.
func TestLibraryKeepSurvivesNewJellyfinID(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Upgraded Movie")
	h.jf.items[0].SetType(jellyfinAPI.BASEITEMKIND_MOVIE)
	h.jf.items[0].SetProviderIds(map[string]*string{"Tmdb": lo.ToPtr("10001")})
	require.Equal(t, int32(10001), h.radarr.items[movie.arrID].TmdbId)

	autoApproved, err := h.requestLibraryKeep(movie, true)
	require.NoError(t, err)
	require.True(t, autoApproved)

	item := h.radarr.items[movie.arrID]
	item.JellyfinID = "jf-new-file"
	h.radarr.items[movie.arrID] = item
	h.jf.items[0].SetId("jf-new-file")
	movie.jellyfinID = "jf-new-file"

	h.mustRunCleanup()
	h.assertNotMarked(movie)
	page, err := h.e.BrowseLibrary(t.Context(), LibraryQuery{})
	require.NoError(t, err)
	require.True(t, page.Items[0].Protected)
	require.NotNil(t, page.Items[0].ProtectedUntil)
}

func TestLibraryKeepDeniedAndCanceled(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Plain Movie")

	_, err := h.requestLibraryKeep(movie, false)
	require.NoError(t, err)
	keep := h.libraryKeep(movie)
	require.ErrorIs(t, h.e.CancelLibraryKeep(t.Context(), h.admin.ID, keep.ID), ErrNotYourRequest)
	require.NoError(t, h.e.CancelLibraryKeep(t.Context(), h.user.ID, keep.ID))
	require.ErrorIs(t, h.e.CancelLibraryKeep(t.Context(), h.user.ID, keep.ID), ErrKeepNotPending)

	_, err = h.requestLibraryKeep(movie, false)
	require.NoError(t, err)
	require.NoError(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, h.libraryKeep(movie).ID, KeepDecisionDecline))

	h.mustRunCleanup()
	h.assertMarked(movie)
}

// Asking for a queued item goes through the regular keep request.
func TestLibraryKeepForQueuedItem(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Leaving Movie")
	h.mustRunCleanup()

	autoApproved, err := h.requestLibraryKeep(movie, false)
	require.NoError(t, err)
	require.False(t, autoApproved)
	require.Equal(t, database.RequestStatusPending, h.assertMarked(movie).Request.Status)
	mine, err := h.e.GetUserLibraryKeeps(t.Context(), h.user.ID)
	require.NoError(t, err)
	require.Len(t, mine, 1, "listed with the user's other requests")
	require.Equal(t, movie.title, mine[0].Title)
	require.NoError(t, h.decideKeep(movie, true))
	_, err = h.requestLibraryKeep(movie, false)
	require.ErrorIs(t, err, ErrItemProtected)

	series := h.addSeries("Leaving Series")
	h.mustRunCleanup()
	autoApproved, err = h.requestLibraryKeep(series, true)
	require.NoError(t, err)
	require.True(t, autoApproved)
	require.True(t, isProtected(*h.liveRow(series)))
}

// The filters queue the item while its keep request waits: approving protects
// the queued row, ending the protection restarts the cleanup delay.
func TestLibraryKeepApprovedAfterQueueingThenEnded(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Late Movie")
	_, err := h.requestLibraryKeep(movie, false)
	require.NoError(t, err)
	h.mustRunCleanup()
	h.assertMarked(movie)

	keep := h.libraryKeep(movie)
	require.NoError(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, keep.ID, KeepDecisionAccept))
	h.elapseDeleteDelay(movie)
	h.mustRunCleanup()
	h.assertNotDeletedAnywhere(movie)

	require.NoError(t, h.e.EndLibraryKeep(t.Context(), h.admin.ID, keep.ID))
	require.ErrorIs(t, h.e.EndLibraryKeep(t.Context(), h.admin.ID, keep.ID), ErrKeepNotActive)
	h.mustRunCleanup()
	h.assertNotDeletedAnywhere(movie)
	require.True(t, h.assertMarked(movie).DefaultDeleteAt.After(time.Now()))
}

// An admin marking a kept item for deletion ends the keep.
func TestLibraryKeepEndedByAdminDelete(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Unloved Movie")
	h.mustRunCleanup()
	row := h.assertMarked(movie)
	require.NoError(t, h.db.CreateLibraryKeep(t.Context(), &database.LibraryKeep{
		JellyfinID: movie.jellyfinID, Title: movie.title, UserID: h.user.ID,
		Status: database.RequestStatusApproved, ProtectedUntil: lo.ToPtr(time.Now().Add(time.Hour)),
	}))
	require.NoError(t, h.e.MarkMediaAsUnkeepable(t.Context(), row.ID, h.admin.ID))
	require.Equal(t, database.RequestStatusEnded, h.libraryKeep(movie).Status)
}

// Keep and deletion requests for one title: approving one settles the other,
// and an admin's deletion waits for a decision instead of skipping it.
func TestLibraryKeepAgainstDeletionRequest(t *testing.T) {
	h := newHarness(t)
	h.cfg.Libraries["Movies"].Filter.ExcludeTags = []string{"keep"}
	kept := h.addMovie("Kept Movie", withArrTags("keep"))
	deleted := h.addMovie("Deleted Movie", withArrTags("keep"))

	for _, movie := range []*mediaRef{kept, deleted} {
		_, err := h.requestLibraryKeep(movie, false)
		require.NoError(t, err)
		autoApproved, err := h.requestDeletion(movie, true)
		require.NoError(t, err)
		require.False(t, autoApproved, "someone wants to keep it")
	}

	require.NoError(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, h.libraryKeep(kept).ID, KeepDecisionAccept))
	require.Equal(t, database.RequestStatusDenied, h.deletionRequest(kept).Status)

	require.NoError(t, h.e.HandleDeletionRequest(t.Context(), h.admin.ID, h.deletionRequest(deleted).ID, true))
	require.Equal(t, database.RequestStatusDenied, h.libraryKeep(deleted).Status)

	h.mustRunCleanup()
	h.assertNotMarked(kept)
	h.assertMarked(deleted)
}

func TestCancelDeletionRequest(t *testing.T) {
	h := newHarness(t)
	movie := h.addMovie("Misclicked Movie")
	_, err := h.requestDeletion(movie, false)
	require.NoError(t, err)
	id := h.deletionRequest(movie).ID
	require.ErrorIs(t, h.e.CancelDeletionRequest(t.Context(), h.admin.ID, id), ErrNotYourRequest)
	require.NoError(t, h.e.CancelDeletionRequest(t.Context(), h.user.ID, id))
	require.ErrorIs(t, h.e.HandleDeletionRequest(t.Context(), h.admin.ID, id, true), ErrDeletionRequestNotPending)
}

// Forever has no end but an admin's, wherever the title was before.
func TestKeepForever(t *testing.T) {
	h := newHarness(t)
	plain := h.addMovie("Plain Movie")
	asked := h.addMovie("Asked Movie")
	short := h.addMovie("Briefly Kept Movie")
	queued := h.addMovie("Queued Movie")

	_, err := h.requestLibraryKeep(asked, false)
	require.NoError(t, err)
	_, err = h.requestLibraryKeep(short, true)
	require.NoError(t, err)
	h.e.cfg.Libraries["Movies"].Filter.ExcludeTags = nil
	h.mustRunCleanup()
	h.assertMarked(queued)
	_, err = h.requestLibraryKeep(queued, false) // on the queued row
	require.NoError(t, err)

	for _, movie := range []*mediaRef{plain, asked, short, queued} {
		require.NoError(t, h.e.KeepForever(t.Context(), movie.jellyfinID, h.admin.ID), movie.title)
		require.ErrorIs(t, h.e.KeepForever(t.Context(), movie.jellyfinID, h.admin.ID), ErrItemProtected)
	}
	h.mustRunCleanup()
	page, err := h.e.BrowseLibrary(t.Context(), LibraryQuery{})
	require.NoError(t, err)
	for _, item := range page.Items {
		require.True(t, item.Forever, item.Title)
		require.False(t, item.Scheduled, item.Title)
		require.NotZero(t, item.KeepID, item.Title)
	}
	for _, movie := range []*mediaRef{plain, asked, short, queued} {
		h.assertNotMarked(movie)
	}
	pending, err := h.e.CountPendingLibraryRequests(t.Context())
	require.NoError(t, err)
	require.Zero(t, pending)
	mine, err := h.e.GetUserLibraryKeeps(t.Context(), h.user.ID)
	require.NoError(t, err)
	require.Len(t, mine, 2, "the people who asked still see it")

	require.NoError(t, h.e.EndLibraryKeep(t.Context(), h.admin.ID, h.libraryKeep(plain).ID))
	h.mustRunCleanup()
	h.assertMarked(plain)
	h.assertNotMarked(queued)
}

// Users may ask for forever; only an admin grants it, whatever auto-approval says.
func TestRequestForever(t *testing.T) {
	h := newHarness(t)
	granted, shorter, queued, own := h.addMovie("Granted"), h.addMovie("Shorter"), h.addMovie("Queued"), h.addMovie("Own")
	require.NoError(t, h.e.UpdateUserAutoApproval(t.Context(), h.user.ID, true))
	ask := func(m *mediaRef) {
		t.Helper()
		auto, err := h.e.RequestKeep(t.Context(), m.jellyfinID, h.user.ID, h.user.Username, false, true)
		require.NoError(t, err)
		require.False(t, auto)
	}
	ask(granted)
	ask(shorter)
	require.True(t, h.libraryKeep(granted).WantsForever)
	require.Nil(t, h.libraryKeep(granted).ProtectedUntil)
	require.NoError(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, h.libraryKeep(granted).ID, KeepDecisionForever))
	require.True(t, IsForever(h.libraryKeep(granted).ProtectedUntil))
	require.NoError(t, h.e.HandleLibraryKeep(t.Context(), h.admin.ID, h.libraryKeep(shorter).ID, KeepDecisionAccept))
	require.False(t, IsForever(h.libraryKeep(shorter).ProtectedUntil))

	auto, err := h.e.RequestKeep(t.Context(), own.jellyfinID, h.admin.ID, h.admin.Username, true, true)
	require.NoError(t, err)
	require.True(t, auto)
	require.True(t, IsForever(h.libraryKeep(own).ProtectedUntil))

	h.mustRunCleanup()
	h.assertMarked(queued)
	ask(queued)
	waiting, err := h.e.GetMediaWithPendingRequest(t.Context())
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	require.True(t, waiting[0].Request.WantsForever)
	require.NoError(t, h.e.MarkMediaAsKeepForever(t.Context(), waiting[0].ID, h.admin.ID))
	h.mustRunCleanup()
	h.assertNotMarked(queued)
}
