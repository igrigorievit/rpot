//go:build live

// Контракт-набор против живого API tariff.pochta.ru: статус и семантика тела
// ответа прокси == прямому запросу. Запуск: go test -tags=live ./contract/
package contract_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/igrigorievit/rpot/internal/canonical"
	"github.com/igrigorievit/rpot/internal/config"
	"github.com/igrigorievit/rpot/internal/proxy"
	"github.com/igrigorievit/rpot/internal/upstream"
)

// golden — золотой набор: все dictionary-эндпоинты, расчёты с явной и неявной
// датой, ошибки параметров с errorcode=1 и без, неизвестный путь.
var golden = []string{
	"/v2/calculate/tariff?json&object=2000&weight=20&from=101000&to=190005",
	"/v2/calculate/tariff/delivery?json&object=2000&weight=20&from=101000&to=190005",
	"/v2/calculate/delivery?json&object=2000&weight=20&from=101000&to=190005",
	"/v2/calculate/check?json&object=2000&weight=20&from=101000&to=190005",
	"/v2/calculate/tariff?json&object=2000&weight=20&from=101000&to=190005&date=20261201",
	"/v2/calculate/tariff?json&object=27030&from=101000&to=630000&weight=5000&pack=20",
	"/v2/calculate/tariff?json&object=27030&from=101000&to=630000&weight=5000&errorcode=1",
	"/v2/calculate/tariff?json&object=27030&from=101000&to=630000&weight=5000",
	"/v2/dictionary/category?json",
	"/v2/dictionary/category/100?json",
	"/v2/dictionary/object/2000?json",
	"/v2/dictionary/object/2000?json&date=20261201",
	"/v2/dictionary/service?json",
	"/v2/dictionary/country?json",
	"/v2/dictionary/country/895?json",
	"/v2/dictionary/postoffice/101000?json",
	"/v2/dictionary/postsend?json&client=1&mailtype=2",
	"/v2/nonsense",
}

// normalize — срезает волатильные поля upstream (now, place): два запроса
// подряд к живому API дают разные now/place даже без прокси.
func normalize(raw []byte) ([]byte, bool) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw, false // не JSON (например, html-страница nginx) — сравниваем как есть
	}
	strip(v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return raw, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true
}

func strip(v any) {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "now")
		delete(t, "place")
		for _, child := range t {
			strip(child)
		}
	case []any:
		for _, child := range t {
			strip(child)
		}
	}
}

