// Package proxy — прозрачный кэширующий реверс-прокси /v2/*: TTL-политика,
// stale-while-revalidate, stale-if-error, singleflight, date-fallback.
package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/igrigorievit/rpot/internal/canonical"
	"github.com/igrigorievit/rpot/internal/upstream"
	"golang.org/x/sync/singleflight"
)

// FallbackDepth — глубина date-fallback: перебор D−1…D−depth (только
// локальные lookups, дней полного офлайна пережидает до недели).
const FallbackDepth = 7

// fetchTimeout — предел общего upstream-fetch для коалесинга и ревалидации
// по месту: отмена HTTP-запроса одного клиента не влияет на общий результат
// остальных ожидавших.
const fetchTimeout = 60 * time.Second

// detachedFetchCtx — контекст общего fetch'а, не связанный с чьим-либо запросом.
func detachedFetchCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), fetchTimeout)
}

// Deps — зависимости обработчика.
type Deps struct {
	TTLFor       func(class string) time.Duration
	SWR          time.Duration
	StaleOnError bool
	MaxEntry     int64
	Up           *upstream.Client
	Cache        *cache.Cache
	Clock        canonical.Clock
	Log          *slog.Logger
}

// Handler — обработчик /v2/*.
type Handler struct {
	ttlFor       func(class string) time.Duration
	swr          time.Duration
	staleOnError bool
	maxEntry     int64
	up           *upstream.Client
	cache        *cache.Cache
	clock        canonical.Clock
	log          *slog.Logger
	sf           singleflight.Group
	revalidating sync.Map // ключ → true: фоновая ревалидация уже идёт
}

// New — сборка обработчика.
func New(d Deps) *Handler {
	return &Handler{
		ttlFor:       d.TTLFor,
		swr:          d.SWR,
		staleOnError: d.StaleOnError,
		maxEntry:     d.MaxEntry,
		up:           d.Up,
		cache:        d.Cache,
		clock:        d.Clock,
		log:          d.Log,
	}
}

// fetchResult — результат похода в upstream, общий для коалесированных запросов.
type fetchResult struct {
	status      int
	contentType string
	allowOrigin string
	location    string
	retryAfter  string
	body        []byte
	oversized   bool
	err         error
}

// ServeHTTP — точка входа прокси.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/v2/") {
		h.writeError(w, http.StatusNotFound, "not found: service proxies GET /v2/* only")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.handleGet(w, r)
	case http.MethodHead:
		// HEAD: passthrough в upstream БЕЗ записи в кэш (no-store) —
		// upstream отвечает на HEAD 400 с телом ошибки; запись под общим
		// с GET ключом отравила бы GET на весь TTL класса.
		ctx, cancel := detachedFetchCtx()
		defer cancel()
		fr := h.fetch(ctx, r.Method, r.URL.Path, r.URL.RawQuery)
		if fr.err != nil {
			h.writeError(w, http.StatusBadGateway, "upstream unavailable")
			return
		}
		h.serveFetch(w, &fr, "MISS", 0)
	case http.MethodOptions:
		// Синтез CORS-preflight: upstream на OPTIONS отвечает 200 + Allow,
		// но без Access-Control-* — passthrough не спас бы preflight браузера.
		// Max-Age кэширует preflight в браузере на 10 минут — без него браузеры
		// ревалидируют preflight перед каждым кросс-доменным запросом.
		h.commonHeaders(w, "", "*", "", 0, false)
		w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
	default:
		h.writeError(w, http.StatusNotFound, "not found: service proxies GET /v2/* only")
	}
}

