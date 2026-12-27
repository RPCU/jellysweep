package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"github.com/jon4hz/jellysweep/internal/api/models"
	"github.com/jon4hz/jellysweep/internal/engine/arr"
	"github.com/jon4hz/jellysweep/internal/engine/jellyfin"
	"golang.org/x/sync/errgroup"
)

const (
	// librarySizeTTL is how long the library size index is reused before it is
	// rebuilt from Jellyfin and the arrs, in the background.
	librarySizeTTL = 5 * time.Minute
	// librarySizeMaxAge is when nobody gets the old index any more.
	librarySizeMaxAge = time.Hour
)

// librarySizeIndex caches every movie and series of the enabled libraries with
// its size on disk, for the library browser.
type librarySizeIndex struct {
	mu      sync.Mutex
	builtAt time.Time
	// renewing is set while a rebuild runs in the background.
	renewing bool
	items    []arr.JellyfinItem
	sizes    map[string]int64 // Jellyfin ID -> bytes on disk
}

// librarySizes returns all library items and their sizes on disk. An index that
// is a little old is still returned, and renewed for the next time.
func (e *Engine) librarySizes(ctx context.Context) ([]arr.JellyfinItem, map[string]int64, error) {
	idx := &e.sizeIndex
	idx.mu.Lock()
	defer idx.mu.Unlock()
	age := time.Since(idx.builtAt)
	if idx.sizes != nil && age < librarySizeMaxAge {
		if age >= librarySizeTTL && !idx.renewing {
			idx.renewing = true
			go e.renewLibrarySizes(context.WithoutCancel(ctx))
		}
		return idx.items, idx.sizes, nil
	}

	items, sizes, err := e.buildLibrarySizes(ctx)
	if err != nil {
		return nil, nil, err
	}
	idx.items, idx.sizes, idx.builtAt = items, sizes, time.Now()
	return items, sizes, nil
}

func (e *Engine) renewLibrarySizes(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	items, sizes, err := e.buildLibrarySizes(ctx)

	idx := &e.sizeIndex
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.renewing = false
	if err != nil {
		log.Warn("Failed to renew the library sizes", "error", err)
		return
	}
	idx.items, idx.sizes, idx.builtAt = items, sizes, time.Now()
}

// buildLibrarySizes takes the sizes from Radarr/Sonarr (sizeOnDisk), so series
// have one too; movies the arrs do not manage fall back to Jellyfin's media
// source sizes.
func (e *Engine) buildLibrarySizes(ctx context.Context) ([]arr.JellyfinItem, map[string]int64, error) {
	items, err := e.jellyfin.GetJellyfinItems(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list jellyfin items: %w", err)
	}

	arrs := []arr.Arrer{e.radarr, e.sonarr}
	results := make([][]arr.MediaItem, len(arrs))
	var g errgroup.Group
	for i, a := range arrs {
		if a == nil {
			continue
		}
		g.Go(func() error {
			mediaItems, err := a.GetItems(ctx, items)
			if err != nil {
				log.Warn("Failed to get arr sizes for the library browser", "error", err)
				return nil
			}
			results[i] = mediaItems
			return nil
		})
	}
	_ = g.Wait()

	sizes := make(map[string]int64, len(items))
	for _, m := range slices.Concat(results...) {
		size := m.MovieResource.Statistics.GetSizeOnDisk()
		if size == 0 {
			size = m.MovieResource.GetSizeOnDisk()
		}
		if m.MediaType == models.MediaTypeTV {
			size = m.SeriesResource.Statistics.GetSizeOnDisk()
		}
		if size > 0 {
			sizes[m.JellyfinID] = size
		}
	}
	for _, item := range items {
		if _, ok := sizes[item.GetId()]; !ok {
			if size := jellyfin.ItemFileSize(item); size > 0 {
				sizes[item.GetId()] = size
			}
		}
	}
	return items, sizes, nil
}

// browseBySize returns one page of the enabled libraries' items, largest on
// disk first. Jellyfin cannot sort by size, so the whole library is filtered
// and sorted here.
func (e *Engine) browseBySize(ctx context.Context, q LibraryQuery, page int) ([]arr.JellyfinItem, int, map[string]int64, error) {
	all, sizes, err := e.librarySizes(ctx)
	if err != nil {
		return nil, 0, nil, err
	}
	query := strings.ToLower(strings.TrimSpace(q.Query))
	matches := make([]arr.JellyfinItem, 0, len(all))
	for _, item := range all {
		if q.Library != "" && item.ParentLibraryName != q.Library {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(item.GetName()), query) {
			continue
		}
		matches = append(matches, item)
	}
	slices.SortStableFunc(matches, func(a, b arr.JellyfinItem) int {
		if c := cmp.Compare(sizes[b.GetId()], sizes[a.GetId()]); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.GetName()), strings.ToLower(b.GetName()))
	})
	lo := min((page-1)*libraryPageSize, len(matches))
	hi := min(lo+libraryPageSize, len(matches))
	return matches[lo:hi], len(matches), sizes, nil
}
