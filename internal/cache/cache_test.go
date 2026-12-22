package cache_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/stretchr/testify/require"
)

func newCache(t *testing.T, limit int64) *cache.Cache {
	t.Helper()
	c, err := cache.Open(filepath.Join(t.TempDir(), "cache.bbolt"), limit)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func entry(status int, class string, body string, storedAt int64) *cache.Entry {
	return &cache.Entry{
		Status:      status,
		ContentType: "application/json;charset=utf-8",
		AllowOrigin: "*",
		Body:        []byte(body),
		StoredAt:    storedAt,
		Class:       class,
		TTL:         3600,
		Version:     "3.21.12.872",
	}
}

func TestPutGetRoundtrip(t *testing.T) {
	c := newCache(t, 16<<20)
	in := entry(200, "calculate", `{"ok":true}`, 1766400000)
	require.NoError(t, c.Put("key1", in))

	got, ok := c.Get("key1")
	require.True(t, ok)
	require.Equal(t, in.Status, got.Status)
	require.Equal(t, in.ContentType, got.ContentType)
	require.Equal(t, in.AllowOrigin, got.AllowOrigin)
	require.Equal(t, in.Body, got.Body)
	require.Equal(t, in.Class, got.Class)
	require.Equal(t, in.TTL, got.TTL)
	require.Equal(t, in.Version, got.Version)
	require.Equal(t, in.StoredAt, got.StoredAt)

	_, ok = c.Get("missing")
	require.False(t, ok)
}

func TestReplaceUpdatesAccounting(t *testing.T) {
	c := newCache(t, 16<<20)
	require.NoError(t, c.Put("k", entry(200, "calculate", strings.Repeat("a", 100), 1766400000)))
	st := c.Stats()
	require.Equal(t, 1, st.Entries)
	require.NoError(t, c.Put("k", entry(200, "calculate", strings.Repeat("b", 50), 1766400001)))
	st = c.Stats()
	require.Equal(t, 1, st.Entries, "замена не дублирует запись")
	require.Positive(t, st.UsedBytes)
}

func TestCullEvictsOldestByStoredAt(t *testing.T) {
	// Предел ~4 записи: пятая вытесняет старейшую по времени сохранения.
	c := newCache(t, 5000)
	body := strings.Repeat("x", 1000)
	base := int64(1766400000)
	for i, key := range []string{"k0", "k1", "k2", "k3", "k4"} {
		require.NoError(t, c.Put(key, entry(200, "calculate", body, base+int64(i))))
	}
	_, ok := c.Get("k0")
	require.False(t, ok, "старейшая запись вытеснена")
	_, ok = c.Get("k4")
	require.True(t, ok, "новейшая запись жива")
	st := c.Stats()
	require.LessOrEqual(t, st.UsedBytes, st.LimitBytes)
	require.Less(t, st.Entries, 5)
	require.GreaterOrEqual(t, st.Entries, 2)
}

func TestTooLargeRefused(t *testing.T) {
	c := newCache(t, 1000)
	err := c.Put("huge", entry(200, "calculate", strings.Repeat("z", 2000), 1766400000))
	require.ErrorIs(t, err, cache.ErrTooLarge)
	_, ok := c.Get("huge")
	require.False(t, ok)
	// Кэш остаётся рабочим: мелкая запись сохраняется.
	require.NoError(t, c.Put("small", entry(200, "calculate", "ok", 1766400000)))
	_, ok = c.Get("small")
	require.True(t, ok)
}

func TestPurgeByClass(t *testing.T) {
	c := newCache(t, 16<<20)
	base := int64(1766400000)
	require.NoError(t, c.Put("c1", entry(200, "calculate", "1", base)))
	require.NoError(t, c.Put("d1", entry(200, "dictionary", "2", base+1)))
	require.NoError(t, c.Put("d2", entry(200, "dictionary", "3", base+2)))

	removed, err := c.Purge("dictionary")
	require.NoError(t, err)
	require.Equal(t, 2, removed)
	_, ok := c.Get("c1")
	require.True(t, ok)
	_, ok = c.Get("d1")
	require.False(t, ok)

	removed, err = c.Purge("")
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	_, ok = c.Get("c1")
	require.False(t, ok)
}

func TestAge(t *testing.T) {
	now := time.Unix(1766400000, 0)
	e := entry(200, "calculate", "x", 1766400000-120)
	require.Equal(t, int64(120), e.Age(now))
}

func TestStatsCountersAndVersion(t *testing.T) {
	c := newCache(t, 16<<20)
	require.NoError(t, c.Inc("hits"))
	require.NoError(t, c.Inc("hits"))
	require.NoError(t, c.Inc("fallback"))
	require.NoError(t, c.Put("k", entry(200, "calculate", "x", 1766400000)))

	st := c.Stats()
	require.Equal(t, uint64(2), st.Hits)
	require.Equal(t, uint64(1), st.Fallback)
	require.Equal(t, "3.21.12.872", st.UpstreamVer)
	require.Equal(t, int64(16<<20), st.LimitBytes)
}
