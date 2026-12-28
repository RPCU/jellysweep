package handler

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"charm.land/log/v2"
	"github.com/gin-gonic/gin"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine"
)

// deletionRequestItem is a deletion request as shown in the UI.
type deletionRequestItem struct {
	ID          uint      `json:"id"`
	JellyfinID  string    `json:"jellyfinId"`
	Title       string    `json:"title"`
	Year        int32     `json:"year"`
	MediaType   string    `json:"mediaType"`
	LibraryName string    `json:"libraryName"`
	Status      string    `json:"status"`
	Username    string    `json:"username,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

func toDeletionRequestItems(requests []database.DeletionRequest, withUser bool) []deletionRequestItem {
	items := make([]deletionRequestItem, 0, len(requests))
	for _, r := range requests {
		item := deletionRequestItem{
			ID:          r.ID,
			JellyfinID:  r.JellyfinID,
			Title:       r.Title,
			Year:        r.Year,
			MediaType:   string(r.MediaType),
			LibraryName: r.LibraryName,
			Status:      string(r.Status),
			CreatedAt:   r.CreatedAt,
		}
		if withUser {
			item.Username = r.User.Username
		}
		items = append(items, item)
	}
	return items
}

// BrowseLibrary returns a page of the library browser.
func (h *Handler) BrowseLibrary(c *gin.Context) {
	if getUser(c) == nil {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	result, err := h.engine.BrowseLibrary(c.Request.Context(), engine.LibraryQuery{
		Library: c.Query("library"),
		Query:   c.Query("q"),
		Sort:    c.Query("sort"),
		Page:    page,
	})
	if err != nil {
		log.Error("Library browse failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Failed to load the library")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "page": result})
}

// jellyfinIDPattern matches Jellyfin item IDs (GUIDs, with or without dashes).
var jellyfinIDPattern = regexp.MustCompile(`^[0-9a-fA-F-]{32,36}$`)

// LibraryImage serves a library item's poster.
func (h *Handler) LibraryImage(c *gin.Context) {
	id := c.Param("jellyfinId")
	if !jellyfinIDPattern.MatchString(id) {
		c.Status(http.StatusBadRequest)
		return
	}
	_ = h.engine.ServeLibraryImage(c.Request.Context(), id, c.Writer, c.Request) // errors are already answered
}

// RequestDeletion requests the deletion of a library item.
func (h *Handler) RequestDeletion(c *gin.Context) {
	user := getUser(c)
	if user == nil {
		return
	}

	autoApproved, err := h.engine.RequestDeletion(c.Request.Context(), c.Param("jellyfinId"), user.ID, user.Username, user.IsAdmin)
	answerDeletionRequest(c, autoApproved, err)
}

// answerDeletionRequest says what became of a new deletion request.
func answerDeletionRequest(c *gin.Context, autoApproved bool, err error) {
	if err != nil {
		switch {
		case errors.Is(err, engine.ErrDeletionAlreadyRequested),
			errors.Is(err, engine.ErrAlreadyScheduled),
			errors.Is(err, engine.ErrItemProtected):
			jsonError(c, http.StatusConflict, err.Error())
		case errors.Is(err, engine.ErrItemNotInLibrary):
			jsonError(c, http.StatusNotFound, err.Error())
		default:
			log.Error("Deletion request failed", "error", err)
			jsonError(c, http.StatusInternalServerError, "Failed to request deletion")
		}
		return
	}

	message := "Deletion request submitted for admin review"
	if autoApproved {
		message = "Deletion approved: the item is queued at the next cleanup run"
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": message, "autoApproved": autoApproved})
}

// GetMyDeletionRequests returns the current user's deletion requests.
func (h *Handler) GetMyDeletionRequests(c *gin.Context) {
	user := getUser(c)
	if user == nil {
		return
	}
	requests, err := h.engine.GetUserDeletionRequests(c.Request.Context(), user.ID)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to get deletion requests")
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "requests": toDeletionRequestItems(requests, false)})
}

// GetDeletionRequests returns the deletion requests awaiting a decision and the latest settled ones.
func (h *AdminHandler) GetDeletionRequests(c *gin.Context) {
	requests, err := h.engine.GetPendingDeletionRequests(c.Request.Context())
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to get deletion requests")
		return
	}
	recent, err := h.engine.GetRecentDeletionRequests(c.Request.Context(), recentDeletionRequests)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Failed to get deletion requests")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success":  true,
		"requests": toDeletionRequestItems(requests, true),
		"recent":   toDeletionRequestItems(recent, true),
	})
}

// recentDeletionRequests is how many settled requests the admin panel lists.
const recentDeletionRequests = 30

// AcceptDeletionRequest approves a deletion request.
func (h *AdminHandler) AcceptDeletionRequest(c *gin.Context) {
	h.decideDeletionRequest(c, true)
}

// DeclineDeletionRequest denies a deletion request.
func (h *AdminHandler) DeclineDeletionRequest(c *gin.Context) {
	h.decideDeletionRequest(c, false)
}

func (h *AdminHandler) decideDeletionRequest(c *gin.Context, accept bool) {
	user := getUser(c)
	if user == nil {
		return
	}
	requestID, err := parseUintParam(c.Param("id"))
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Invalid request ID")
		return
	}
	if err := h.engine.HandleDeletionRequest(c.Request.Context(), user.ID, requestID, accept); err != nil {
		jsonError(c, http.StatusBadRequest, err.Error())
		return
	}
	if accept {
		jsonSuccess(c, "Deletion request approved: the item is queued at the next cleanup run")
	} else {
		jsonSuccess(c, "Deletion request declined")
	}
}
