package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine/arr"
	"github.com/jon4hz/jellysweep/internal/engine/jellyfin"
	"github.com/jon4hz/jellysweep/internal/notify/discord"
	jellyfinAPI "github.com/sj14/jellyfin-go/api"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
)

var (
	// ErrDeletionAlreadyRequested indicates an unsettled deletion request already exists for the item.
	ErrDeletionAlreadyRequested = errors.New("deletion was already requested for this item")
	// ErrItemNotInLibrary indicates the item is not a movie or series in an enabled library.
	ErrItemNotInLibrary = errors.New("item not found in an enabled library")
	// ErrAlreadyScheduled indicates the item is already in the deletion queue.
	ErrAlreadyScheduled = errors.New("item is already scheduled for deletion")
	// ErrItemProtected indicates the item is protected by an approved keep request.
	ErrItemProtected = errors.New("item is protected by a keep request")
	// ErrDeletionRequestNotPending indicates the deletion request was already decided.
	ErrDeletionRequestNotPending = errors.New("deletion request is not pending")
)

// libraryPageSize is the number of items per library browser page.
const libraryPageSize = 24

// LibraryQuery selects a page of the library browser.
type LibraryQuery struct {
	Library string // empty = every enabled library
	Query   string // optional title search
	Sort    string // oldest (default), newest, title, year, size (largest first)
	Page    int    // 1-based
}

// LibraryPage is one page of the library browser.
type LibraryPage struct {
	Items     []LibraryItem `json:"items"`
	Total     int           `json:"total"`
	Page      int           `json:"page"`
	PageSize  int           `json:"pageSize"`
	Libraries []string      `json:"libraries"`
}

// LibraryItem is a library item a user can request the deletion of.
type LibraryItem struct {
	JellyfinID  string             `json:"jellyfinId"`
	Title       string             `json:"title"`
	Year        int32              `json:"year"`
	MediaType   database.MediaType `json:"mediaType"`
	LibraryName string             `json:"libraryName"`
	AddedAt     *time.Time         `json:"addedAt,omitempty"`
	// LastPlayed is the last stream according to the stats backend.
	LastPlayed *time.Time `json:"lastPlayed,omitempty"`
	// FileSize is the size on disk (from Radarr/Sonarr, else Jellyfin for movies).
	FileSize int64 `json:"fileSize,omitempty"`
	// Scheduled is set when the item is already in the deletion queue.
	Scheduled bool `json:"scheduled"`
	// Unkeepable is set when an admin declined to keep the queued item.
	Unkeepable bool       `json:"unkeepable"`
	DeleteAt   *time.Time `json:"deleteAt,omitempty"`
	Protected  bool       `json:"protected"`
	// Requested is set when a deletion request for the item is pending or approved.
	Requested bool `json:"requested"`
	// KeepRequested is set when a keep request for the item is pending.
	KeepRequested bool `json:"keepRequested"`
	// ProtectedUntil is set when a keep request protects the item.
	ProtectedUntil *time.Time `json:"protectedUntil,omitempty"`
	// Forever is set when that protection has no end.
	Forever bool `json:"forever"`
	// KeepID is what an admin ends the protection with, if it can be ended.
	KeepID uint `json:"keepId,omitempty"`
}

func mediaTypeFromKind(kind jellyfinAPI.BaseItemKind) database.MediaType {
	if kind == jellyfinAPI.BASEITEMKIND_SERIES {
		return database.MediaTypeTV
	}
	return database.MediaTypeMovie
}

