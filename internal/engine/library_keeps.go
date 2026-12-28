package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/jon4hz/jellysweep/internal/api/models"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine/arr"
	"github.com/jon4hz/jellysweep/internal/notify/discord"
	"gorm.io/gorm"
)

var (
	// ErrKeepAlreadyRequested indicates a keep request is already pending for the item.
	ErrKeepAlreadyRequested = errors.New("someone already asked to keep this item")
	// ErrKeepNotPending indicates the keep request was already decided.
	ErrKeepNotPending = errors.New("keep request is not pending")
	// ErrKeepNotActive indicates the keep protects nothing (anymore).
	ErrKeepNotActive = errors.New("this item is not protected anymore")
	// ErrNotYourRequest indicates a user tried to change someone else's request.
	ErrNotYourRequest = errors.New("this is not your request")
)

// foreverUntil is the end of a protection that never ends by itself.
var foreverUntil = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

// IsForever tells a protection without an end from one that runs out.
func IsForever(until *time.Time) bool {
	return until != nil && until.Year() >= foreverUntil.Year()
}

func providerKey(mediaType database.MediaType, tmdbID, tvdbID string) string {
	kind, id := "tmdb", tmdbID
	if mediaType == database.MediaTypeTV {
		kind, id = "tvdb", tvdbID
	}
	if id == "" || id == "0" {
		return ""
	}
	return kind + ":" + id
}

func jellyfinProviderKey(item arr.JellyfinItem) string {
	id := func(name string) string {
		if v := item.GetProviderIds()[name]; v != nil {
			return *v
		}
		return ""
	}
	return providerKey(mediaTypeFromKind(item.GetType()), id("Tmdb"), id("Tvdb"))
}

func arrProviderKey(item arr.MediaItem) string {
	mediaType := database.MediaTypeMovie
	if item.MediaType == models.MediaTypeTV {
		mediaType = database.MediaTypeTV
	}
	return providerKey(mediaType, strconv.Itoa(int(item.TmdbId)), strconv.Itoa(int(item.TvdbId)))
}

// findKeep returns the keep for a title, by Jellyfin ID or provider ID.
func findKeep(keeps []database.LibraryKeep, jellyfinID, key string) *database.LibraryKeep {
	i := slices.IndexFunc(keeps, func(k database.LibraryKeep) bool {
		return k.JellyfinID == jellyfinID || (key != "" && k.ProviderKey == key)
	})
	if i < 0 {
		return nil
	}
	return &keeps[i]
}

// withoutKept drops the items protected by an approved library keep.
func (e *Engine) withoutKept(ctx context.Context, items []arr.MediaItem) ([]arr.MediaItem, error) {
	keeps, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get kept items: %w", err)
	}
	if len(keeps) == 0 {
		return items, nil
	}
	return slices.DeleteFunc(slices.Clone(items), func(item arr.MediaItem) bool {
		kept := findKeep(keeps, item.JellyfinID, arrProviderKey(item)) != nil
		if kept {
			log.Info("Not marking item: a keep request protects it", "title", item.Title)
		}
		return kept
	}), nil
}

