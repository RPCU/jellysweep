package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine/arr"
	jellyfinAPI "github.com/sj14/jellyfin-go/api"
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

// librarySearchLimit caps the search results per library.
const librarySearchLimit = 25

// LibrarySearchResult is a library item a user can request the deletion of.
type LibrarySearchResult struct {
	JellyfinID  string             `json:"jellyfinId"`
	Title       string             `json:"title"`
	Year        int32              `json:"year"`
	MediaType   database.MediaType `json:"mediaType"`
	LibraryName string             `json:"libraryName"`
	// Scheduled is set when the item is already in the deletion queue.
	Scheduled bool       `json:"scheduled"`
	DeleteAt  *time.Time `json:"deleteAt,omitempty"`
	Protected bool       `json:"protected"`
	// Requested is set when a deletion request for the item is pending or approved.
	Requested bool `json:"requested"`
}

func mediaTypeFromKind(kind jellyfinAPI.BaseItemKind) database.MediaType {
	if kind == jellyfinAPI.BASEITEMKIND_SERIES {
		return database.MediaTypeTV
	}
	return database.MediaTypeMovie
}

// SearchLibrary searches the enabled libraries by title and reports whether
// each result is already queued or requested.
func (e *Engine) SearchLibrary(ctx context.Context, query string) ([]LibrarySearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []LibrarySearchResult{}, nil
	}

	items, err := e.jellyfin.SearchItems(ctx, query, librarySearchLimit)
	if err != nil {
		return nil, fmt.Errorf("failed to search jellyfin: %w", err)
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

	results := make([]LibrarySearchResult, 0, len(items))
	for _, item := range items {
		result := LibrarySearchResult{
			JellyfinID:  item.GetId(),
			Title:       item.GetName(),
			Year:        item.GetProductionYear(),
			MediaType:   mediaTypeFromKind(item.GetType()),
			LibraryName: item.ParentLibraryName,
		}
		if media, ok := queued[result.JellyfinID]; ok {
			result.Scheduled = true
			result.Protected = isProtected(media)
			deleteAt := media.EstimatedDeleteAt
			if deleteAt.IsZero() {
				deleteAt = media.DefaultDeleteAt
			}
			result.DeleteAt = &deleteAt
		}
		_, result.Requested = requested[result.JellyfinID]
		results = append(results, result)
	}
	return results, nil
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

	request := &database.DeletionRequest{
		JellyfinID:  jellyfinID,
		LibraryName: item.ParentLibraryName,
		Title:       item.GetName(),
		Year:        item.GetProductionYear(),
		MediaType:   mediaTypeFromKind(item.GetType()),
		Status:      database.RequestStatusPending,
		UserID:      userID,
	}
	if isAdmin {
		request.Status = database.RequestStatusApproved
	}
	if err := e.db.CreateDeletionRequest(ctx, request); err != nil {
		return false, err
	}
	log.Info("Deletion requested", "title", request.Title, "library", request.LibraryName, "user", username, "autoApproved", isAdmin)

	if !isAdmin && e.ntfy != nil {
		if err := e.ntfy.SendDeletionRequest(ctx, request.Title, string(request.MediaType), username); err != nil {
			log.Error("failed to send ntfy deletion request notification", "error", err)
		}
	}
	return isAdmin, nil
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
	log.Info("Deletion request decided", "title", request.Title, "status", request.Status, "adminID", adminID)
	return nil
}

// GetPendingDeletionRequests returns the deletion requests awaiting an admin decision.
func (e *Engine) GetPendingDeletionRequests(ctx context.Context) ([]database.DeletionRequest, error) {
	return e.db.GetDeletionRequests(ctx, database.RequestStatusPending)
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