// EnabledLibraries returns the names of the libraries jellysweep manages, sorted.
func (e *Engine) EnabledLibraries() []string {
	names := make([]string, 0, len(e.cfg.Libraries))
	for name, library := range e.cfg.Libraries {
		if library != nil && library.Enabled {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// BrowseLibrary returns a page of movies and series from the enabled
// libraries, with their queue/request state and last stream.
func (e *Engine) BrowseLibrary(ctx context.Context, q LibraryQuery) (*LibraryPage, error) {
	page := max(q.Page, 1)
	var (
		items []arr.JellyfinItem
		total int
		sizes map[string]int64
	)
	if q.Sort == jellyfin.BrowseSortSize {
		var err error
		items, total, sizes, err = e.browseBySize(ctx, q, page)
		if err != nil {
			return nil, err
		}
	} else {
		// Sizes are a nice-to-have on the other sorts: series only have one
		// through the arrs.
		var g errgroup.Group
		g.Go(func() error {
			_, s, err := e.librarySizes(ctx)
			if err != nil {
				log.Debug("Library sizes unavailable", "error", err)
			}
			sizes = s
			return nil
		})
		got, count, err := e.jellyfin.BrowseItems(ctx, jellyfin.BrowseOptions{
			Library: q.Library,
			Query:   strings.TrimSpace(q.Query),
			Sort:    q.Sort,
			Offset:  int32((page - 1) * libraryPageSize), //nolint:gosec // bounded by the page size
			Limit:   libraryPageSize,
		})
		_ = g.Wait()
		if err != nil {
			return nil, fmt.Errorf("failed to browse jellyfin: %w", err)
		}
		items, total = got, int(count)
	}

	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return nil, err
	}
	active, err := e.db.GetDeletionRequests(ctx, database.RequestStatusPending, database.RequestStatusApproved)
	if err != nil {
		return nil, err
	}
	requested := make(map[string]struct{}, len(active))
	for _, r := range active {
		requested[r.JellyfinID] = struct{}{}
	}

	kept, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return nil, err
	}
	keepRequested, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return nil, err
	}

	result := make([]LibraryItem, len(items))
	for i, item := range items {
		li := LibraryItem{
			JellyfinID:  item.GetId(),
			Title:       item.GetName(),
			Year:        item.GetProductionYear(),
			MediaType:   mediaTypeFromKind(item.GetType()),
			LibraryName: item.ParentLibraryName,
			FileSize:    sizes[item.GetId()],
		}
		if li.FileSize == 0 {
			li.FileSize = jellyfin.ItemFileSize(item)
		}
		if added := item.GetDateCreated(); !added.IsZero() {
			li.AddedAt = &added
		}
		if media, ok := queued[li.JellyfinID]; ok {
			li.Scheduled = true
			li.Protected = isProtected(media)
			if li.Protected {
				li.ProtectedUntil = media.ProtectedUntil
			}
			li.KeepRequested = media.Request.ID != 0 && media.Request.Status == database.RequestStatusPending
			li.Unkeepable = media.Unkeepable
			deleteAt := media.EstimatedDeleteAt
			if deleteAt.IsZero() {
				deleteAt = media.DefaultDeleteAt
			}
			li.DeleteAt = &deleteAt
		}
		_, li.Requested = requested[li.JellyfinID]
		key := jellyfinProviderKey(item)
		if keep := findKeep(kept, li.JellyfinID, key); keep != nil && (!li.Scheduled || li.Protected) {
			li.Protected, li.ProtectedUntil, li.KeepID = true, keep.ProtectedUntil, keep.ID
		}
		li.Forever = li.Protected && IsForever(li.ProtectedUntil)
		if findKeep(keepRequested, li.JellyfinID, key) != nil {
			li.KeepRequested = true
		}
		result[i] = li
	}
	e.fillLastPlayed(ctx, result)

	return &LibraryPage{
		Items:     result,
		Total:     total,
		Page:      page,
		PageSize:  libraryPageSize,
		Libraries: e.EnabledLibraries(),
	}, nil
}

// lastPlayedTTL is how long the library browser reuses a title's last stream.
// The filters always ask.
const lastPlayedTTL = 10 * time.Minute

type lastPlayedEntry struct {
	at      *time.Time // nil: never played
	checked time.Time
}

// fillLastPlayed asks the stats backend for each item's last stream, a few at
// a time. Failures leave the date empty.
func (e *Engine) fillLastPlayed(ctx context.Context, items []LibraryItem) {
	if e.stats == nil {
		return
	}
	var g errgroup.Group
	g.SetLimit(6)
	for i := range items {
		if known, ok := e.lastPlayed.Load(items[i].JellyfinID); ok && time.Since(known.(lastPlayedEntry).checked) < lastPlayedTTL {
			items[i].LastPlayed = known.(lastPlayedEntry).at
			continue
		}
		g.Go(func() error {
			lastPlayed, err := e.stats.GetItemLastPlayed(ctx, items[i].JellyfinID)
			if err != nil {
				log.Debug("failed to get last played time", "title", items[i].Title, "error", err)
				return nil
			}
			if !lastPlayed.IsZero() {
				items[i].LastPlayed = &lastPlayed
			}
			e.lastPlayed.Store(items[i].JellyfinID, lastPlayedEntry{at: items[i].LastPlayed, checked: time.Now()})
			return nil
		})
	}
	_ = g.Wait()
}