// RequestKeep records a user's request to keep a library item, whether or not
// it is in the deletion queue. Requests from admins and from users with
// auto-approval are approved right away, but only an admin gets forever without
// asking. Returns true if auto-approved.
func (e *Engine) RequestKeep(ctx context.Context, jellyfinID string, userID uint, username string, isAdmin, forever bool) (bool, error) {
	if forever && isAdmin {
		return true, e.KeepForever(ctx, jellyfinID, userID)
	}
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return false, err
	}
	if media, ok := queued[jellyfinID]; ok {
		if isProtected(media) {
			return false, ErrItemProtected
		}
		return e.requestKeepMedia(ctx, media.ID, userID, username, isAdmin, forever)
	}

	item, err := e.jellyfin.GetLibraryItem(ctx, jellyfinID)
	if err != nil {
		return false, fmt.Errorf("failed to look up item in jellyfin: %w", err)
	}
	if item == nil {
		return false, ErrItemNotInLibrary
	}
	key := jellyfinProviderKey(*item)

	active, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return false, err
	}
	if findKeep(active, jellyfinID, key) != nil {
		return false, ErrItemProtected
	}
	pending, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return false, err
	}
	if findKeep(pending, jellyfinID, key) != nil {
		return false, ErrKeepAlreadyRequested
	}

	user, err := e.db.GetUserByID(ctx, userID)
	if err != nil {
		return false, err
	}
	autoApprove := isAdmin || (user.UserPermissions.HasAutoApproval && !forever)

	keep := &database.LibraryKeep{
		JellyfinID:   jellyfinID,
		ProviderKey:  key,
		LibraryName:  item.ParentLibraryName,
		Title:        item.GetName(),
		Year:         item.GetProductionYear(),
		MediaType:    mediaTypeFromKind(item.GetType()),
		Status:       database.RequestStatusPending,
		UserID:       userID,
		WantsForever: forever,
	}
	if err := e.db.CreateLibraryKeep(ctx, keep); err != nil {
		return false, err
	}
	log.Info("Keep requested", "title", keep.Title, "library", keep.LibraryName, "user", username, "autoApproved", autoApprove)

	if autoApprove {
		if err := e.approveLibraryKeep(ctx, keep); err != nil {
			return false, err
		}
	} else if e.ntfy != nil {
		if err := e.ntfy.SendKeepRequest(ctx, keep.Title, string(keep.MediaType), username); err != nil {
			log.Error("failed to send ntfy keep request notification", "error", err)
		}
	}
	e.notifyDiscordKeep(ctx, discord.KeepRequest{
		Title: keep.Title, Year: keep.Year, MediaType: string(keep.MediaType),
		Library: keep.LibraryName, Username: username, AutoApproved: autoApprove, Forever: forever,
	})
	return autoApprove, nil
}

func (e *Engine) notifyDiscordKeep(ctx context.Context, r discord.KeepRequest) {
	if e.discord == nil {
		return
	}
	if err := e.discord.SendKeepRequest(ctx, r); err != nil {
		log.Error("failed to send discord keep request notification", "error", err)
	}
}

// approveLibraryKeep protects the item for its library's protection period.
func (e *Engine) approveLibraryKeep(ctx context.Context, keep *database.LibraryKeep) error {
	libraryConfig := e.cfg.GetLibraryConfig(keep.LibraryName)
	if libraryConfig == nil {
		return fmt.Errorf("library config not found for library: %s", keep.LibraryName)
	}
	return e.protectLibraryKeep(ctx, keep, time.Now().Add(time.Hour*24*time.Duration(libraryConfig.GetProtectionPeriod())))
}

// protectLibraryKeep protects the item until then and settles the deletion
// requests that contradicts.
func (e *Engine) protectLibraryKeep(ctx context.Context, keep *database.LibraryKeep, until time.Time) error {
	keep.Status = database.RequestStatusApproved
	keep.ProtectedUntil = &until
	if err := e.db.UpdateLibraryKeep(ctx, keep); err != nil {
		return err
	}

	// The filters may have queued the item while the request was waiting.
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return err
	}
	if media, ok := queued[keep.JellyfinID]; ok {
		if err := e.db.SetMediaProtectedUntil(ctx, media.ID, &until); err != nil {
			return err
		}
	}

	deletions, err := e.db.GetDeletionRequests(ctx, database.RequestStatusPending, database.RequestStatusApproved)
	if err != nil {
		return err
	}
	for i := range deletions {
		if deletions[i].JellyfinID != keep.JellyfinID {
			continue
		}
		deletions[i].Status = database.RequestStatusDenied
		if err := e.db.UpdateDeletionRequest(ctx, &deletions[i]); err != nil {
			return err
		}
	}
	return nil
}

// KeepDecision is an admin's answer to a keep request.
type KeepDecision int

