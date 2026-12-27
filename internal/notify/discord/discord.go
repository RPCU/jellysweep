// Package discord posts jellysweep notifications to a Discord webhook.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/jon4hz/jellysweep/internal/config"
)

// Embed colors.
const (
	colorPending  = 0xF59E0B // amber: waits for an admin
	colorApproved = 0xEF4444 // red: goes straight to the deletion queue
	colorKept     = 0x22C55E // green: protected right away
)

// Client posts messages to a Discord webhook.
type Client struct {
	webhookURL string
	serverURL  string
	httpClient *http.Client
}

// NewClient creates a Discord webhook client. serverURL is jellysweep's public
// URL, linked from the messages (may be empty).
func NewClient(cfg *config.DiscordConfig, serverURL string) *Client {
	return &Client{
		webhookURL: cfg.WebhookURL,
		serverURL:  strings.TrimRight(serverURL, "/"),
		httpClient: &http.Client{Timeout: config.TimeoutDuration(cfg.Timeout)},
	}
}

type embedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type embed struct {
	Title       string       `json:"title"`
	Description string       `json:"description,omitempty"`
	URL         string       `json:"url,omitempty"`
	Color       int          `json:"color"`
	Fields      []embedField `json:"fields,omitempty"`
}

type payload struct {
	Username        string         `json:"username"`
	Embeds          []embed        `json:"embeds"`
	AllowedMentions map[string]any `json:"allowed_mentions"`
}

// DeletionRequest describes a new deletion request.
type DeletionRequest struct {
	Title        string
	Year         int32
	MediaType    string // "movie" or "tv"
	Library      string
	Username     string
	AutoApproved bool
}

// SendDeletionRequest posts a message about a new deletion request.
func (c *Client) SendDeletionRequest(ctx context.Context, r DeletionRequest) error {
	emoji := "📺"
	if r.MediaType == "movie" {
		emoji = "🎬"
	}
	title := r.Title
	if r.Year > 0 {
		title = fmt.Sprintf("%s (%d)", r.Title, r.Year)
	}

	e := embed{
		Title: fmt.Sprintf("🗑️ Deletion request: %s %s", emoji, title),
		Color: colorPending,
		Fields: []embedField{
			{Name: "Requested by", Value: r.Username, Inline: true},
			{Name: "Library", Value: r.Library, Inline: true},
		},
	}
	if r.AutoApproved {
		e.Color = colorApproved
		e.Description = "Requested by an admin: approved, queued at the next cleanup run."
	} else {
		e.Description = "Waiting for an admin to approve or decline it."
	}
	if c.serverURL != "" {
		if r.AutoApproved {
			e.URL = c.serverURL
		} else {
			e.URL = c.serverURL + "/admin"
		}
	}

	return c.send(ctx, payload{
		Username:        "Jellysweep",
		Embeds:          []embed{e},
		AllowedMentions: map[string]any{"parse": []string{}},
	})
}

// KeepRequest describes a new keep request.
type KeepRequest struct {
	Title        string
	Year         int32
	MediaType    string // "movie" or "tv"
	Library      string
	Username     string
	AutoApproved bool
	Queued       bool // already in the deletion queue
	Forever      bool // asked for a protection without an end
}

// SendKeepRequest posts a message about a new keep request.
func (c *Client) SendKeepRequest(ctx context.Context, r KeepRequest) error {
	emoji := "📺"
	if r.MediaType == "movie" {
		emoji = "🎬"
	}
	title := r.Title
	if r.Year > 0 {
		title = fmt.Sprintf("%s (%d)", r.Title, r.Year)
	}

	kind := "Keep request"
	if r.Forever {
		kind = "Keep forever request"
	}
	e := embed{
		Title: fmt.Sprintf("🛡️ %s: %s %s", kind, emoji, title),
		Color: colorPending,
		Fields: []embedField{
			{Name: "Requested by", Value: r.Username, Inline: true},
			{Name: "Library", Value: r.Library, Inline: true},
		},
		URL: c.serverURL,
	}
	switch {
	case r.AutoApproved:
		e.Color = colorKept
		e.Description = "Approved right away: it is protected from deletion."
	case r.Queued:
		e.Description = "In the deletion queue. Waiting for an admin to approve or decline."
	default:
		e.Description = "Not in the deletion queue. Waiting for an admin to approve or decline."
	}
	if c.serverURL != "" && !r.AutoApproved {
		e.URL = c.serverURL + "/admin"
	}

	return c.send(ctx, payload{
		Username:        "Jellysweep",
		Embeds:          []embed{e},
		AllowedMentions: map[string]any{"parse": []string{}},
	})
}

func (c *Client) send(ctx context.Context, p payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("failed to marshal discord payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("failed to create discord request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to send discord message: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("discord webhook returned %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}
