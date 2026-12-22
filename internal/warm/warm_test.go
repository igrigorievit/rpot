package warm_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/testenv"
	"github.com/igrigorievit/rpot/internal/warm"
	"github.com/stretchr/testify/require"
)

// treeBehavior — мок справочников: дерево категорий 100→{2000,2001}→110,
// 101→{3000}; object/{id}, service, country, postsend.
func treeBehavior() func(*http.Request) (int, []byte, http.Header) {
	return func(r *http.Request) (int, []byte, http.Header) {
		switch {
		case r.URL.Path == "/v2/dictionary/category":
			return 200, []byte(`{"version_api":2,"category":[` +
				`{"id":100,"child":[{"id":2000},{"id":2001}]},` +
				`{"id":101,"child":[{"id":3000}]}]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/category/100":
			return 200, []byte(`{"id":100,"category":[{"id":110}]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/category/110":
			return 200, []byte(`{"id":110,"category":[]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/category/101":
			return 200, []byte(`{"id":101,"category":[]}`), http.Header{}
		case strings.HasPrefix(r.URL.Path, "/v2/dictionary/object/"):
			return 200, []byte(`{"id":2000,"name":"Объект"}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/service":
			return 200, []byte(`{"service":[{"id":2}]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/country":
			return 200, []byte(`{"country":[{"id":895}]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/postsend":
			return 200, []byte(`{"product":[]}`), http.Header{}
		default:
			return 404, []byte(`{}`), http.Header{}
		}
	}
}

func newWarmer(t *testing.T, st *testenv.Stack) *warm.Warmer {
	t.Helper()
	return warm.New(strings.TrimPrefix(st.URL, "http://"), nil)
}

func TestWarmFillsCache(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	st.Mock.SetBehavior(treeBehavior())
	w := newWarmer(t, st)

	w.Run()

	// category(1) + category/100,101,110 (3) + object 2000,2001,3000 (3)
	// + service + country + postsend (3) = 10.
	require.Equal(t, 10, st.Mock.TotalHits())
	require.Equal(t, 10, w.State().Fetched)
	require.Equal(t, 0, w.State().Failed)
	require.False(t, w.State().Running)
	require.Equal(t, 10, st.Cache.Stats().Entries)
}

func TestWarmFreshSkip(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	st.Mock.SetBehavior(treeBehavior())
	w := newWarmer(t, st)

	w.Run()
	first := st.Mock.TotalHits()
	w.Run()
	require.Equal(t, first, st.Mock.TotalHits(), "второй проход не ходит в upstream: fresh пропущены")
	require.Equal(t, 10, w.State().Skipped)
}

func TestWarmLockSerializes(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	st.Mock.SetBehavior(treeBehavior())
	st.Mock.SetDelay(150 * time.Millisecond)
	w := newWarmer(t, st)

	started := w.Start()
	require.True(t, started, "первый проход запускается")
	started = w.Start()
	require.False(t, started, "второй проход во время идущего не создаётся")

	require.Eventually(t, func() bool {
		return !w.State().Running
	}, 5*time.Second, 50*time.Millisecond)
}

func TestWarmErrorContinues(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	base := treeBehavior()
	st.Mock.SetBehavior(func(r *http.Request) (int, []byte, http.Header) {
		if r.URL.Path == "/v2/dictionary/object/2001" {
			return 500, []byte("boom"), http.Header{}
		}
		return base(r)
	})
	w := newWarmer(t, st)

	w.Run()
	require.Equal(t, 1, w.State().Failed)
	// Прогрев ходит через собственный прокси: upstream 500 маскируется
	// в 502 прокси (upstream недоступен, кэша нет) — warm видит 502.
	require.Contains(t, w.State().LastError, "502")
	// Остальные элементы добраны: 10 всего, 1 ошибка → 9 fetched.
	require.Equal(t, 9, w.State().Fetched)
}
