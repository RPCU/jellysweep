package discord

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jon4hz/jellysweep/internal/config"
)

func TestSendDeletionRequest(t *testing.T) {
	var got payload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := NewClient(&config.DiscordConfig{WebhookURL: srv.URL, Timeout: 5}, "https://jellysweep.example/")
	err := c.SendDeletionRequest(t.Context(), DeletionRequest{
		Title: "Some Movie", Year: 2001, MediaType: "movie", Library: "Movies", Username: "alice",
	})
	if err != nil {
		t.Fatalf("SendDeletionRequest: %v", err)
	}
	if len(got.Embeds) != 1 {
		t.Fatalf("want 1 embed, got %d", len(got.Embeds))
	}
	e := got.Embeds[0]
	if !strings.Contains(e.Title, "Some Movie (2001)") || !strings.Contains(e.Title, "🎬") {
		t.Errorf("title = %q", e.Title)
	}
	if e.URL != "https://jellysweep.example/admin" || e.Color != colorPending {
		t.Errorf("url = %q color = %#x", e.URL, e.Color)
	}
	if len(e.Fields) != 2 || e.Fields[0].Value != "alice" || e.Fields[1].Value != "Movies" {
		t.Errorf("fields = %+v", e.Fields)
	}
}

func TestSendDeletionRequestAutoApproved(t *testing.T) {
	var got payload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := NewClient(&config.DiscordConfig{WebhookURL: srv.URL, Timeout: 5}, "")
	if err := c.SendDeletionRequest(t.Context(), DeletionRequest{Title: "Show", MediaType: "tv", AutoApproved: true}); err != nil {
		t.Fatal(err)
	}
	if e := got.Embeds[0]; e.Color != colorApproved || e.URL != "" || !strings.Contains(e.Title, "📺 Show") {
		t.Errorf("embed = %+v", e)
	}
}

func TestSendDeletionRequestError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad webhook", http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClient(&config.DiscordConfig{WebhookURL: srv.URL, Timeout: 5}, "")
	err := c.SendDeletionRequest(t.Context(), DeletionRequest{Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("want 404 error, got %v", err)
	}
}
