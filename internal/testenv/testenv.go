// Package testenv — общие тестовые сборки: фейковые часы и стек
// mock-upstream + bbolt-кэш + прокси.
package testenv

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/cache"
	"github.com/igrigorievit/rpot/internal/canonical"
	"github.com/igrigorievit/rpot/internal/mockupstream"
	"github.com/igrigorievit/rpot/internal/proxy"
	"github.com/igrigorievit/rpot/internal/upstream"
)

// upstreamNew — клиент к моку.
func upstreamNew(base string) *upstream.Client { return upstream.New(base) }

// FakeClock — управляемые часы для тестов свежести, SWR и date-fallback.
type FakeClock struct {
	mu sync.Mutex
	t  time.Time
}

// NewClock — часы с фиксированным начальным временем.
func NewClock(start time.Time) *FakeClock {
	return &FakeClock{t: start}
}

// Now — текущее время.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Advance — сдвиг времени вперёд.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// Stack — собранный прокси с мок-upstream и временным кэшем.
type Stack struct {
	Mock  *mockupstream.Server
	Cache *cache.Cache
	Proxy http.Handler
	URL   string // внешний httptest-сервер поверх прокси
	TTL   time.Duration
	SWR   time.Duration
	Clock *FakeClock
}

// NewStack — сборка; очистка через t.Cleanup.
func NewStack(t *testing.T, ttl, swr time.Duration, maxEntry int64) *Stack {
	t.Helper()
	mock := mockupstream.New()
	db, err := cache.Open(filepath.Join(t.TempDir(), "cache.bbolt"), 16<<20)
	if err != nil {
		t.Fatalf("cache open: %v", err)
	}
	clock := NewClock(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	ph := proxy.New(proxy.Deps{
		TTLFor: func(class string) time.Duration {
			if class == string(canonical.ClassCalculate) {
				return ttl
			}
			return 24 * time.Hour
		},
		SWR:          swr,
		StaleOnError: true,
		MaxEntry:     maxEntry,
		Up:           upstreamNew(mock.URL),
		Cache:        db,
		Clock:        clock.Now,
		Log:          nil,
	})
	outer := httptest.NewServer(ph)
	t.Cleanup(func() {
		outer.Close()
		mock.Close()
		_ = db.Close()
	})
	return &Stack{Mock: mock, Cache: db, Proxy: ph, URL: outer.URL, TTL: ttl, SWR: swr, Clock: clock}
}
