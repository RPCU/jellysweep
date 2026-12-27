package jellyfin

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jon4hz/jellysweep/internal/engine/arr"
	jellyfin "github.com/sj14/jellyfin-go/api"
	"golang.org/x/sync/errgroup"
)

// Browse sort orders.
const (
	BrowseSortOldest = "oldest" // date added, oldest first (default)
	BrowseSortNewest = "newest" // date added, newest first
	BrowseSortTitle  = "title"
	BrowseSortYear   = "year" // release year, oldest first
	// BrowseSortSize sorts by size on disk, largest first. Jellyfin cannot
	// sort by size: the engine sorts the whole library itself.
	BrowseSortSize = "size"
)

// BrowseOptions selects a page of movies and series from the enabled libraries.
type BrowseOptions struct {
	Library string // empty = every enabled library
	Query   string // optional name search
	Sort    string
	Offset  int32
	Limit   int32
}

// BrowseItems returns one page of movies and series and the total match count.
func (c *Client) BrowseItems(ctx context.Context, opts BrowseOptions) ([]arr.JellyfinItem, int32, error) {
	sortBy, order := browseSort(opts.Sort)
	folders, err := c.enabledFolders(ctx, opts.Library)
	if err != nil {
		return nil, 0, err
	}

	// Jellyfin cannot leave out other servers' titles, so each library is
	// listed whole, then they are merged, sorted together and sliced here.
	results := make([][]arr.JellyfinItem, len(folders))
	g, gctx := errgroup.WithContext(ctx)
	for i, folder := range folders {
		g.Go(func() (err error) {
			results[i], err = c.queryLibrary(gctx, folder, func(req jellyfin.ApiGetItemsRequest) jellyfin.ApiGetItemsRequest {
				if opts.Query != "" {
					req = req.SearchTerm(opts.Query)
				}
				return req.SortBy(sortBy).SortOrder(order).
					Fields([]jellyfin.ItemFields{jellyfin.ITEMFIELDS_DATE_CREATED, jellyfin.ITEMFIELDS_MEDIA_SOURCES, jellyfin.ITEMFIELDS_PROVIDER_IDS})
			})
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, 0, err
	}
	items := slices.Concat(results...)
	total := len(items)
	if len(folders) > 1 {
		slices.SortStableFunc(items, browseCompare(opts.Sort))
	}
	lo := min(int(opts.Offset), total)
	hi := min(lo+int(opts.Limit), total)
	return items[lo:hi], int32(total), nil //nolint:gosec // a library's title count
}

// isFromOtherServer tells whether an item is only a link to another server's
// media (federation plugins: path "msfp://…"). It takes no space here and is
// not ours to delete or keep, so jellysweep ignores it.
func isFromOtherServer(item jellyfin.BaseItemDto) bool {
	return item.GetLocationType() == jellyfin.LOCATIONTYPE_REMOTE || strings.Contains(item.GetPath(), "://")
}

// GetLibraryItem returns a movie or series by its Jellyfin ID, or nil if it is
// not in an enabled library. Jellyfin ignores ParentId when Ids is set, and an
// item's ancestors do not include its library, so the library is the enabled
// one whose folder locations contain the item's path.
func (c *Client) GetLibraryItem(ctx context.Context, itemID string) (*arr.JellyfinItem, error) {
	virtualFolders, resp, err := c.jellyfin.LibraryStructureAPI.GetVirtualFolders(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("failed to get libraries: %w", err)
	}
	_ = resp.Body.Close()

	itemsResp, resp, err := c.jellyfin.LibraryAPI.GetItems(ctx).
		Ids([]string{itemID}).
		Recursive(true).
		EnableImages(false).
		Fields([]jellyfin.ItemFields{jellyfin.ITEMFIELDS_PATH, jellyfin.ITEMFIELDS_PROVIDER_IDS}).
		IncludeItemTypes([]jellyfin.BaseItemKind{jellyfin.BASEITEMKIND_MOVIE, jellyfin.BASEITEMKIND_SERIES}).
		Execute()
	if err != nil {
		return nil, fmt.Errorf("failed to get item %s: %w", itemID, err)
	}
	_ = resp.Body.Close()
	if len(itemsResp.GetItems()) == 0 {
		return nil, nil
	}
	item := itemsResp.GetItems()[0]
	if isFromOtherServer(item) {
		return nil, nil
	}

	library := libraryForPath(virtualFolders, item.GetPath(), func(name string) bool {
		cfg := c.cfg.GetLibraryConfig(name)
		return cfg != nil && cfg.Enabled
	})
	if library == "" {
		return nil, nil // not in an enabled library
	}
	return &arr.JellyfinItem{BaseItemDto: item, ParentLibraryName: library}, nil
}

// libraryForPath returns the enabled library with the longest folder location
// containing path, or "".
func libraryForPath(folders []jellyfin.VirtualFolderInfo, path string, enabled func(string) bool) string {
	if path == "" {
		return ""
	}
	best, bestLen := "", 0
	for _, folder := range folders {
		if !enabled(folder.GetName()) {
			continue
		}
		for _, location := range folder.GetLocations() {
			prefix := strings.TrimRight(location, "/") + "/"
			if (strings.HasPrefix(path, prefix) || path == strings.TrimSuffix(prefix, "/")) && len(prefix) > bestLen {
				best, bestLen = folder.GetName(), len(prefix)
			}
		}
	}
	return best
}

// enabledFolders returns the Jellyfin libraries enabled in the config,
// optionally only the one named library.
func (c *Client) enabledFolders(ctx context.Context, only string) ([]jellyfin.BaseItemDto, error) {
	foldersResp, resp, err := c.jellyfin.LibraryAPI.GetMediaFolders(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("failed to get media folders: %w", err)
	}
	_ = resp.Body.Close()

	var folders []jellyfin.BaseItemDto
	for _, folder := range foldersResp.GetItems() {
		if folder.Id == nil || folder.GetName() == "" {
			continue
		}
		if only != "" && folder.GetName() != only {
			continue
		}
		libraryConfig := c.cfg.GetLibraryConfig(folder.GetName())
		if libraryConfig == nil || !libraryConfig.Enabled {
			continue
		}
		folders = append(folders, folder)
	}
	return folders, nil
}

// queryLibrary runs a movie/series query in one library and tags each result
// with the library name. Other servers' titles are left out.
func (c *Client) queryLibrary(ctx context.Context, folder jellyfin.BaseItemDto, configure func(jellyfin.ApiGetItemsRequest) jellyfin.ApiGetItemsRequest) ([]arr.JellyfinItem, error) {
	req := c.jellyfin.LibraryAPI.GetItems(ctx).
		ParentId(folder.GetId()).
		Recursive(true).
		CollapseBoxSetItems(false).
		EnableImages(false).
		IncludeItemTypes([]jellyfin.BaseItemKind{
			jellyfin.BASEITEMKIND_MOVIE,
			jellyfin.BASEITEMKIND_SERIES,
		})
	itemsResp, resp, err := configure(req).Execute()
	if err != nil {
		return nil, fmt.Errorf("failed to query library %s: %w", folder.GetName(), err)
	}
	_ = resp.Body.Close()

	items := make([]arr.JellyfinItem, 0, len(itemsResp.GetItems()))
	for _, item := range itemsResp.GetItems() {
		if isFromOtherServer(item) {
			continue
		}
		items = append(items, arr.JellyfinItem{BaseItemDto: item, ParentLibraryName: folder.GetName()})
	}
	return items, nil
}

func browseSort(sort string) ([]jellyfin.ItemSortBy, []jellyfin.SortOrder) {
	asc := []jellyfin.SortOrder{jellyfin.SORTORDER_ASCENDING, jellyfin.SORTORDER_ASCENDING}
	switch sort {
	case BrowseSortNewest:
		return []jellyfin.ItemSortBy{jellyfin.ITEMSORTBY_DATE_CREATED, jellyfin.ITEMSORTBY_SORT_NAME},
			[]jellyfin.SortOrder{jellyfin.SORTORDER_DESCENDING, jellyfin.SORTORDER_ASCENDING}
	case BrowseSortTitle:
		return []jellyfin.ItemSortBy{jellyfin.ITEMSORTBY_SORT_NAME}, asc[:1]
	case BrowseSortYear:
		return []jellyfin.ItemSortBy{jellyfin.ITEMSORTBY_PRODUCTION_YEAR, jellyfin.ITEMSORTBY_SORT_NAME}, asc
	default:
		return []jellyfin.ItemSortBy{jellyfin.ITEMSORTBY_DATE_CREATED, jellyfin.ITEMSORTBY_SORT_NAME}, asc
	}
}

// browseCompare mirrors browseSort for merging several libraries' results.
func browseCompare(sort string) func(a, b arr.JellyfinItem) int {
	byName := func(a, b arr.JellyfinItem) int {
		return strings.Compare(strings.ToLower(a.GetName()), strings.ToLower(b.GetName()))
	}
	return func(a, b arr.JellyfinItem) int {
		var c int
		switch sort {
		case BrowseSortNewest:
			c = b.GetDateCreated().Compare(a.GetDateCreated())
		case BrowseSortTitle:
			c = 0
		case BrowseSortYear:
			c = int(a.GetProductionYear()) - int(b.GetProductionYear())
		default:
			c = a.GetDateCreated().Compare(b.GetDateCreated())
		}
		if c != 0 {
			return c
		}
		return byName(a, b)
	}
}

// ItemFileSize returns the size of a movie's media files, 0 for series.
func ItemFileSize(item arr.JellyfinItem) int64 {
	var size int64
	for _, source := range item.GetMediaSources() {
		size += source.GetSize()
	}
	return size
}