// The answers.
const (
	KeepDecisionDecline KeepDecision = iota
	KeepDecisionAccept               // for the library's protection period
	KeepDecisionForever
)

// HandleLibraryKeep answers a pending keep request.
func (e *Engine) HandleLibraryKeep(ctx context.Context, adminID, keepID uint, decision KeepDecision) error {
	keep, err := e.db.GetLibraryKeepByID(ctx, keepID)
	if err != nil {
		return err
	}
	if keep.Status != database.RequestStatusPending {
		return ErrKeepNotPending
	}
	switch decision {
	case KeepDecisionForever:
		err = e.protectForever(ctx, adminID, keep)
	case KeepDecisionAccept:
		err = e.approveLibraryKeep(ctx, keep)
	case KeepDecisionDecline:
		keep.Status = database.RequestStatusDenied
		err = e.db.UpdateLibraryKeep(ctx, keep)
	}
	if err != nil {
		return err
	}
	log.Info("Keep request decided", "title", keep.Title, "status", keep.Status, "adminID", adminID)

	if e.webpush != nil && keep.User.Username != "" {
		if err := e.webpush.SendKeepRequestNotification(ctx, keep.User.Username, keep.Title, string(keep.MediaType), decision != KeepDecisionDecline); err != nil {
			log.Error("failed to send webpush notification", "error", err)
		}
	}
	return nil
}

// KeepForever protects a library item without an end, in the deletion queue or
// not. A waiting keep request for it is approved. EndLibraryKeep undoes it.
func (e *Engine) KeepForever(ctx context.Context, jellyfinID string, adminID uint) error {
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return err
	}
	keep := &database.LibraryKeep{JellyfinID: jellyfinID, Status: database.RequestStatusPending, UserID: adminID}
	media, isQueued := queued[jellyfinID]
	if isQueued {
		keep.LibraryName, keep.Title, keep.Year, keep.MediaType = media.LibraryName, media.Title, media.Year, media.MediaType
		keep.ProviderKey = providerKey(media.MediaType, idString(media.TmdbId), idString(media.TvdbId))
		if media.Request.ID != 0 {
			keep.UserID = media.Request.UserID // stays in that person's list
		}
	} else {
		item, err := e.jellyfin.GetLibraryItem(ctx, jellyfinID)
		if err != nil {
			return fmt.Errorf("failed to look up item in jellyfin: %w", err)
		}
		if item == nil {
			return ErrItemNotInLibrary
		}
		keep.LibraryName, keep.Title, keep.Year = item.ParentLibraryName, item.GetName(), item.GetProductionYear()
		keep.MediaType, keep.ProviderKey = mediaTypeFromKind(item.GetType()), jellyfinProviderKey(*item)
	}

	if isQueued && media.Request.ID != 0 && media.Request.Status == database.RequestStatusPending {
		if err := e.HandleKeepRequest(ctx, adminID, media.ID, true); err != nil {
			return err
		}
	}

	// Extend the protection or answer the request there is, instead of adding one.
	active, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return err
	}
	pending, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return err
	}
	switch existing, asked := findKeep(active, jellyfinID, keep.ProviderKey), findKeep(pending, jellyfinID, keep.ProviderKey); {
	case existing != nil && IsForever(existing.ProtectedUntil):
		return ErrItemProtected
	case existing != nil:
		keep = existing
	case asked != nil:
		return e.HandleLibraryKeep(ctx, adminID, asked.ID, KeepDecisionForever)
	default:
		if err := e.db.CreateLibraryKeep(ctx, keep); err != nil {
			return err
		}
	}
	return e.protectForever(ctx, adminID, keep)
}

// protectForever makes a keep endless and takes its item out of the queue.
func (e *Engine) protectForever(ctx context.Context, adminID uint, keep *database.LibraryKeep) error {
	if err := e.protectLibraryKeep(ctx, keep, foreverUntil); err != nil {
		return err
	}
	log.Info("Protected forever", "title", keep.Title, "adminID", adminID)
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return err
	}
	media, ok := queued[keep.JellyfinID]
	if !ok {
		return nil
	}
	media.DBDeleteReason = database.DBDeleteReasonKeepForever
	if err := e.db.DeleteMediaItem(ctx, &media); err != nil {
		return err
	}
	return e.CreateKeepForeverEvent(ctx, adminID, &media)
}

