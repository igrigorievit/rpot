package admin_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/admin"
	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/igrigorievit/rpot/internal/mockupstream"
	"github.com/igrigorievit/rpot/internal/proxy"
	"github.com/igrigorievit/rpot/internal/upstream"
	"github.com/igrigorievit/rpot/internal/warm"
	"github.com/stretchr/testify/require"
)

// newStack — прокси + админка на одном mux с общим кэшем.
func newStack(t *testing.T) (url string, mock *mockupstream.Server, db *cache.Cache, warmer *warm.Warmer) {
	t.Helper()
	mock = mockupstream.New()
	var err error
	db, err = cache.Open(t.TempDir()+"/cache.bbolt", 16<<20)
	require.NoError(t, err)
	t.Cleanup(func() {
		mock.Close()
		_ = db.Close()
	})

	up := upstream.New(mock.URL)
	ph := proxy.New(proxy.Deps{
		TTLFor:       func(string) time.Duration { return time.Hour },
		SWR:          time.Minute,
		StaleOnError: true,
		MaxEntry:     10 << 20,
		Up:           up,
		Cache:        db,
		Clock:        time.Now,
		Log:          nil,
	})
	warmer = warm.New("127.0.0.1:0", nil)
	mux := http.NewServeMux()
	mux.Handle("/v2/", ph)
	mux.Handle("/admin/", admin.New(db, up, warmer, nil))
	outer := httptest.NewServer(mux)
	t.Cleanup(outer.Close)
	return outer.URL, mock, db, warmer
}

func TestLoopbackGuard(t *testing.T) {
	_, mock, db, warmer := newStack(t)
	h := admin.New(db, upstream.New(mock.URL), warmer, nil)

	req := httptest.NewRequest(http.MethodGet, "/admin/stats", nil)
	req.RemoteAddr = "172.17.0.1:54321" // gateway-IP docker-bridge
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusForbidden, w.Code)

	req = httptest.NewRequest(http.MethodGet, "/admin/stats", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestStatsShape(t *testing.T) {
	url, mock, db, warmer := newStack(t)
	proxyReq(t, url, "/v2/calculate/tariff?json&object=2000")
	proxyReq(t, url, "/v2/calculate/tariff?json&object=2000")

	h := admin.New(db, upstream.New(mock.URL), warmer, nil)
	req := httptest.NewRequest(http.MethodGet, "/admin/stats", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var body struct {
		cache.Stats
		Warm      map[string]any `json:"warm"`
		LastKnown string         `json:"upstream_last_known"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, uint64(1), body.Hits)
	require.Equal(t, uint64(1), body.Misses)
	require.Equal(t, 1, body.Entries)
	require.Positive(t, body.UsedBytes)
	require.Equal(t, int64(16<<20), body.LimitBytes)
	require.Equal(t, "3.21.12.872", body.UpstreamVer)
	require.Contains(t, body.Warm, "running")
	require.Equal(t, "unknown", body.LastKnown)
}

func TestHealthLive(t *testing.T) {
	_, mock, db, warmer := newStack(t)
	h := admin.New(db, upstream.New(mock.URL), warmer, nil)

	req := httptest.NewRequest(http.MethodGet, "/admin/health?live=1", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"upstream":"ok"`)

	mock.SetBehavior(mockupstream.UpstreamError)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Contains(t, w.Body.String(), `"upstream":"down"`)
}

func TestPurgeByClass(t *testing.T) {
	url, _, db, warmer := newStack(t)
	proxyReq(t, url, "/v2/calculate/tariff?json&object=2000")
	proxyReq(t, url, "/v2/dictionary/category?json")
	require.Equal(t, 2, db.Stats().Entries)

	h := admin.New(db, nil, warmer, nil)

	req := httptest.NewRequest(http.MethodPost, "/admin/purge?class=dictionary", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 1, db.Stats().Entries)

	req = httptest.NewRequest(http.MethodPost, "/admin/purge", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 0, db.Stats().Entries)

	req = httptest.NewRequest(http.MethodPost, "/admin/purge?class=nonsense", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWarmEndpoint202(t *testing.T) {
	_, mock, db, warmer := newStack(t)
	mock.SetBehavior(func(r *http.Request) (int, []byte, http.Header) {
		if r.URL.Path == "/v2/dictionary/country" {
			time.Sleep(200 * time.Millisecond)
		}
		return 200, []byte(`{"ok":true}`), http.Header{}
	})
	h := admin.New(db, upstream.New(mock.URL), warmer, nil)

	req := httptest.NewRequest(http.MethodPost, "/admin/warm", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	require.Contains(t, w.Body.String(), "started")

	// Во время идущего прохода — 202 running, второго прохода нет.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	body := w.Body.String()
	require.True(t, strings.Contains(body, "running"))

	require.Eventually(t, func() bool {
		return !warmer.State().Running
	}, 5*time.Second, 50*time.Millisecond)
}

func TestAdminNotFound(t *testing.T) {
	_, _, db, warmer := newStack(t)
	h := admin.New(db, nil, warmer, nil)
	req := httptest.NewRequest(http.MethodGet, "/admin/other", nil)
	req.RemoteAddr = "127.0.0.1:1"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
}

// proxyReq — запрос к прокси-поверхности стека (для наполнения кэша).
func proxyReq(t *testing.T, url, pathQuery string) {
	t.Helper()
	resp, err := http.Get(url + pathQuery)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}
