package database

import (
	"context"
	"time"

	"charm.land/log/v2"
	"gorm.io/gorm"
)

const (
	// RequestStatusCanceled marks a request its author withdrew before a decision.
	RequestStatusCanceled RequestStatus = "canceled"
	// RequestStatusEnded marks an approved keep whose protection an admin ended early.
	RequestStatusEnded RequestStatus = "ended"
)

// LibraryKeep represents a user's request to protect a library item that is
// not in the deletion queue. Unlike Request, it has no media row to hang on.
type LibraryKeep struct {
	gorm.Model
	JellyfinID string `gorm:"not null;index"`
	// ProviderKey identifies the title whatever its Jellyfin ID, which changes
	// when its file is replaced: "tmdb:<id>" for movies, "tvdb:<id>" for series,
	// empty if unknown.
	ProviderKey string `gorm:"index"`
	LibraryName string
	Title       string
	Year        int32
	MediaType   MediaType
	Status      RequestStatus `gorm:"not null;default:'pending';index"`
	UserID      uint          `gorm:"not null;index"`
	User        User
	// WantsForever is what the user asked for; the admin decides.
	WantsForever bool `gorm:"not null;default:false"`
	// ProtectedUntil is set once approved.
	ProtectedUntil *time.Time
}

// LibraryKeepDB defines the interface for library-keep database operations.
type LibraryKeepDB interface {
	CreateLibraryKeep(ctx context.Context, keep *LibraryKeep) error
	GetLibraryKeepByID(ctx context.Context, id uint) (*LibraryKeep, error)
	GetPendingLibraryKeeps(ctx context.Context) ([]LibraryKeep, error)
	GetActiveLibraryKeeps(ctx context.Context) ([]LibraryKeep, error)
	GetLibraryKeepsByUser(ctx context.Context, userID uint) ([]LibraryKeep, error)
	GetRecentSettledLibraryKeeps(ctx context.Context, limit int) ([]LibraryKeep, error)
	UpdateLibraryKeep(ctx context.Context, keep *LibraryKeep) error
}

// CreateLibraryKeep stores a new keep request.
func (c *Client) CreateLibraryKeep(ctx context.Context, keep *LibraryKeep) error {
	if err := c.db.WithContext(ctx).Create(keep).Error; err != nil {
		log.Error("failed to create library keep", "error", err)
		return err
	}
	return nil
}

// GetLibraryKeepByID returns a keep request with its user.
func (c *Client) GetLibraryKeepByID(ctx context.Context, id uint) (*LibraryKeep, error) {
	var keep LibraryKeep
	if err := c.db.WithContext(ctx).Preload("User").First(&keep, id).Error; err != nil {
		return nil, err
	}
	return &keep, nil
}

func (c *Client) findLibraryKeeps(query *gorm.DB) ([]LibraryKeep, error) {
	var keeps []LibraryKeep
	if err := query.Find(&keeps).Error; err != nil {
		log.Error("failed to get library keeps", "error", err)
		return nil, err
	}
	return keeps, nil
}

// GetPendingLibraryKeeps returns the keep requests awaiting a decision, oldest first.
func (c *Client) GetPendingLibraryKeeps(ctx context.Context) ([]LibraryKeep, error) {
	return c.findLibraryKeeps(c.db.WithContext(ctx).Preload("User").
		Where("status = ?", RequestStatusPending).Order("created_at ASC"))
}

// GetActiveLibraryKeeps returns the approved keeps whose protection still runs.
func (c *Client) GetActiveLibraryKeeps(ctx context.Context) ([]LibraryKeep, error) {
	return c.findLibraryKeeps(c.db.WithContext(ctx).
		Where("status = ? AND protected_until > ?", RequestStatusApproved, time.Now()))
}

// GetLibraryKeepsByUser returns a user's keep requests, newest first.
func (c *Client) GetLibraryKeepsByUser(ctx context.Context, userID uint) ([]LibraryKeep, error) {
	return c.findLibraryKeeps(c.db.WithContext(ctx).
		Where("user_id = ?", userID).Order("created_at DESC"))
}

// GetRecentSettledLibraryKeeps returns the latest decided keep requests, newest first.
func (c *Client) GetRecentSettledLibraryKeeps(ctx context.Context, limit int) ([]LibraryKeep, error) {
	return c.findLibraryKeeps(c.db.WithContext(ctx).Preload("User").
		Where("status <> ?", RequestStatusPending).Order("updated_at DESC").Limit(limit))
}

// UpdateLibraryKeep saves the status and protection date of a keep request.
func (c *Client) UpdateLibraryKeep(ctx context.Context, keep *LibraryKeep) error {
	result := c.db.WithContext(ctx).Model(&LibraryKeep{}).Where("id = ?", keep.ID).
		Updates(map[string]any{"status": keep.Status, "protected_until": keep.ProtectedUntil})
	if result.Error != nil {
		log.Error("failed to update library keep", "error", result.Error)
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}