func idString(id *int32) string {
	if id == nil {
		return ""
	}
	return strconv.Itoa(int(*id))
}

// EndLibraryKeep ends an approved keep's protection early. The filters look at
// the item again at the next cleanup run, with the full cleanup delay.
func (e *Engine) EndLibraryKeep(ctx context.Context, adminID, keepID uint) error {
	keep, err := e.db.GetLibraryKeepByID(ctx, keepID)
	if err != nil {
		return err
	}
	if keep.Status != database.RequestStatusApproved || keep.ProtectedUntil == nil || !keep.ProtectedUntil.After(time.Now()) {
		return ErrKeepNotActive
	}

	// A queued row would keep its old, possibly past, delete date: drop it like
	// an expired protection does, so the delay starts over.
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return err
	}
	if media, ok := queued[keep.JellyfinID]; ok && isProtected(media) {
		media.DBDeleteReason = database.DBDeleteReasonProtectionExpired
		if err := e.db.DeleteMediaItem(ctx, &media); err != nil {
			return err
		}
	}

	keep.Status = database.RequestStatusEnded
	if err := e.db.UpdateLibraryKeep(ctx, keep); err != nil {
		return err
	}
	log.Info("Protection ended", "title", keep.Title, "adminID", adminID)
	return nil
}

// denyPendingLibraryKeeps settles the keep requests an approved deletion contradicts.
func (e *Engine) denyPendingLibraryKeeps(ctx context.Context, jellyfinID string) error {
	pending, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return err
	}
	for i := range pending {
		if pending[i].JellyfinID != jellyfinID {
			continue
		}
		pending[i].Status = database.RequestStatusDenied
		if err := e.db.UpdateLibraryKeep(ctx, &pending[i]); err != nil {
			return err
		}
	}
	return nil
}

// CancelLibraryKeep withdraws a user's own keep request before a decision.
func (e *Engine) CancelLibraryKeep(ctx context.Context, userID, keepID uint) error {
	keep, err := e.db.GetLibraryKeepByID(ctx, keepID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && keep.UserID != userID) {
		return ErrNotYourRequest
	}
	if err != nil {
		return err
	}
	if keep.Status != database.RequestStatusPending {
		return ErrKeepNotPending
	}
	keep.Status = database.RequestStatusCanceled
	return e.db.UpdateLibraryKeep(ctx, keep)
}

// CancelDeletionRequest withdraws a user's own deletion request before a decision.
func (e *Engine) CancelDeletionRequest(ctx context.Context, userID, requestID uint) error {
	request, err := e.db.GetDeletionRequestByID(ctx, requestID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && request.UserID != userID) {
		return ErrNotYourRequest
	}
	if err != nil {
		return err
	}
	if request.Status != database.RequestStatusPending {
		return ErrDeletionRequestNotPending
	}
	request.Status = database.RequestStatusCanceled
	return e.db.UpdateDeletionRequest(ctx, request)
}

// CountPendingLibraryRequests returns how many keep and deletion requests made
// from the library await an admin decision.
func (e *Engine) CountPendingLibraryRequests(ctx context.Context) (int, error) {
	keeps, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return 0, err
	}
	deletions, err := e.db.GetDeletionRequests(ctx, database.RequestStatusPending)
	if err != nil {
		return 0, err
	}
	return len(keeps) + len(deletions), nil
}

// GetPendingLibraryKeeps returns the keep requests awaiting an admin decision.
func (e *Engine) GetPendingLibraryKeeps(ctx context.Context) ([]database.LibraryKeep, error) {
	return e.db.GetPendingLibraryKeeps(ctx)
}

