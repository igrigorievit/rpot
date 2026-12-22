package proxy_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/mockupstream"
	"github.com/igrigorievit/rpot/internal/testenv"
	"github.com/stretchr/testify/require"
)

// TestCoalescedFetchSurvivesWinnerDisconnect — отмена клиента-победителя не
// рвёт общий fetch: ожидавший коалесированный получает данные.
func TestCoalescedFetchSurvivesWinnerDisconnect(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetDelay(400 * time.Millisecond)

	ctx1, cancel1 := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel1()

	type result struct {
		status int
	}
	res1 := make(chan result, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx1, http.MethodGet, st.URL+p+"?"+query, nil)
		if err != nil {
			res1 <- result{status: -2}
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			res1 <- result{status: -1} // клиент-1 действительно отключился
			return
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		res1 <- result{status: resp.StatusCode}
	}()
	time.Sleep(20 * time.Millisecond) // клиент-1 успел стать победителем singleflight

	resp2, body2 := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp2.StatusCode, "отмена победителя не рвёт коалесинг")
	require.Contains(t, body2, "3.21.12.872")
	require.Equal(t, 1, st.Mock.Hits(p+"?"+query))

	r1 := <-res1
	require.Equal(t, -1, r1.status, "клиент-1 должен был отключиться до ответа")
}

// TestOversizedBodyDeliveredIntact — тело крупнее RPOT_MAX_ENTRY доезжает
// клиенту целиком (строгий pass-through), в кэш не пишется.
func TestOversizedBodyDeliveredIntact(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 100) // maxEntry 100 байт
	const p = "/v2/calculate/tariff"
	payload := `{"v":"` + strings.Repeat("x", 200) + `END"}` // маркер в самом конце
	st.Mock.SetBehavior(mockupstream.Fixed(200, payload))

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"))
	require.Greater(t, len(body), 100, "тело прошло лимит кэша")
	require.True(t, strings.HasSuffix(body, `END"}`), "хвост тела не обрезан")

	resp, _ = get(t, st.URL, p, query)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"), "oversized не кэшируется")
	require.Equal(t, 2, st.Mock.Hits(p+"?"+query))
}

// TestRevalidatedServedCountedAsMiss — ответ ревалидации по месту посчитан
// в stats.misses: иначе hits+misses занижены, hit-rate искажён.
func TestRevalidatedServedCountedAsMiss(t *testing.T) {
	st := testenv.NewStack(t, time.Second, 5*time.Second, 10<<20)
	const p = "/v2/calculate/tariff"

	get(t, st.URL, p, query)           // первичный miss
	st.Clock.Advance(10 * time.Second) // за окном TTL+SWR (6s) → ревалидация по месту

	resp, _ := get(t, st.URL, p, query) // upstream жив
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"))

	stCache := st.Cache.Stats()
	require.Equal(t, uint64(2), stCache.Misses, "ревалидация посчитана как miss")
}
