package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// An index that is a little old is served as it is and renewed behind the page.
func TestLibrarySizesRenewInTheBackground(t *testing.T) {
	h := newHarness(t)
	h.addMovie("First")
	items, _, err := h.e.librarySizes(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 1)

	h.addMovie("Second")
	idx := &h.e.sizeIndex
	idx.mu.Lock()
	idx.builtAt = time.Now().Add(-librarySizeTTL)
	idx.mu.Unlock()
	items, _, err = h.e.librarySizes(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 1, "nobody waits for the rebuild")
	require.Eventually(t, func() bool {
		items, _, err := h.e.librarySizes(t.Context())
		return err == nil && len(items) == 2
	}, 5*time.Second, 5*time.Millisecond)

	h.addMovie("Third")
	idx.mu.Lock()
	idx.builtAt = time.Now().Add(-librarySizeMaxAge)
	idx.mu.Unlock()
	items, _, err = h.e.librarySizes(t.Context())
	require.NoError(t, err)
	require.Len(t, items, 3, "too old: wait for the new one")
}