// handleGet — основной кэширующий путь.
func (h *Handler) handleGet(w http.ResponseWriter, r *http.Request) {
	path, query := r.URL.Path, r.URL.RawQuery
	class := string(canonical.Classify(path))
	key := canonical.Key(path, query, h.clock)

	entry, found := h.cache.Get(key)
	if !found {
		h.miss(w, r, path, query, key, class)
		return
	}

	age := entry.Age(h.clock())
	ttl := time.Duration(entry.TTL) * time.Second
	switch {
	case age <= int64(ttl.Seconds()):
		_ = h.cache.Inc("hits")
		h.serveEntry(w, entry, "HIT", age, false)
	case age <= int64((ttl + h.swr).Seconds()):
		// Немедленный устаревший ответ + фоновая ревалидация (singleflight).
		_, busy := h.revalidating.LoadOrStore(key, true)
		if busy {
			_ = h.cache.Inc("updating")
			h.serveEntry(w, entry, "UPDATING", age, true)
			return
		}
		_ = h.cache.Inc("stale")
		h.serveEntry(w, entry, "STALE", age, true)
		go h.backgroundRevalidate(path, query, key, class)
	default:
		// Ревалидация по месту; при отказе upstream — устаревшая запись любого возраста.
		ctx, cancel := detachedFetchCtx()
		defer cancel()
		res, err, _ := h.sf.Do("fetch:"+key, func() (any, error) {
			return h.fetch(ctx, http.MethodGet, path, query), nil
		})
		fr := res.(fetchResult)
		if err == nil && fr.err == nil && fr.status < 500 {
			h.store(key, class, &fr)
			// Ответ от upstream посчитан: иначе hits+misses занижены
			// относительно обслуженных запросов, hit-rate в stats искажён.
			_ = h.cache.Inc("misses")
			h.serveFetch(w, &fr, "MISS", 0)
			return
		}
		if h.staleOnError {
			_ = h.cache.Inc("stale")
			h.serveEntry(w, entry, "STALE", age, true)
			return
		}
		h.writeError(w, http.StatusBadGateway, "upstream unavailable and stale serving is disabled")
	}
}

// miss — записи нет: поход в upstream (коалесинг одинаковых ключей),
// при отказе — date-fallback или честный 502.
func (h *Handler) miss(w http.ResponseWriter, r *http.Request, path, query, key, class string) {
	executed := false
	ctx, cancel := detachedFetchCtx()
	defer cancel()
	res, err, shared := h.sf.Do("fetch:"+key, func() (any, error) {
		executed = true // у каждого участника своя переменная: winner — true, ожидавшие — false
		return h.fetch(ctx, http.MethodGet, path, query), nil
	})
	fr := res.(fetchResult)
	// Коалесцированный — ждал чужой fetch, а не выполнял свой.
	if shared && !executed {
		_ = h.cache.Inc("coalesced")
	}
	if err == nil && fr.err == nil && fr.status < 500 {
		h.store(key, class, &fr)
		_ = h.cache.Inc("misses")
		h.serveFetch(w, &fr, "MISS", 0)
		return
	}
	_ = h.cache.Inc("upstream_errors")

	// date-fallback только для резолвнутой даты: явный date не подменяется.
	if h.staleOnError && !canonical.HasExplicitDate(query) {
		if e := h.lookupFallback(path, query); e != nil {
			_ = h.cache.Inc("fallback")
			h.serveEntry(w, e, "STALE", e.Age(h.clock()), true)
			return
		}
	}
	h.writeError(w, http.StatusBadGateway, "upstream unavailable and no cached data for this request")
}

// lookupFallback — перебор ключей D−1…D−depth (только локальные lookups).
func (h *Handler) lookupFallback(path, query string) *cache.Entry {
	for _, k := range canonical.FallbackKeys(path, query, h.clock, FallbackDepth) {
		if e, ok := h.cache.Get(k); ok {
			return e
		}
	}
	return nil
}

// backgroundRevalidate — фоновое обновление записи после отдачи устаревшего
// ответа. Ошибка не трогает запись: она остаётся до следующей ревалидации.
func (h *Handler) backgroundRevalidate(path, query, key, class string) {
	defer h.revalidating.Delete(key)
	ctx, cancel := detachedFetchCtx()
	defer cancel()
	res, err, _ := h.sf.Do("fetch:"+key, func() (any, error) {
		return h.fetch(ctx, http.MethodGet, path, query), nil
	})
	if err != nil {
		return
	}
	fr := res.(fetchResult)
	if fr.err == nil && fr.status < 500 {
		h.store(key, class, &fr)
	}
}

