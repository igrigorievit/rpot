// Package warm — прогрев справочников через собственный прокси-обработчик:
// проход по BFS-дереву категорий + service/country/postsend.
package warm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// State — статус прохода прогрева (для /admin/stats и /admin/warm).
type State struct {
	Running   bool      `json:"running"`
	StartedAt time.Time `json:"started_at,omitempty"`
	LastRun   time.Time `json:"last_run,omitempty"`
	Fetched   int       `json:"fetched"`       // upstream-вызовы (X-Cache: MISS)
	Skipped   int       `json:"skipped_fresh"` // fresh-записи (X-Cache: HIT)
	Failed    int       `json:"failed"`
	LastError string    `json:"last_error,omitempty"`
}

// Warmer — проход прогрева с сериализацией warm-lock'ом.
type Warmer struct {
	selfBase string
	client   *http.Client
	log      *slog.Logger

	mu    sync.Mutex
	state State
}

// New — сборка. listen — адрес слушателя сервиса (порт для self-запросов).
func New(listen string, log *slog.Logger) *Warmer {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		port = strings.TrimPrefix(listen, ":")
	}
	return &Warmer{
		selfBase: "http://127.0.0.1:" + port,
		client:   &http.Client{Timeout: 10 * time.Second},
		log:      log,
	}
}

// State — снимок статуса.
func (w *Warmer) State() State {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state
}

// Start — запуск прохода в фоне. false, если проход уже идёт.
func (w *Warmer) Start() bool {
	if !w.begin() {
		return false
	}
	go w.run()
	return true
}

// Run — синхронный проход (тесты); false-возврат через состояние.
func (w *Warmer) Run() {
	if !w.begin() {
		return
	}
	w.run()
}

// begin — захват warm-lock'а: Running=true, StartedAt=now.
func (w *Warmer) begin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state.Running {
		return false
	}
	w.state = State{Running: true, StartedAt: time.Now()}
	return true
}

// run — один последовательный проход.
func (w *Warmer) run() {
	defer func() {
		w.mu.Lock()
		w.state.Running = false
		w.state.LastRun = time.Now()
		w.mu.Unlock()
	}()
	ctx := context.Background()
	if err := w.walk(ctx); err != nil {
		// Аборт прохода (например, нераспарсенный корень справочника) —
		// виден в состоянии: stats и warm показывают abort, а не успех.
		w.mu.Lock()
		w.state.Failed++
		w.state.LastError = err.Error()
		w.mu.Unlock()
		if w.log != nil {
			w.log.Warn("warm pass finished with error", "err", err)
		}
	}
}

// JSON-формы ответов справочников (минимально необходимые поля).
type categoryList struct {
	Category []categoryItem `json:"category"`
}
type categoryItem struct {
	Id    int64      `json:"id"`
	Child []childRef `json:"child"`
}
type childRef struct {
	Id int64 `json:"id"`
}

// walk — BFS от корневого списка категорий: child корня — коды объектов,
// category/{id} — вложенные категории; лист завершает ветку.
func (w *Warmer) walk(ctx context.Context) error {
	raw, err := w.get(ctx, "/v2/dictionary/category")
	if err != nil {
		return fmt.Errorf("root category list: %w", err)
	}
	var root categoryList
	if err := json.Unmarshal(raw, &root); err != nil {
		return fmt.Errorf("decode root category list: %w", err)
	}
	for _, cat := range root.Category {
		objects := make([]int64, 0, len(cat.Child))
		for _, ch := range cat.Child {
			objects = append(objects, ch.Id)
		}
		// visited — страховка от циклического дерева: повтор категории
		// не ставится в очередь, проход конечен.
		visited := map[int64]bool{cat.Id: true}
		queue := []int64{cat.Id}
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			if raw, err := w.get(ctx, "/v2/dictionary/category/"+strconv.FormatInt(id, 10)); err != nil {
				w.mu.Lock()
				w.state.Failed++
				w.state.LastError = err.Error()
				w.mu.Unlock()
			} else {
				var sub categoryList
				if json.Unmarshal(raw, &sub) == nil {
					for _, sc := range sub.Category {
						if !visited[sc.Id] {
							visited[sc.Id] = true
							queue = append(queue, sc.Id)
						}
					}
				}
			}
		}
		for _, obj := range objects {
			if _, err := w.get(ctx, "/v2/dictionary/object/"+strconv.FormatInt(obj, 10)); err != nil {
				w.mu.Lock()
				w.state.Failed++
				w.state.LastError = err.Error()
				w.mu.Unlock()
			}
		}
	}
	for _, p := range []string{"/v2/dictionary/service", "/v2/dictionary/country", "/v2/dictionary/postsend"} {
		if _, err := w.get(ctx, p); err != nil {
			w.mu.Lock()
			w.state.Failed++
			w.state.LastError = err.Error()
			w.mu.Unlock()
		}
	}
	return nil
}

// get — self-GET через собственный прокси: кэш наполняется политикой сервиса,
// fresh-записи пропускаются (X-Cache: HIT) без похода в upstream.
func (w *Warmer) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.selfBase+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("self get %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case resp.StatusCode >= 500:
		w.state.Failed++
		w.state.LastError = fmt.Sprintf("%s: upstream status %d", path, resp.StatusCode)
	case resp.Header.Get("X-Cache-Status") == "HIT":
		w.state.Skipped++
	default:
		w.state.Fetched++
	}
	return body, nil
}
