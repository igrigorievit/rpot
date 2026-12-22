package proxy_test

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/mockupstream"
	"github.com/igrigorievit/rpot/internal/testenv"
	"github.com/stretchr/testify/require"
)

// TestOptionsPreflight — OPTIONS /v2/* синтезирует CORS-preflight 204 без
// похода в upstream (upstream сам не отдаёт Access-Control-* на OPTIONS).
func TestOptionsPreflight(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"

	req, err := http.NewRequest(http.MethodOptions, st.URL+p+"?"+query, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
	require.Equal(t, "GET, HEAD, OPTIONS", resp.Header.Get("Access-Control-Allow-Methods"))
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Headers"))
	require.Equal(t, "600", resp.Header.Get("Access-Control-Max-Age"))
	require.Equal(t, 0, st.Mock.TotalHits(), "preflight не ходит в upstream")
}

// TestHeadPassthrough — HEAD /v2/* проксируется в upstream (статус upstream,
// а не наш 404): upstream сам отвечает на HEAD 400.
func TestHeadPassthrough(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetBehavior(mockupstream.Fixed(400, `{"errors":[{"msg":"bad","type":1}]}`))

	req, err := http.NewRequest(http.MethodHead, st.URL+p+"?"+query, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "HEAD → статус upstream")
}

// TestHeadDoesNotPoisonCache — HEAD не создаёт кэш-запись: после HEAD-ответа
// 400 последующий GET того же ключа получает 200 от upstream — кэш не отравлен.
func TestHeadDoesNotPoisonCache(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetBehavior(func(r *http.Request) (int, []byte, http.Header) {
		if r.Method == http.MethodHead {
			return 400, []byte(`{"errors":[{"msg":"head rejected","type":1}]}`), http.Header{}
		}
		return 200, []byte(`{"version":"3.21.12.872","caption":"mock"}`), http.Header{}
	})

	req, err := http.NewRequest(http.MethodHead, st.URL+p+"?"+query, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)

	// Каскад: GET того же ключа жив — закэшированный 400 не отдаётся.
	respGet, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, respGet.StatusCode)
	require.Contains(t, body, "3.21.12.872")
	require.Equal(t, "MISS", respGet.Header.Get("X-Cache-Status"))

	// И обычный GET-кэш после этого работает: HIT.
	respGet2, _ := get(t, st.URL, p, query)
	require.Equal(t, "HIT", respGet2.Header.Get("X-Cache-Status"))
}

// Test429NotCached — 429 rate-limiter'а не кэшируется (иначе отказ
// продлевается всем клиентам ключа), Retry-After пересылается.
func Test429NotCached(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetBehavior(func(*http.Request) (int, []byte, http.Header) {
		h := http.Header{}
		h.Set("Retry-After", "5")
		return http.StatusTooManyRequests, []byte(`{"errors":[{"msg":"rate limited","type":0}]}`), h
	})

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"))
	require.Equal(t, "5", resp.Header.Get("Retry-After"))
	require.Contains(t, body, "rate limited")

	resp, _ = get(t, st.URL, p, query)
	require.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"), "429 не кэшируется")
	require.Equal(t, 2, st.Mock.Hits(p+"?"+query))
}

// TestRedirectHeadersPreserved — Location из 3xx хранится в записи
// и восстанавливается на HIT (Location входит в header-subset записи).
func TestRedirectHeadersPreserved(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	const loc = "https://tariff.pochta.ru/other"
	st.Mock.SetBehavior(func(*http.Request) (int, []byte, http.Header) {
		h := http.Header{}
		h.Set("Location", loc)
		return http.StatusMovedPermanently, []byte(`{}`), h
	})

	// Клиент без следования redirect'ам: смотрим ответ прокси как есть.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	req, err := http.NewRequest(http.MethodGet, st.URL+p+"?"+query, nil)
	require.NoError(t, err)
	resp, err := noRedirect.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusMovedPermanently, resp.StatusCode)
	require.Equal(t, loc, resp.Header.Get("Location"))

	req2, err := http.NewRequest(http.MethodGet, st.URL+p+"?"+query, nil)
	require.NoError(t, err)
	resp2, err := noRedirect.Do(req2)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, resp2.Body)
	_ = resp2.Body.Close()
	require.Equal(t, "HIT", resp2.Header.Get("X-Cache-Status"))
	require.Equal(t, loc, resp2.Header.Get("Location"), "Location восстановлен из записи")
}