// ServeLibraryImage serves a library item's poster from Jellyfin, through the
// image cache.
func (e *Engine) ServeLibraryImage(ctx context.Context, jellyfinID string, w http.ResponseWriter, r *http.Request) error {
	imageURL := fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=400",
		strings.TrimRight(e.cfg.Jellyfin.URL, "/"), url.PathEscape(jellyfinID))
	return e.imageCache.ServeURL(ctx, imageURL, w, r)
}

// RequestDeletion records a user's request to delete a library item. Requests
// from admins are approved right away. Returns true if the request was auto-approved.
func (e *Engine) RequestDeletion(ctx context.Context, jellyfinID string, userID uint, username string, isAdmin bool) (bool, error) {
	if _, err := e.db.GetActiveDeletionRequestByJellyfinID(ctx, jellyfinID); err == nil {
		return false, ErrDeletionAlreadyRequested
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return false, err
	}

	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return false, err
	}
	if media, ok := queued[jellyfinID]; ok {
		if isProtected(media) {
			return false, ErrItemProtected
		}
		return false, ErrAlreadyScheduled
	}

	item, err := e.jellyfin.GetLibraryItem(ctx, jellyfinID)
	if err != nil {
		return false, fmt.Errorf("failed to look up item in jellyfin: %w", err)
	}
	if item == nil {
		return false, ErrItemNotInLibrary
	}

	key := jellyfinProviderKey(*item)
	kept, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return false, err
	}
	if findKeep(kept, jellyfinID, key) != nil {
		return false, ErrItemProtected
	}
	keepRequested, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return false, err
	}
	// Someone wants to keep it: an admin decides with both requests in view.
	autoApprove := isAdmin && findKeep(keepRequested, jellyfinID, key) == nil

	request := &database.DeletionRequest{
		JellyfinID:  jellyfinID,
		LibraryName: item.ParentLibraryName,
		Title:       item.GetName(),
		Year:        item.GetProductionYear(),
		MediaType:   mediaTypeFromKind(item.GetType()),
		Status:      database.RequestStatusPending,
		UserID:      userID,
	}
	if autoApprove {
		request.Status = database.RequestStatusApproved
	}
	if err := e.db.CreateDeletionRequest(ctx, request); err != nil {
		return false, err
	}
	log.Info("Deletion requested", "title", request.Title, "library", request.LibraryName, "user", username, "autoApproved", autoApprove)

	if !autoApprove && e.ntfy != nil {
		if err := e.ntfy.SendDeletionRequest(ctx, request.Title, string(request.MediaType), username); err != nil {
			log.Error("failed to send ntfy deletion request notification", "error", err)
		}
	}
	if e.discord != nil {
		if err := e.discord.SendDeletionRequest(ctx, discord.DeletionRequest{
			Title:        request.Title,
			Year:         request.Year,
			MediaType:    string(request.MediaType),
			Library:      request.LibraryName,
			Username:     username,
			AutoApproved: autoApprove,
		}); err != nil {
			log.Error("failed to send discord deletion request notification", "error", err)
		}
	}
	return autoApprove, nil
}

// RequestDeletionAs is RequestDeletion for someone known by name only, who may
// never have signed in here.
func (e *Engine) RequestDeletionAs(ctx context.Context, jellyfinID, username string, isAdmin bool) (bool, error) {
	user, err := e.db.GetOrCreateUser(ctx, username)
	if err != nil {
		return false, fmt.Errorf("failed to get user: %w", err)
	}
	return e.RequestDeletion(ctx, jellyfinID, user.ID, user.Username, isAdmin)
}

// HandleDeletionRequest approves or denies a pending deletion request. Approved
// requests are queued for deletion by the next cleanup run.
func (e *Engine) HandleDeletionRequest(ctx context.Context, adminID, requestID uint, accept bool) error {
	request, err := e.db.GetDeletionRequestByID(ctx, requestID)
	if err != nil {
		return err
	}
	if request.Status != database.RequestStatusPending {
		return ErrDeletionRequestNotPending
	}

	request.Status = database.RequestStatusDenied
	if accept {
		request.Status = database.RequestStatusApproved
	}
	if err := e.db.UpdateDeletionRequest(ctx, request); err != nil {
		return err
	}
	if accept {
		if err := e.denyPendingLibraryKeeps(ctx, request.JellyfinID); err != nil {
			return err
		}
	}
	log.Info("Deletion request decided", "title", request.Title, "status", request.Status, "adminID", adminID)
	return nil
}

