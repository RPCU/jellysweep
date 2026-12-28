package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"charm.land/log/v2"
	"github.com/gin-gonic/gin"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine"
)

// libraryKeepItem is a keep request as shown in the UI.
type libraryKeepItem struct {
	ID             uint       `json:"id"`
	JellyfinID     string     `json:"jellyfinId"`
	Title          string     `json:"title"`
	Year           int32      `json:"year"`
	MediaType      string     `json:"mediaType"`
	LibraryName    string     `json:"libraryName"`
	Status         string     `json:"status"`
	Username       string     `json:"username,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	ProtectedUntil *time.Time `json:"protectedUntil,omitempty"`
	Forever        bool       `json:"forever,omitempty"`
	WantsForever   bool       `json:"wantsForever,omitempty"`
}

func toLibraryKeepItems(keeps []database.LibraryKeep, withUser bool) []libraryKeepItem {
	items := make([]libraryKeepItem, 0, len(keeps))
	for _, k := range keeps {
		item := libraryKeepItem{
			ID:             k.ID,
			JellyfinID:     k.JellyfinID,
			Title:          k.Title,
			Year:           k.Year,
			MediaType:      string(k.MediaType),
			LibraryName:    k.LibraryName,
			Status:         string(k.Status),
			CreatedAt:      k.CreatedAt,
			ProtectedUntil: k.ProtectedUntil,
			Forever:        engine.IsForever(k.ProtectedUntil),
			WantsForever:   k.WantsForever,
		}
		if withUser {
			item.Username = k.User.Username
		}
		items = append(items, item)
	}
	return items
}

// wantsForever tells whether a keep request asks for a protection without an end.
func wantsForever(c *gin.Context) bool {
	return c.Query("forever") == "1"
}

// RequestKeep requests the protection of a library item.
func (h *Handler) RequestKeep(c *gin.Context) {
	user := getUser(c)
	if user == nil {
		return
	}
	autoApproved, err := h.engine.RequestKeep(c.Request.Context(), c.Param("jellyfinId"), user.ID, user.Username, user.IsAdmin, wantsForever(c))
	answerKeepRequest(c, autoApproved, err)
}

// answerKeepRequest says what became of a new keep request.
func answerKeepRequest(c *gin.Context, autoApproved bool, err error) {
	if err != nil {
		switch {
		case errors.Is(err, engine.ErrKeepAlreadyRequested),
			errors.Is(err, engine.ErrRequestAlreadyProcessed),
			errors.Is(err, engine.ErrUnkeepableMedia),
			errors.Is(err, engine.ErrItemProtected):
			jsonError(c, http.StatusConflict, err.Error())
		case errors.Is(err, engine.ErrItemNotInLibrary):
			jsonError(c, http.StatusNotFound, err.Error())
		default:
			log.Error("Keep request failed", "error", err)
			jsonError(c, http.StatusInternalServerError, "Failed to request protection")
		}
		return
	}
	message := "Keep request submitted for admin review"
	if autoApproved {
		message = "Protected: it will not be picked for deletion"
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": message, "autoApproved": autoApproved})
}

// GetMyLibraryKeeps returns the current user's keep requests.
func (h *Handler) GetMyLibraryKeeps(c *gin.Context) {
	user := getUser(c)
	if user == nil {
		return
	}
	keeps, err := h.engine.GetUserLibraryKeeps(c.Request.Context(), user.ID)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to get keep requests")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "requests": toLibraryKeepItems(keeps, false)})
}

// CancelLibraryKeep withdraws the current user's pending keep request.
func (h *Handler) CancelLibraryKeep(c *gin.Context) {
	cancelRequest(c, h.engine.CancelLibraryKeep)
}

// CancelDeletionRequest withdraws the current user's pending deletion request.
func (h *Handler) CancelDeletionRequest(c *gin.Context) {
	cancelRequest(c, h.engine.CancelDeletionRequest)
}

// GetLibraryKeeps returns the keep requests awaiting a decision and the latest settled ones.
func (h *AdminHandler) GetLibraryKeeps(c *gin.Context) {
	pending, err := h.engine.GetPendingLibraryKeeps(c.Request.Context())
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to get keep requests")
		return
	}
	recent, err := h.engine.GetRecentLibraryKeeps(c.Request.Context(), recentDeletionRequests)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to get keep requests")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success":  true,
		"requests": toLibraryKeepItems(pending, true),
		"recent":   toLibraryKeepItems(recent, true),
	})
}

// AcceptLibraryKeep approves a keep request.
func (h *AdminHandler) AcceptLibraryKeep(c *gin.Context) {
	h.changeLibraryKeep(c, "Protected: it will not be picked for deletion", func(c *gin.Context, adminID, id uint) error {
		return h.engine.HandleLibraryKeep(c.Request.Context(), adminID, id, engine.KeepDecisionAccept)
	})
}

// AcceptLibraryKeepForever approves a keep request without an end.
func (h *AdminHandler) AcceptLibraryKeepForever(c *gin.Context) {
	h.changeLibraryKeep(c, "Protected forever", func(c *gin.Context, adminID, id uint) error {
		return h.engine.HandleLibraryKeep(c.Request.Context(), adminID, id, engine.KeepDecisionForever)
	})
}

// KeepForever protects any library item without an end.
func (h *AdminHandler) KeepForever(c *gin.Context) {
	user := getUser(c)
	if user == nil {
		return
	}
	switch err := h.engine.KeepForever(c.Request.Context(), c.Param("jellyfinId"), user.ID); {
	case err == nil:
		jsonSuccess(c, "Protected forever")
	case errors.Is(err, engine.ErrItemProtected):
		jsonError(c, http.StatusConflict, "This is already protected forever")
	case errors.Is(err, engine.ErrItemNotInLibrary):
		jsonError(c, http.StatusNotFound, err.Error())
	default:
		log.Error("Keep forever failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Failed to protect this title")
	}
}

// DeclineLibraryKeep denies a keep request.
func (h *AdminHandler) DeclineLibraryKeep(c *gin.Context) {
	h.changeLibraryKeep(c, "Keep request declined", func(c *gin.Context, adminID, id uint) error {
		return h.engine.HandleLibraryKeep(c.Request.Context(), adminID, id, engine.KeepDecisionDecline)
	})
}

// EndLibraryKeep ends an approved keep's protection.
func (h *AdminHandler) EndLibraryKeep(c *gin.Context) {
	h.changeLibraryKeep(c, "Protection ended", func(c *gin.Context, adminID, id uint) error {
		return h.engine.EndLibraryKeep(c.Request.Context(), adminID, id)
	})
}

func (h *AdminHandler) changeLibraryKeep(c *gin.Context, message string, change func(c *gin.Context, adminID, id uint) error) {
	user := getUser(c)
	if user == nil {
		return
	}
	id, err := parseUintParam(c.Param("id"))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Invalid request ID")
		return
	}
	if err := change(c, user.ID, id); err != nil {
		jsonError(c, http.StatusBadRequest, err.Error())
		return
	}
	jsonSuccess(c, message)
}

func cancelRequest(c *gin.Context, cancel func(ctx context.Context, userID, id uint) error) {
	user := getUser(c)
	if user == nil {
		return
	}
	id, err := parseUintParam(c.Param("id"))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Invalid request ID")
		return
	}
	switch err := cancel(c.Request.Context(), user.ID, id); {
	case err == nil:
		jsonSuccess(c, "Request canceled")
	case errors.Is(err, engine.ErrNotYourRequest):
		jsonError(c, http.StatusNotFound, err.Error())
	case errors.Is(err, engine.ErrKeepNotPending), errors.Is(err, engine.ErrDeletionRequestNotPending):
		jsonError(c, http.StatusConflict, err.Error())
	default:
		log.Error("Cancel failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Failed to cancel the request")
	}
}
