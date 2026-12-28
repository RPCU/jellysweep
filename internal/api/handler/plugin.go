package handler

import (
	"net/http"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/gin-gonic/gin"
	"github.com/jon4hz/jellysweep/internal/database"
	"github.com/jon4hz/jellysweep/internal/engine"
)

type PluginHandler struct {
	engine *engine.Engine
}

func NewPlugin(e *engine.Engine) *PluginHandler {
	return &PluginHandler{
		engine: e,
	}
}

// GetHealth checks the health of the plugin and returns a JSON response.
func (h *PluginHandler) GetHealth(c *gin.Context) {
	// This is a placeholder for plugin health check
	// In a real implementation, you would check the plugin's status
	c.JSON(200, gin.H{"status": "ok"})
}

// PluginRequestBody is who asks for something with the buttons in Jellyfin.
type PluginRequestBody struct {
	Username string `json:"username"`
	IsAdmin  bool   `json:"is_admin"` // a Jellyfin administrator, who may delete the title there anyway
}

// RequestDeletion requests the deletion of a library item for a Jellyfin user.
// The plugin vouches for the user with the API key.
func (h *PluginHandler) RequestDeletion(c *gin.Context) {
	body, ok := pluginRequest(c)
	if !ok {
		return
	}
	autoApproved, err := h.engine.RequestDeletionAs(c.Request.Context(), c.Param("jellyfinId"), body.Username, body.IsAdmin)
	answerDeletionRequest(c, autoApproved, err)
}

// RequestKeep requests the protection of a library item for a Jellyfin user.
func (h *PluginHandler) RequestKeep(c *gin.Context) {
	body, ok := pluginRequest(c)
	if !ok {
		return
	}
	autoApproved, err := h.engine.RequestKeepAs(c.Request.Context(), c.Param("jellyfinId"), body.Username, body.IsAdmin, wantsForever(c))
	answerKeepRequest(c, autoApproved, err)
}

// GetTitle says what is planned for a library item, and with ?username= what
// became of that user's own request.
func (h *PluginHandler) GetTitle(c *gin.Context) {
	status, err := h.engine.GetTitleStatus(c.Request.Context(), c.Param("jellyfinId"), c.Query("username"))
	if err != nil {
		log.Error("Title status failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Failed to look up the title")
		return
	}
	c.JSON(http.StatusOK, status)
}

// leavingSoon is how far ahead people are told that a title goes.
const leavingSoon = 14 * 24 * time.Hour

// GetLeaving lists the titles that are deleted within two weeks.
func (h *PluginHandler) GetLeaving(c *gin.Context) {
	leaving, err := h.engine.GetLeaving(c.Request.Context(), leavingSoon)
	if err != nil {
		log.Error("Titles that leave soon failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Failed to look up what leaves soon")
		return
	}
	c.JSON(http.StatusOK, gin.H{"titles": leaving})
}

func pluginRequest(c *gin.Context) (PluginRequestBody, bool) {
	var body PluginRequestBody
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.Username) == "" {
		jsonError(c, http.StatusBadRequest, "Username is required")
		return body, false
	}
	return body, true
}

// CheckMediaItemRequest represents the request structure for checking a media item.
type CheckMediaItemRequest struct {
	Name           string             `json:"name"`
	ProductionYear int                `json:"production_year"`
	MediaType      database.MediaType `json:"media_type"`
}

// CheckMediaItemResponse represents the response structure for checking a media item.
type CheckMediaItemResponse struct {
	DeletionDate time.Time `json:"deletion_date"`
}

// CheckMediaItem checks if a media item is marked for deletion and returns the deletion date.
func (h *PluginHandler) CheckMediaItem(c *gin.Context) {
	var request CheckMediaItemRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request format"})
		return
	}

	// Validate media type
	if request.MediaType != database.MediaTypeMovie && request.MediaType != database.MediaTypeTV {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Media type must be 'movie' or 'tv'"})
		return
	}

	if strings.TrimSpace(request.Name) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Name is required"})
		return
	}

	// Get all media items marked for deletion
	markedItems, err := h.engine.GetMediaItemsByMediaType(c.Request.Context(), request.MediaType)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to retrieve marked media items"})
		return
	}

	// Search through all libraries for a matching item
	for _, item := range markedItems {
		// Match by type first
		if item.MediaType != request.MediaType {
			continue
		}

		// Match by title (case-insensitive)
		if !strings.EqualFold(item.Title, request.Name) {
			continue
		}

		// Match by year if provided
		if request.ProductionYear > 0 && int(item.Year) != request.ProductionYear {
			continue
		}

		estimatedDeleteAt := item.EstimatedDeleteAt
		if estimatedDeleteAt.IsZero() {
			estimatedDeleteAt = item.DefaultDeleteAt
		}

		// Found a match - return the deletion date
		response := CheckMediaItemResponse{
			DeletionDate: estimatedDeleteAt,
		}
		c.JSON(http.StatusOK, response)
		return
	}

	// No matching item found marked for deletion
	c.JSON(http.StatusNotFound, gin.H{"error": "Media item not found or not marked for deletion"})
}
