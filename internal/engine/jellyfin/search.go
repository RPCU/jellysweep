package jellyfin

import (
	"context"
	"fmt"

	"github.com/jon4hz/jellysweep/internal/engine/arr"
	jellyfin "github.com/sj14/jellyfin-go/api"
)

// SearchItems searches movies and series by name in the enabled libraries.
// At most limit items are returned per library.
func (c *Client) SearchItems(ctx context.Context, query string, limit int32) ([]arr.JellyfinItem, error) {
	return c.queryEnabledLibraries(ctx, func(req jellyfin.ApiGetItemsRequest) jellyfin.ApiGetItemsRequest {
		return req.SearchTerm(query).
			Limit(limit).
			SortBy([]jellyfin.ItemSortBy{jellyfin.ITEMSORTBY_SORT_NAME}).
			SortOrder([]jellyfin.SortOrder{jellyfin.SORTORDER_ASCENDING})
	})
}

// GetLibraryItem returns a movie or series by its Jellyfin ID, or nil if it is
// not in an enabled library.
func (c *Client) GetLibraryItem(ctx context.Context, itemID string) (*arr.JellyfinItem, error) {
	items, err := c.queryEnabledLibraries(ctx, func(req jellyfin.ApiGetItemsRequest) jellyfin.ApiGetItemsRequest {
		return req.Ids([]string{itemID}).Limit(1)
	})
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	return &items[0], nil
}

// queryEnabledLibraries runs one movie/series query per enabled library and
// tags each result with its library name.
func (c *Client) queryEnabledLibraries(ctx context.Context, configure func(jellyfin.ApiGetItemsRequest) jellyfin.ApiGetItemsRequest) ([]arr.JellyfinItem, error) {
	foldersResp, resp, err := c.jellyfin.LibraryAPI.GetMediaFolders(ctx).Execute()
	if err != nil {
		return nil, fmt.Errorf("failed to get media folders: %w", err)
	}
	_ = resp.Body.Close()

	var result []arr.JellyfinItem
	for _, folder := range foldersResp.GetItems() {
		if folder.Id == nil || folder.GetName() == "" {
			continue
		}
		libraryConfig := c.cfg.GetLibraryConfig(folder.GetName())
		if libraryConfig == nil || !libraryConfig.Enabled {
			continue
		}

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

		for _, item := range itemsResp.GetItems() {
			result = append(result, arr.JellyfinItem{BaseItemDto: item, ParentLibraryName: folder.GetName()})
		}
	}
	return result, nil
}