// fetch — поход в upstream: чтение тела с пределом, извлечение заголовков.
func (h *Handler) fetch(ctx context.Context, method, path, query string) fetchResult {
	resp, err := h.up.Fetch(ctx, method, path, query)
	if err != nil {
		return fetchResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, h.maxEntry+1))
	if err != nil {
		return fetchResult{err: err}
	}
	oversized := int64(len(body)) > h.maxEntry
	if oversized {
		// Тело крупнее предела кэша: клиенту — целиком (байтовый pass-through),
		// в кэш не пишется. Реальные тела upstream — единицы сотен КБ; предел
		// защищает кэш, не клиента.
		rest, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return fetchResult{err: readErr}
		}
		body = append(body, rest...)
	}
	return fetchResult{
		status:      resp.StatusCode,
		contentType: resp.Header.Get("Content-Type"),
		allowOrigin: resp.Header.Get("Access-Control-Allow-Origin"),
		location:    resp.Header.Get("Location"),
		retryAfter:  resp.Header.Get("Retry-After"),
		body:        body,
		oversized:   oversized,
	}
}

// store — сохранение ответа в кэш (не 5xx, не 429, не oversized). Ошибки
// сохранения не мешают клиенту получить ответ.
func (h *Handler) store(key, class string, fr *fetchResult) {
	// 429 — недетерминированный во времени ответ rate-limiter'а: кэш продлил бы
	// отказ всем клиентам ключа после того, как upstream уже отпустил.
	if fr.err != nil || fr.status >= 500 || fr.status == http.StatusTooManyRequests || fr.oversized {
		return
	}
	entry := &cache.Entry{
		Status:      fr.status,
		ContentType: fr.contentType,
		AllowOrigin: fr.allowOrigin,
		Location:    fr.location,
		RetryAfter:  fr.retryAfter,
		Body:        fr.body,
		StoredAt:    h.clock().Unix(),
		Class:       class,
		TTL:         int64(h.ttlFor(class).Seconds()),
		Version:     versionOf(fr.body),
	}
	if err := h.cache.Put(key, entry); err != nil && h.log != nil {
		h.log.Warn("cache put failed", "key", key[:8], "err", err)
	}
}

// serveFetch — пересылка ответа upstream как есть (Set-Cookie не пересылается).
func (h *Handler) serveFetch(w http.ResponseWriter, fr *fetchResult, xcache string, age int64) {
	h.commonHeaders(w, fr.contentType, fr.allowOrigin, xcache, age, false)
	h.hintHeaders(w, fr.location, fr.retryAfter)
	w.WriteHeader(fr.status)
	_, _ = w.Write(fr.body) //nolint:gosec // G705: passthrough-прокси пересылает тело upstream по назначению
}

// serveEntry — отдача записи из кэша.
func (h *Handler) serveEntry(w http.ResponseWriter, e *cache.Entry, xcache string, age int64, stale bool) {
	h.commonHeaders(w, e.ContentType, e.AllowOrigin, xcache, age, stale)
	h.hintHeaders(w, e.Location, e.RetryAfter)
	w.WriteHeader(e.Status)
	_, _ = w.Write(e.Body) //nolint:gosec // G705: passthrough-прокси пересылает тело upstream по назначению
}

// hintHeaders — заголовки-хинты upstream (Location/Retry-After), если есть.
func (h *Handler) hintHeaders(w http.ResponseWriter, location, retryAfter string) {
	if location != "" {
		w.Header().Set("Location", location)
	}
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
}

// commonHeaders — метки свежести поверх pass-through.
func (h *Handler) commonHeaders(w http.ResponseWriter, contentType, allowOrigin, xcache string, age int64, stale bool) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	if allowOrigin != "" {
		w.Header().Set("Access-Control-Allow-Origin", allowOrigin)
	}
	w.Header().Set("X-Cache-Status", xcache)
	w.Header().Set("Age", fmt.Sprintf("%d", age))
	if stale {
		w.Header().Set("Warning", `110 - "Response is stale"`)
	}
}

// writeError — ошибка прокси в формате errors[] upstream.
func (h *Handler) writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json;charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"errors": []map[string]any{{"msg": msg, "type": 0}},
	})
}

// versionOf — версия upstream из тела ответа (для /admin/stats); не JSON — пусто.
func versionOf(body []byte) string {
	var probe struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &probe) == nil {
		return probe.Version
	}
	return ""
}