// GetRecentLibraryKeeps returns the latest decided keep requests.
func (e *Engine) GetRecentLibraryKeeps(ctx context.Context, limit int) ([]database.LibraryKeep, error) {
	return e.db.GetRecentSettledLibraryKeeps(ctx, limit)
}

// GetUserLibraryKeeps returns a user's keep requests. Those for queued items
// come last and have no ID: they live on the media row.
func (e *Engine) GetUserLibraryKeeps(ctx context.Context, userID uint) ([]database.LibraryKeep, error) {
	keeps, err := e.db.GetLibraryKeepsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	media, err := e.db.GetMediaItems(ctx, true)
	if err != nil {
		return nil, err
	}
	for _, m := range media {
		if m.Request.ID == 0 || m.Request.UserID != userID {
			continue
		}
		keeps = append(keeps, database.LibraryKeep{
			JellyfinID:     m.JellyfinID,
			Title:          m.Title,
			Year:           m.Year,
			MediaType:      m.MediaType,
			LibraryName:    m.LibraryName,
			Status:         m.Request.Status,
			ProtectedUntil: m.ProtectedUntil,
			WantsForever:   m.Request.WantsForever,
			UserID:         userID,
			Model:          gorm.Model{CreatedAt: m.Request.CreatedAt},
		})
	}
	return keeps, nil
}

// RequestKeepAs is RequestKeep for someone known by name only, who may never
// have signed in here.
func (e *Engine) RequestKeepAs(ctx context.Context, jellyfinID, username string, isAdmin, forever bool) (bool, error) {
	user, err := e.db.GetOrCreateUser(ctx, username)
	if err != nil {
		return false, fmt.Errorf("failed to get user: %w", err)
	}
	return e.RequestKeep(ctx, jellyfinID, user.ID, user.Username, isAdmin, forever)
}

// TitleStatus is what is planned for a title of the library.
type TitleStatus struct {
	// DeleteAt is set when the title is in the deletion queue.
	DeleteAt *time.Time `json:"deleteAt,omitempty"`
	// Unkeepable is set when an admin declined to keep it.
	Unkeepable     bool       `json:"unkeepable"`
	ProtectedUntil *time.Time `json:"protectedUntil,omitempty"`
	Forever        bool       `json:"forever"`
	KeepRequested  bool       `json:"keepRequested"`
	// DeletionRequested is set when someone's deletion request is pending or approved.
	DeletionRequested bool `json:"deletionRequested"`
	// Yours is what became of the asking user's own request, if they have one.
	Yours *TitleAnswer `json:"yours,omitempty"`
}

// Leaving is a title that is deleted soon.
type Leaving struct {
	JellyfinID    string    `json:"id"`
	DeleteAt      time.Time `json:"deleteAt"`
	Unkeepable    bool      `json:"unkeepable"`
	KeepRequested bool      `json:"keepRequested"`
}

// GetLeaving returns the titles that are deleted within the given time, the
// first one to go first.
func (e *Engine) GetLeaving(ctx context.Context, within time.Duration) ([]Leaving, error) {
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return nil, err
	}
	active, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return nil, err
	}
	pending, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return nil, err
	}
	until := time.Now().Add(within)
	leaving := []Leaving{}
	for id, media := range queued {
		at := media.EstimatedDeleteAt
		if at.IsZero() {
			at = media.DefaultDeleteAt
		}
		if at.After(until) || isProtected(media) || findKeep(active, id, "") != nil {
			continue
		}
		leaving = append(leaving, Leaving{
			JellyfinID: id, DeleteAt: at, Unkeepable: media.Unkeepable,
			KeepRequested: (media.Request.ID != 0 && media.Request.Status == database.RequestStatusPending) || findKeep(pending, id, "") != nil,
		})
	}
	slices.SortFunc(leaving, func(a, b Leaving) int {
		return cmp.Or(a.DeleteAt.Compare(b.DeleteAt), strings.Compare(a.JellyfinID, b.JellyfinID))
	})
	return leaving, nil
}

