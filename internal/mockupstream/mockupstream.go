// Package mockupstream — тестовый upstream: счётчик вызовов по запросам,
// управляемое поведение (статус/тело/задержка), дефолтные заголовки upstream
// (Set-Cookie, Access-Control-Allow-Origin).
package mockupstream

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// Server — мок upstream.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	hits     map[string]int
	behavior func(r *http.Request) (status int, body []byte, extra http.Header)
	delay    time.Duration
}

// New — запуск мока; вызывавший закрывает Server.Close().
func New() *Server {
	s := &Server{hits: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.hits[r.URL.Path+"?"+r.URL.RawQuery]++
	behavior, delay := s.behavior, s.delay
	s.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}
	if behavior != nil {
		status, body, extra := behavior(r)
		for k, vs := range extra {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "application/json;charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Set-Cookie", "session-cookie=mock; Path=/; HttpOnly")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"version":"3.21.12.872","caption":"mock","date":20261222}`))
}

// Hits — число вызовов конкретного path?query.
func (s *Server) Hits(pathQuery string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[pathQuery]
}

// TotalHits — общее число вызовов.
func (s *Server) TotalHits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, n := range s.hits {
		total += n
	}
	return total
}

// SetBehavior — переопределение ответов; nil возвращает дефолт.
func (s *Server) SetBehavior(f func(r *http.Request) (status int, body []byte, extra http.Header)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behavior = f
}

// SetDelay — задержка перед ответом (для тестов коалесинга и warm-lock).
func (s *Server) SetDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delay = d
}

// UpstreamError — поведение «upstream недоступен/ошибся»: 500 с пустым телом.
func UpstreamError(r *http.Request) (int, []byte, http.Header) {
	return http.StatusInternalServerError, []byte("mock upstream error"), http.Header{}
}

// Fixed — поведение с фиксированным статусом и телом.
func Fixed(status int, body string) func(*http.Request) (int, []byte, http.Header) {
	return func(*http.Request) (int, []byte, http.Header) { return status, []byte(body), http.Header{} }
}
