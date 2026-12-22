package proxy_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/testenv"
	"github.com/stretchr/testify/require"
)

// TestEdgeQueryRobustness — граничные query не ломают прокси: без паник,
// статусы соответствуют контракту мок-базлайна, кэш не отравлен.
//
// Базлайн мока отличается от живого upstream (live-базлайн — в contract
// TestLiveEdgeQueryBaseline): значение 100КБ живой nginx отсекает (502),
// пустые сегменты пути живой Go-mux чистит redirect'ом (307) — в testenv
// mux нет, гвард прокси отвечает 404.
func TestEdgeQueryRobustness(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	const q = "json&object=2000&weight=20&from=101000&to=190005"

	cases := []struct {
		name       string
		path       string
		query      string
		wantStatus int
	}{
		{"normal key", p, q, http.StatusOK},
		{"empty query", p, "", http.StatusOK},
		{"bare param only", p, "json", http.StatusOK},
		{"duplicate query segments (live upstream: 400 без object)", p, "json&json&json", http.StatusOK},
		{"unicode percent-encoded value", p, "json&object=%D0%B0%D0%B1%D0%B2", http.StatusOK},
		{"encoded separators in value", p, "json&object=a%2Fb%3Fc", http.StatusOK},
		{"100KB value", p, "json&object=" + strings.Repeat("x", 100_000), http.StatusOK},
		{"empty path segments", "//v2//calculate/tariff", "json", http.StatusNotFound},
		{"param register mix", p, "object=2000&OBJECT=2000", http.StatusOK},
		{"path register", "/V2/CALCULATE/TARIFF", "json", http.StatusNotFound},
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	do := func(t *testing.T, path, query string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, st.URL+path+"?"+query, nil)
		require.NoError(t, err)
		resp, err := noRedirect.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// Первый проход: контракт статусов + наполнение кэша обычным ключом.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantStatus, do(t, tc.path, tc.query), tc.name)
		})
	}

	// Второй проход: детерминизм статусов.
	for _, tc := range cases {
		require.Equal(t, tc.wantStatus, do(t, tc.path, tc.query), "second pass: "+tc.name)
	}

	// Инвариант: кэш не отравлен — обычный ключ после свипа HIT.
	require.Equal(t, http.StatusOK, do(t, p, q))
	req, err := http.NewRequest(http.MethodGet, st.URL+p+"?"+q, nil)
	require.NoError(t, err)
	resp, err := noRedirect.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	require.Equal(t, "HIT", resp.Header.Get("X-Cache-Status"), "кэш не отравлен edge-кейсами")
}