func fetch(t *testing.T, client *http.Client, url string) (int, []byte) {
	t.Helper()
	var resp *http.Response
	var err error
	// Сеть хоста к живому API флапает по TLS — один ретрай на транспортную ошибку.
	for attempt := 0; ; attempt++ {
		resp, err = client.Get(url)
		if err == nil || attempt == 1 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, body
}

func TestLiveParity(t *testing.T) {
	cfg, err := config.New()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	up := upstream.New(cfg.UpstreamURL)

	// Пробник: живой upstream недоступен — тест пропускается, а не падает.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	probe, err := up.Fetch(ctx, http.MethodGet, "/v2/dictionary/category", "json")
	if err != nil {
		t.Skipf("live upstream unreachable: %v", err)
	}
	_ = probe.Body.Close()
	if probe.StatusCode >= 500 {
		t.Skipf("live upstream unhealthy: %d", probe.StatusCode)
	}

	db, err := cache.Open(filepath.Join(t.TempDir(), "cache.bbolt"), 64<<20)
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	defer func() { _ = db.Close() }()
	ph := proxy.New(proxy.Deps{
		TTLFor:       cfg.TTLFor,
		SWR:          cfg.SWRWindow,
		StaleOnError: cfg.StaleOnError,
		MaxEntry:     cfg.MaxEntry,
		Up:           up,
		Cache:        db,
		Clock:        canonical.RealClock,
	})
	outer := httptest.NewServer(ph)
	defer outer.Close()

	client := &http.Client{Timeout: 60 * time.Second}
	for _, pathQuery := range golden {
		t.Run(pathQuery, func(t *testing.T) {
			directStatus, directBody := fetch(t, client, cfg.UpstreamURL+pathQuery)
			viaStatus, viaBody := fetch(t, client, outer.URL+pathQuery)

			requireEqual(t, pathQuery, "status", directStatus, viaStatus)
			nDirect, okDirect := normalize(directBody)
			nVia, okVia := normalize(viaBody)
			requireEqual(t, pathQuery, "body-normalized", nDirect, nVia)
			if okDirect != okVia {
				t.Fatalf("%s: body kind mismatch (json=%v vs json=%v)", pathQuery, okDirect, okVia)
			}
		})
	}
}

func requireEqual(t *testing.T, pathQuery, what string, want, got any) {
	t.Helper()
	if !equal(want, got) {
		whatWant, _ := json.Marshal(want)
		whatGot, _ := json.Marshal(got)
		if len(whatWant) > 400 {
			whatWant = append(whatWant[:400], []byte("…")...)
		}
		if len(whatGot) > 400 {
			whatGot = append(whatGot[:400], []byte("…")...)
		}
		t.Fatalf("%s: %s mismatch:\n direct: %s\n via:    %s", pathQuery, what, whatWant, whatGot)
	}
}

func equal(a, b any) bool {
	ab, aok := a.([]byte)
	bb, bok := b.([]byte)
	if aok && bok {
		return bytes.Equal(ab, bb)
	}
	return a == b
}

// TestLiveOptionsPreflight — проверка задокументированного расхождения:
// OPTIONS через прокси синтезирует 204 + CORS-заголовки (upstream сам отвечает
// 200 + Allow без Access-Control-* — passthrough не спас бы preflight).
// Это НЕ parity — по дизайну.
func TestLiveOptionsPreflight(t *testing.T) {
	cfg, up, proxyURL, done := liveHarness(t)
	_ = cfg
	defer done()

	probe, err := up.Fetch(context.Background(), http.MethodGet, "/v2/dictionary/category", "json")
	if err != nil {
		t.Skipf("live upstream unreachable: %v", err)
	}
	_ = probe.Body.Close()

	req, err := http.NewRequest(http.MethodOptions, proxyURL+"/v2/calculate/tariff?json", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
	require.Equal(t, "GET, HEAD, OPTIONS", resp.Header.Get("Access-Control-Allow-Methods"))
	require.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Headers"))
}

// TestLiveHeadStatus — HEAD через прокси возвращает тот же статус, что прямой
// HEAD к живому upstream (HEAD passthrough no-store — фиделити).
func TestLiveHeadStatus(t *testing.T) {
	cfg, up, proxyURL, done := liveHarness(t)
	_ = cfg
	defer done()

	probe, err := up.Fetch(context.Background(), http.MethodGet, "/v2/dictionary/category", "json")
	if err != nil {
		t.Skipf("live upstream unreachable: %v", err)
	}
	_ = probe.Body.Close()

	headReq, err := http.NewRequest(http.MethodHead, cfg.UpstreamURL+"/v2/calculate/tariff?json", nil)
	require.NoError(t, err)
	direct, err := http.DefaultClient.Do(headReq)
	require.NoError(t, err)
	defer func() { _ = direct.Body.Close() }()

	req, err := http.NewRequest(http.MethodHead, proxyURL+"/v2/calculate/tariff?json", nil)
	require.NoError(t, err)
	via, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = via.Body.Close() }()

	require.Equal(t, direct.StatusCode, via.StatusCode)
}

// liveHarness — общий стенд live-тестов: конфиг, upstream-клиент, прокси на
// httptest. Возвращает proxyURL и финализатор.
func liveHarness(t *testing.T) (config.Config, *upstream.Client, string, func()) {
	t.Helper()
	cfg, err := config.New()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	up := upstream.New(cfg.UpstreamURL)
	db, err := cache.Open(filepath.Join(t.TempDir(), "cache.bbolt"), 64<<20)
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ph := proxy.New(proxy.Deps{
		TTLFor:       cfg.TTLFor,
		SWR:          cfg.SWRWindow,
		StaleOnError: cfg.StaleOnError,
		MaxEntry:     cfg.MaxEntry,
		Up:           up,
		Cache:        db,
		Clock:        canonical.RealClock,
	})
	outer := httptest.NewServer(ph)
	t.Cleanup(outer.Close)
	return cfg, up, outer.URL, func() {}
}

// TestLiveEdgeQueryBaseline — 9 edge-кейсов через прокси против живого
// upstream: допустимые статусы = живым измерениям. 100КБ-значение upstream
// отсекает недетерминированно {417, 502} (оба — отказ nginx на гигантский
// query); пустые сегменты пути — mux-слой контейнера (307) вне контракта
// прокси, проверяется только гвард 404; /V2/… — документированное
// расхождение: upstream терпит регистр пути (200), гвард прокси строг (404).
// Skip при недоступности upstream.
func TestLiveEdgeQueryBaseline(t *testing.T) {
	cfg, up, proxyURL, done := liveHarness(t)
	_ = cfg
	defer done()

	probe, err := up.Fetch(context.Background(), http.MethodGet, "/v2/dictionary/category", "json")
	if err != nil {
		t.Skipf("live upstream unreachable: %v", err)
	}
	_ = probe.Body.Close()

	// Клиент без следования redirect'ам: смотрим статусы как есть.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	cases := []struct {
		name        string
		path        string
		query       string
		allowVia    []int // допустимые статусы прокси
		allowDirect []int // допустимые статусы прямого upstream; nil — прямая проверка не выполняется (слой вне контракта)
	}{
		{"empty query", "/v2/calculate/tariff", "", []int{400}, []int{400}},
		{"duplicate segments with valid params", "/v2/calculate/tariff", "json&json&object=2000&weight=20&from=101000&to=190005", []int{200}, []int{200}},
		{"duplicate bare params without object", "/v2/calculate/tariff", "json&json&json", []int{400}, []int{400}},
		{"unicode percent-encoded value", "/v2/calculate/tariff", "json&object=%D0%B0%D0%B1%D0%B2", []int{400}, []int{400}},
		{"encoded separators in value", "/v2/calculate/tariff", "json&object=a%2Fb%3Fc", []int{400}, []int{400}},
		{"100KB value", "/v2/calculate/tariff", "json&object=" + strings.Repeat("x", 100_000), []int{417, 502}, []int{417, 502}},
		{"empty path segments", "//v2//dictionary/category", "json", []int{404}, nil},
		{"path register", "/V2/dictionary/category", "json", []int{404}, []int{200}},
		{"mixed percent edges", "/v2/calculate/tariff", "json&object=%2%D0%%31", []int{400}, []int{400}},
		{"param register", "/v2/dictionary/category", "json&category=100&CATEGORY=100", []int{200}, []int{200}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var directStatus int
			if tc.allowDirect != nil {
				resp, err := up.Fetch(context.Background(), http.MethodGet, tc.path, tc.query)
				require.NoError(t, err)
				directStatus = resp.StatusCode
				_ = resp.Body.Close()
				require.Contains(t, tc.allowDirect, directStatus, "direct upstream baseline")
			}
			req, err := http.NewRequest(http.MethodGet, proxyURL+tc.path+"?"+tc.query, nil)
			require.NoError(t, err)
			via, err := noRedirect.Do(req)
			require.NoError(t, err)
			defer func() { _ = via.Body.Close() }()
			require.Contains(t, tc.allowVia, via.StatusCode, "via proxy baseline")
		})
	}
}

var noRedirectClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}
