// Package admin — админ-поверхность /admin/*: health, stats, purge, warm.
// Доступ только с loopback-адреса клиента; во флоте операции per-инстансные.
package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/igrigorievit/rpot/internal/upstream"
	"github.com/igrigorievit/rpot/internal/warm"
)

// Handler — обработчик /admin/*.
type Handler struct {
	cache       *cache.Cache
	up          *upstream.Client
	warm        *warm.Warmer
	log         *slog.Logger
	lastUpstate atomic.Value // string: ok / down / unknown
}

// New — сборка.
func New(cache *cache.Cache, up *upstream.Client, warmer *warm.Warmer, log *slog.Logger) *Handler {
	h := &Handler{cache: cache, up: up, warm: warmer, log: log}
	h.lastUpstate.Store("unknown")
	return h
}

// ServeHTTP — маршрутизация /admin/* с loopback-гвардом.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"errors": []map[string]any{{"msg": "admin is loopback-only", "type": 0}},
		})
		return
	}
	switch {
	case r.URL.Path == "/admin/health" && r.Method == http.MethodGet:
		h.health(w, r)
	case r.URL.Path == "/admin/stats" && r.Method == http.MethodGet:
		h.stats(w)
	case r.URL.Path == "/admin/purge" && r.Method == http.MethodPost:
		h.purge(w, r)
	case r.URL.Path == "/admin/warm" && r.Method == http.MethodPost:
		h.startWarm(w)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{
			"errors": []map[string]any{{"msg": "not found", "type": 0}},
		})
	}
}

// isLoopback — клиент подключён с loopback-адреса.
func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return host == "127.0.0.1" || host == "::1"
}

// health — состояние сервиса; ?live=1 добавляет живую проверку upstream.
func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	state := h.lastUpstate.Load().(string)
	if r.URL.Query().Get("live") == "1" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		resp, err := h.up.Fetch(ctx, http.MethodGet, "/v2/dictionary/category", "json")
		if err != nil {
			state = "down"
		} else {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				state = "ok"
			} else {
				state = "down"
			}
		}
		h.lastUpstate.Store(state)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"upstream": state,
		"now":      time.Now().UTC().Format(time.RFC3339),
	})
}

// statsBody — flattened снимок: счётчики + кэш + прогрев.
type statsBody struct {
	cache.Stats
	Warm      warm.State `json:"warm"`
	LastKnown string     `json:"upstream_last_known"`
}

// stats — hit/miss/stale/коалесцированные счётчики, used/лимит кэша,
// число записей, версия upstream, статус прогрева.
func (h *Handler) stats(w http.ResponseWriter) {
	body := statsBody{
		Stats:     h.cache.Stats(),
		Warm:      h.warm.State(),
		LastKnown: h.lastUpstate.Load().(string),
	}
	writeJSON(w, http.StatusOK, body)
}

// purge — удаление записей класса (?class=calculate|dictionary|postoffice|all).
func (h *Handler) purge(w http.ResponseWriter, r *http.Request) {
	class := r.URL.Query().Get("class")
	if class == "" {
		class = "all"
	}
	switch class {
	case "all", "calculate", "dictionary", "postoffice":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"errors": []map[string]any{{"msg": "unknown class: " + class, "type": 0}},
		})
		return
	}
	if class == "all" {
		class = ""
	}
	removed, err := h.cache.Purge(class)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"errors": []map[string]any{{"msg": "purge failed: " + err.Error(), "type": 0}},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purged": removed})
}

// startWarm — запуск прохода прогрева; во время идущего прохода — 202
// со статусом идущего, второй проход не создаётся.
func (h *Handler) startWarm(w http.ResponseWriter) {
	if h.warm.Start() {
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "started"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "running", "warm": h.warm.State()})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json;charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
