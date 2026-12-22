package proxy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/mockupstream"
	"github.com/igrigorievit/rpot/internal/testenv"
	"github.com/stretchr/testify/require"
)

const query = "json&object=2000&weight=20&from=101000&to=190005"

func get(t *testing.T, url, path, query string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url + path + "?" + query)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

func TestMissThenHit(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"))
	require.Contains(t, body, "3.21.12.872")
	require.NotEmpty(t, resp.Header.Get("Age"))
	require.Empty(t, resp.Cookies(), "Set-Cookie upstream не пересылается")
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

	resp, _ = get(t, st.URL, p, query)
	require.Equal(t, "HIT", resp.Header.Get("X-Cache-Status"))
	require.Equal(t, 1, st.Mock.Hits(p+"?"+query), "HIT не ходит в upstream")
}

func TestStaleWhileRevalidate(t *testing.T) {
	st := testenv.NewStack(t, time.Second, 10*time.Second, 10<<20)
	const p = "/v2/calculate/tariff"

	get(t, st.URL, p, query)
	st.Clock.Advance(2 * time.Second)

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "STALE", resp.Header.Get("X-Cache-Status"))
	require.NotEmpty(t, resp.Header.Get("Warning"))
	require.Contains(t, body, "3.21.12.872")

	// Фоновая ревалидация заменяет запись: последующий ответ — fresh HIT.
	require.Eventually(t, func() bool {
		resp, _ := get(t, st.URL, p, query)
		return resp.Header.Get("X-Cache-Status") == "HIT"
	}, 3*time.Second, 50*time.Millisecond)
}

func TestUpdatingWhenRevalidationAlreadyRunning(t *testing.T) {
	st := testenv.NewStack(t, time.Second, 10*time.Second, 10<<20)
	const p = "/v2/calculate/tariff"

	get(t, st.URL, p, query)
	st.Clock.Advance(2 * time.Second)
	st.Mock.SetDelay(300 * time.Millisecond)

	resp, _ := get(t, st.URL, p, query) // первый stale: запускает фоновую ревалидацию
	require.Equal(t, "STALE", resp.Header.Get("X-Cache-Status"))
	resp, _ = get(t, st.URL, p, query) // второй: ревалидация уже идёт
	require.Equal(t, "UPDATING", resp.Header.Get("X-Cache-Status"))
}

func TestStaleOnUpstreamError(t *testing.T) {
	st := testenv.NewStack(t, time.Second, 10*time.Second, 10<<20)
	const p = "/v2/calculate/tariff"

	_, oldBody := get(t, st.URL, p, query)
	st.Clock.Advance(2 * time.Second)
	st.Mock.SetBehavior(mockupstream.UpstreamError)

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode, "upstream 5xx → отдаётся устаревшая запись")
	require.Equal(t, "STALE", resp.Header.Get("X-Cache-Status"))
	require.NotEmpty(t, resp.Header.Get("Warning"))
	require.Equal(t, oldBody, body)
}

func TestDateFallbackAfterMidnight(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"

	_, oldBody := get(t, st.URL, p, query) // запись под датой D
	st.Clock.Advance(24 * time.Hour)       // наступил день D+1: ключ новый
	st.Mock.SetBehavior(mockupstream.UpstreamError)

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode, "miss+отказ upstream → fallback на вчерашнюю запись")
	require.Equal(t, "STALE", resp.Header.Get("X-Cache-Status"))
	require.NotEmpty(t, resp.Header.Get("Warning"))
	require.Equal(t, oldBody, body)
}

func TestExplicitDateNoFallback(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	const explicit = query + "&date=20260101"

	st.Mock.SetBehavior(mockupstream.UpstreamError)
	resp, body := get(t, st.URL, p, explicit)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode, "явный date не подменяется вчерашней записью")
	require.Contains(t, body, "errors")
}

func TestSingleflightCoalescing(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetDelay(200 * time.Millisecond)

	const n = 10
	var wg sync.WaitGroup
	results := make([]*http.Response, n)
	bodies := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], bodies[i] = get(t, st.URL, p, query)
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		require.Equal(t, http.StatusOK, results[i].StatusCode)
		require.Equal(t, bodies[0], bodies[i])
	}
	require.Equal(t, 1, st.Mock.Hits(p+"?"+query), "10 дубликатов → 1 вызов upstream")
	stCache := st.Cache.Stats()
	require.Equal(t, uint64(n-1), stCache.Coalesced)
}

func TestIdentityEncoding(t *testing.T) {
	var seenEnc string
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	st.Mock.SetBehavior(func(r *http.Request) (int, []byte, http.Header) {
		seenEnc = r.Header.Get("Accept-Encoding")
		return 200, []byte(`{"version":"v"}`), http.Header{}
	})
	get(t, st.URL, "/v2/calculate/tariff", query)
	require.Equal(t, "identity", seenEnc)
}

