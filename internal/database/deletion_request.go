package database

import (
	"context"

	"charm.land/log/v2"
	"gorm.io/gorm"
)

const (
	// RequestStatusQueued marks a deletion request whose media item was added to
	// the deletion queue. Only used by deletion requests.
	RequestStatusQueued RequestStatus = "queued"
)

// DeletionRequest represents a user's request to delete a library item that is
// not necessarily marked for deletion yet. Unlike keep requests, it is keyed by
// the Jellyfin ID because the media row only exists once the item is queued.
type DeletionRequest struct {
	gorm.Model
	JellyfinID  string `gorm:"not null;index"`
	LibraryName string
	Title       string
	Year        int32
	MediaType   MediaType
	Status      RequestStatus `gorm:"not null;default:'pending';index"`
	UserID      uint          `gorm:"not null;index"`
	User        User
	// ID of the media row created when the request was queued.
	MediaID *uint
}

// DeletionRequestDB defines the interface for deletion-request database operations.
type DeletionRequestDB interface {
	CreateDeletionRequest(ctx context.Context, request *DeletionRequest) error
	GetDeletionRequestByID(ctx context.Context, id uint) (*DeletionRequest, error)
	GetDeletionRequests(ctx context.Context, statuses ...RequestStatus) ([]DeletionRequest, error)
	GetDeletionRequestsByUser(ctx context.Context, userID uint) ([]DeletionRequest, error)
	GetRecentSettledDeletionRequests(ctx context.Context, limit int) ([]DeletionRequest, error)
	GetActiveDeletionRequestByJellyfinID(ctx context.Context, jellyfinID string) (*DeletionRequest, error)
	UpdateDeletionRequest(ctx context.Context, request *DeletionRequest) error
	SetMediaUserRequested(ctx context.Context, mediaID uint) error
}

// activeDeletionStatuses are the statuses of a request that has not been settled yet.
var activeDeletionStatuses = []RequestStatus{RequestStatusPending, RequestStatusApproved}

// CreateDeletionRequest stores a new deletion request.
func (c *Client) CreateDeletionRequest(ctx context.Context, request *DeletionRequest) error {
	if err := c.db.WithContext(ctx).Create(request).Error; err != nil {
		log.Error("failed to create deletion request", "error", err)
		return err
	}
	return nil
}

// GetDeletionRequestByID returns a deletion request with its user.
func (c *Client) GetDeletionRequestByID(ctx context.Context, id uint) (*DeletionRequest, error) {
	var request DeletionRequest
	if err := c.db.WithContext(ctx).Preload("User").First(&request, id).Error; err != nil {
		return nil, err
	}
	return &request, nil
}

// GetDeletionRequests returns deletion requests, oldest first, optionally filtered by status.
func (c *Client) GetDeletionRequests(ctx context.Context, statuses ...RequestStatus) ([]DeletionRequest, error) {
	var requests []DeletionRequest
	query := c.db.WithContext(ctx).Preload("User").Order("created_at ASC")
	if len(statuses) > 0 {
		query = query.Where("status IN ?", statuses)
	}
	if err := query.Find(&requests).Error; err != nil {
		log.Error("failed to get deletion requests", "error", err)
		return nil, err
	}
	return requests, nil
}

// GetDeletionRequestsByUser returns a user's deletion requests, newest first.
func (c *Client) GetDeletionRequestsByUser(ctx context.Context, userID uint) ([]DeletionRequest, error) {
	var requests []DeletionRequest
	if err := c.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at DESC").Find(&requests).Error; err != nil {
		log.Error("failed to get deletion requests by user", "error", err)
		return nil, err
	}
	return requests, nil
}

// GetRecentSettledDeletionRequests returns the latest requests that are no
// longer pending, newest first.
func (c *Client) GetRecentSettledDeletionRequests(ctx context.Context, limit int) ([]DeletionRequest, error) {
	var requests []DeletionRequest
	err := c.db.WithContext(ctx).Preload("User").
		Where("status <> ?", RequestStatusPending).
		Order("updated_at DESC").Limit(limit).
		Find(&requests).Error
	if err != nil {
		log.Error("failed to get recent deletion requests", "error", err)
		return nil, err
	}
	return requests, nil
}

// GetActiveDeletionRequestByJellyfinID returns the pending or approved request
// for a Jellyfin item, or gorm.ErrRecordNotFound.
func (c *Client) GetActiveDeletionRequestByJellyfinID(ctx context.Context, jellyfinID string) (*DeletionRequest, error) {
	var request DeletionRequest
	err := c.db.WithContext(ctx).
		Where("jellyfin_id = ? AND status IN ?", jellyfinID, activeDeletionStatuses).
		First(&request).Error
	if err != nil {
		return nil, err
	}
	return &request, nil
}

// UpdateDeletionRequest saves the status and media link of a deletion request.
func (c *Client) UpdateDeletionRequest(ctx context.Context, request *DeletionRequest) error {
	result := c.db.WithContext(ctx).Model(&DeletionRequest{}).Where("id = ?", request.ID).
		Updates(map[string]any{"status": request.Status, "media_id": request.MediaID})
	if result.Error != nil {
		log.Error("failed to update deletion request", "error", result.Error)
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// SetMediaUserRequested flags a queued media item as requested for deletion by a user.
func (c *Client) SetMediaUserRequested(ctx context.Context, mediaID uint) error {
	result := c.db.WithContext(ctx).Model(&Media{}).Where("id = ?", mediaID).Update("user_requested", true)
	if result.Error != nil {
		log.Error("failed to flag media as user requested", "error", result.Error)
		return result.Error
	}
	return nil
}