// GetPendingDeletionRequests returns the deletion requests awaiting an admin decision.
func (e *Engine) GetPendingDeletionRequests(ctx context.Context) ([]database.DeletionRequest, error) {
	return e.db.GetDeletionRequests(ctx, database.RequestStatusPending)
}

// GetRecentDeletionRequests returns the latest decided or queued deletion requests.
func (e *Engine) GetRecentDeletionRequests(ctx context.Context, limit int) ([]database.DeletionRequest, error) {
	return e.db.GetRecentSettledDeletionRequests(ctx, limit)
}

// GetUserDeletionRequests returns a user's deletion requests, newest first.
func (e *Engine) GetUserDeletionRequests(ctx context.Context, userID uint) ([]database.DeletionRequest, error) {
	return e.db.GetDeletionRequestsByUser(ctx, userID)
}

// queueRequestedDeletions adds the items of approved deletion requests to the
// deletion queue, bypassing the filters. The deletion date comes from the
// regular policies, so it follows the library's cleanup delay.
func (e *Engine) queueRequestedDeletions(ctx context.Context, mediaItems []arr.MediaItem) {
	approved, err := e.db.GetDeletionRequests(ctx, database.RequestStatusApproved)
	if err != nil {
		log.Error("Failed to get approved deletion requests", "error", err)
		return
	}
	if len(approved) == 0 {
		return
	}
	log.Info("Queueing requested deletions", "count", len(approved))

	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		log.Error("Failed to get queued media items", "error", err)
		return
	}
	arrItems := make(map[string]arr.MediaItem, len(mediaItems))
	for _, item := range mediaItems {
		arrItems[item.JellyfinID] = item
	}

	for i := range approved {
		request := &approved[i]

		if media, ok := queued[request.JellyfinID]; ok {
			// Already queued by the filters: keep its date, but stop streams
			// and exclude tags from dequeuing it.
			if err := e.db.SetMediaUserRequested(ctx, media.ID); err != nil {
				continue
			}
			e.settleDeletionRequest(ctx, request, database.RequestStatusQueued, &media.ID)
			continue
		}

		item, ok := arrItems[request.JellyfinID]
		if !ok {
			log.Warn("Requested item not found in Jellyfin or Sonarr/Radarr", "title", request.Title, "jellyfinID", request.JellyfinID)
			e.settleDeletionRequest(ctx, request, database.RequestStatusUnavailable, nil)
			continue
		}

		item = e.populateRequesterInfo(ctx, []arr.MediaItem{item})[0]
		dbItem := arrMediaToDBMediaItem(item)
		dbItem.UserRequested = true
		if err := e.policy.ApplyAll(&dbItem); err != nil {
			log.Error("Failed to apply policies to requested item", "title", dbItem.Title, "error", err)
			continue
		}
		rows := []database.Media{dbItem}
		if err := e.db.CreateMediaItems(ctx, rows); err != nil {
			log.Error("Failed to queue requested item", "title", dbItem.Title, "error", err)
			continue
		}
		row := rows[0] // gorm fills in the ID

		if err := e.db.CreateHistoryEvent(ctx, database.HistoryEvent{
			MediaID:   row.ID,
			EventType: database.HistoryEventDeletionRequested,
			UserID:    &request.UserID,
		}); err != nil {
			log.Error("Failed to create deletion requested event", "title", row.Title, "error", err)
		}
		e.settleDeletionRequest(ctx, request, database.RequestStatusQueued, &row.ID)
		log.Info("Queued requested item for deletion", "title", row.Title, "deleteAt", row.DefaultDeleteAt)
	}
}

func (e *Engine) settleDeletionRequest(ctx context.Context, request *database.DeletionRequest, status database.RequestStatus, mediaID *uint) {
	request.Status = status
	request.MediaID = mediaID
	if err := e.db.UpdateDeletionRequest(ctx, request); err != nil {
		log.Error("Failed to update deletion request", "title", request.Title, "error", err)
	}
}

// liveMediaByJellyfinID returns every queued media row, protected ones included.
func (e *Engine) liveMediaByJellyfinID(ctx context.Context) (map[string]database.Media, error) {
	items, err := e.db.GetMediaItems(ctx, true)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]database.Media, len(items))
	for _, item := range items {
		byID[item.JellyfinID] = item
	}
	return byID, nil
}

func isProtected(media database.Media) bool {
	return media.ProtectedUntil != nil && media.ProtectedUntil.After(time.Now())
}
