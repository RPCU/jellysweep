package database

import (
	"context"

	"charm.land/log/v2"
	"gorm.io/gorm"
)

type RequestStatus string

const (
	RequestStatusPending     RequestStatus = "pending"
	RequestStatusUnavailable RequestStatus = "unavailable"
	RequestStatusApproved    RequestStatus = "approved"
	RequestStatusDenied      RequestStatus = "denied"
)

// Request represents a media keep request made by a user.
type Request struct {
	gorm.Model
	MediaID uint          `gorm:"not null;index;unique"`
	Status  RequestStatus `gorm:"not null;default:'pending';index"`
	UserID  uint          `gorm:"not null;index"`
	User    User
	// WantsForever is what the user asked for; the admin decides.
	WantsForever bool `gorm:"not null;default:false"`
}

func (c *Client) CreateRequest(ctx context.Context, mediaID uint, userID uint, wantsForever bool) (*Request, error) {
	request := Request{
		MediaID:      mediaID,
		UserID:       userID,
		WantsForever: wantsForever,
	}
	if err := c.db.WithContext(ctx).Create(&request).Error; err != nil {
		return nil, err
	}
	return &request, nil
}

func (c *Client) UpdateRequestStatus(ctx context.Context, requestID uint, status RequestStatus) error {
	result := c.db.WithContext(ctx).Model(&Request{}).Where("id = ?", requestID).Update("status", status)
	if result.Error != nil {
		log.Error("failed to update request status", "error", result.Error)
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}