func TestOversizedNotCached(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 100) // maxEntry 100 байт
	const p = "/v2/calculate/tariff"
	st.Mock.SetBehavior(mockupstream.Fixed(200, `{"version":"v","body":"`+strings.Repeat("x", 200)+`"}`))

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"))
	require.Greater(t, len(body), 100)

	resp, _ = get(t, st.URL, p, query)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"), "oversized-запись не кэшируется")
	require.Equal(t, 2, st.Mock.Hits(p+"?"+query))
}

func Test4xxCached(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetBehavior(mockupstream.Fixed(400, `{"errors":[{"msg":"bad params","type":1}]}`))

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Equal(t, "MISS", resp.Header.Get("X-Cache-Status"))
	require.Contains(t, body, "bad params")

	resp, _ = get(t, st.URL, p, query)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "4xx детерминированы параметрами и кэшируются")
	require.Equal(t, "HIT", resp.Header.Get("X-Cache-Status"))
}

func TestUnknownPathsAndMethods(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)

	resp, _ := get(t, st.URL, "/other/path", "")
	require.Equal(t, http.StatusNotFound, resp.StatusCode)

	req, err := http.NewRequest(http.MethodPost, st.URL+"/v2/calculate/tariff?"+query, nil)
	require.NoError(t, err)
	respPost, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, respPost.Body)
	_ = respPost.Body.Close()
	require.Equal(t, http.StatusNotFound, respPost.StatusCode)
}

func TestMissOnUpstream5xxThenFallback(t *testing.T) {
	// miss + 5xx upstream + вчерашняя запись под тем же query → STALE.
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"

	_, oldBody := get(t, st.URL, p, query)
	// Имитация «вчерашней» записи: та же запись стареет за пределами TTL+SWR
	// и остаётся под сегодняшним ключом → ревалидация по месту при отказе
	// отдаёт её (STALE). Это distinct-путь от date-fallback: проверяем ветку
	// "beyond window + upstream down".
	st.Clock.Advance(3 * time.Hour) // ttl 1h + swr 1m → за окном
	st.Mock.SetBehavior(mockupstream.UpstreamError)

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "STALE", resp.Header.Get("X-Cache-Status"))
	require.Equal(t, oldBody, body)
}

func TestAgeHeaderMonotonic(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	get(t, st.URL, p, query)
	respFirst, _ := get(t, st.URL, p, query)
	require.Equal(t, "0", respFirst.Header.Get("Age"))
	st.Clock.Advance(30 * time.Second)
	resp, _ := get(t, st.URL, p, query)
	require.Equal(t, "30", resp.Header.Get("Age"))
}

func TestVersionExtractedToStats(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	get(t, st.URL, "/v2/calculate/tariff", query)
	stCache := st.Cache.Stats()
	require.Equal(t, "3.21.12.872", stCache.UpstreamVer)
}

func Test502JSONFormat(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	st.Mock.SetBehavior(mockupstream.UpstreamError)

	resp, body := get(t, st.URL, p, query+"&date=20260101")
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	var parsed struct {
		Errors []map[string]any `json:"errors"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &parsed))
	require.NotEmpty(t, parsed.Errors)
}

func TestFallbackKeysWalkBack(t *testing.T) {
	// Двухдневный офлайн: запись D−2 находится на второй итерации fallback.
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"

	_, oldBody := get(t, st.URL, p, query) // сохранена под датой D
	st.Clock.Advance(48 * time.Hour)       // теперь «сегодня» D+2
	st.Mock.SetBehavior(mockupstream.UpstreamError)

	resp, body := get(t, st.URL, p, query)
	require.Equal(t, http.StatusOK, resp.StatusCode, "fallback D−2 найден в пределах глубины 7")
	require.Equal(t, "STALE", resp.Header.Get("X-Cache-Status"))
	require.Equal(t, oldBody, body)
	// 2 вызова upstream: первичное сохранение + неудачная попытка нового дня.
	// Сам fallback ходит только по локальным ключам.
	require.Equal(t, 2, st.Mock.Hits(p+"?"+query))
}

func TestBodyIntegrityRoundtrip(t *testing.T) {
	// Тело с unicode и спецсимволами проходит туда-обратно без искажений.
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	const p = "/v2/calculate/tariff"
	payload := `{"caption":"Расчёт тарифов","name":"Письмо простое","val":4800,"ndsrate":22}`
	st.Mock.SetBehavior(func(*http.Request) (int, []byte, http.Header) {
		return 200, []byte(payload), http.Header{}
	})
	_, first := get(t, st.URL, p, query)
	_, second := get(t, st.URL, p, query)
	require.Equal(t, payload, first)
	require.Equal(t, first, second)
}
