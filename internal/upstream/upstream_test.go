package upstream_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/igrigorievit/rpot/internal/upstream"
	"github.com/stretchr/testify/require"
)

// TestFetchTrimsTrailingSlashInBase — base с trailing slash не даёт
// двойного слэша в пути запроса (клиент триммует «/» у base).
func TestFetchTrimsTrailingSlashInBase(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := upstream.New(srv.URL + "/")
	resp, err := c.Fetch(context.Background(), http.MethodGet, "/v2/dictionary/category", "json")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, "/v2/dictionary/category", gotPath)
}

// TestFetchSendsIdentityEncoding — клиент всегда просит несжатый ответ:
// тело в кэш и клиенту идёт несжатым, автодекомпрессия не искажает байты.
func TestFetchSendsIdentityEncoding(t *testing.T) {
	var gotEnc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEnc = r.Header.Get("Accept-Encoding")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := upstream.New(srv.URL)
	resp, err := c.Fetch(context.Background(), http.MethodGet, "/v2/dictionary/category", "")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, "identity", gotEnc)
}

// TestFetchDoesNotFollowRedirects — 3xx передаётся вызывающему как есть:
// решение о переходе принимает клиент прокси, а не сам прокси.
func TestFetchDoesNotFollowRedirects(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", srv.URL+"/target")
		w.WriteHeader(http.StatusMovedPermanently)
	}))
	defer srv.Close()

	c := upstream.New(srv.URL)
	resp, err := c.Fetch(context.Background(), http.MethodGet, "/v2/dictionary/category", "")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusMovedPermanently, resp.StatusCode, "3xx не следуется")
	require.Equal(t, srv.URL+"/target", resp.Header.Get("Location"))
}