// TitleAnswer is what became of someone's request for a title.
type TitleAnswer struct {
	Wants  string `json:"wants"`  // "keep" or "delete"
	Status string `json:"status"` // "pending", "accepted" or "declined"
}

// answerShownFor is how long someone is told about the decision on their request.
const answerShownFor = 14 * 24 * time.Hour

// titleAnswer returns what became of a user's latest request for a title: nil
// without one, or if it was withdrawn, ended or decided long ago.
func (e *Engine) titleAnswer(ctx context.Context, jellyfinID, username string, queued *database.Media) (*TitleAnswer, error) {
	user, err := e.db.GetUserByUsername(ctx, username)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var (
		wants  string
		status database.RequestStatus
		model  gorm.Model
	)
	latest := func(w string, s database.RequestStatus, m gorm.Model) {
		if wants == "" || m.CreatedAt.After(model.CreatedAt) {
			wants, status, model = w, s, m
		}
	}
	if queued != nil && queued.Request.ID != 0 && queued.Request.UserID == user.ID {
		latest("keep", queued.Request.Status, queued.Request.Model)
	}
	keeps, err := e.db.GetLibraryKeepsByUser(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	for _, k := range keeps {
		if k.JellyfinID == jellyfinID {
			latest("keep", k.Status, k.Model)
		}
	}
	deletions, err := e.db.GetDeletionRequestsByUser(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	for _, d := range deletions {
		if d.JellyfinID == jellyfinID {
			latest("delete", d.Status, d.Model)
		}
	}

	answer := &TitleAnswer{Wants: wants}
	switch status {
	case database.RequestStatusPending:
		answer.Status = "pending"
		return answer, nil
	case database.RequestStatusApproved, database.RequestStatusQueued:
		answer.Status = "accepted"
	case database.RequestStatusDenied:
		answer.Status = "declined"
	case database.RequestStatusCanceled, database.RequestStatusEnded, database.RequestStatusUnavailable:
		return nil, nil
	default: // no request
		return nil, nil
	}
	if time.Since(model.UpdatedAt) > answerShownFor {
		return nil, nil
	}
	return answer, nil
}

// GetTitleStatus looks up a title by its Jellyfin ID, without asking Jellyfin.
// With a username, it also says what became of that user's request.
func (e *Engine) GetTitleStatus(ctx context.Context, jellyfinID, username string) (*TitleStatus, error) {
	queued, err := e.liveMediaByJellyfinID(ctx)
	if err != nil {
		return nil, err
	}
	status := &TitleStatus{}
	if media, ok := queued[jellyfinID]; ok {
		if isProtected(media) {
			status.ProtectedUntil = media.ProtectedUntil
		} else {
			at := media.EstimatedDeleteAt
			if at.IsZero() {
				at = media.DefaultDeleteAt
			}
			status.DeleteAt, status.Unkeepable = &at, media.Unkeepable
			status.KeepRequested = media.Request.ID != 0 && media.Request.Status == database.RequestStatusPending
		}
	}
	active, err := e.db.GetActiveLibraryKeeps(ctx)
	if err != nil {
		return nil, err
	}
	if keep := findKeep(active, jellyfinID, ""); keep != nil {
		status.ProtectedUntil, status.DeleteAt = keep.ProtectedUntil, nil
	}
	pending, err := e.db.GetPendingLibraryKeeps(ctx)
	if err != nil {
		return nil, err
	}
	status.KeepRequested = status.KeepRequested || findKeep(pending, jellyfinID, "") != nil
	status.Forever = IsForever(status.ProtectedUntil)

	switch _, err := e.db.GetActiveDeletionRequestByJellyfinID(ctx, jellyfinID); {
	case err == nil:
		status.DeletionRequested = true
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, err
	}

	if username != "" {
		var media *database.Media
		if m, ok := queued[jellyfinID]; ok {
			media = &m
		}
		if status.Yours, err = e.titleAnswer(ctx, jellyfinID, username, media); err != nil {
			return nil, err
		}
	}
	return status, nil
}
