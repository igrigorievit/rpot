package warm_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/testenv"
	"github.com/stretchr/testify/require"
)

// TestWarmWalkAbortMarksFailed — аборт прохода (нераспарсенный корень) виден
// в состоянии: Failed и LastError заполнены, а не «успешный» пустой проход.
func TestWarmWalkAbortMarksFailed(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	st.Mock.SetBehavior(func(*http.Request) (int, []byte, http.Header) {
		return 200, []byte("not-json"), http.Header{} // корень справочника не парсится
	})
	w := newWarmer(t, st)

	w.Run()

	require.Equal(t, 1, w.State().Failed)
	require.NotEmpty(t, w.State().LastError)
	require.Equal(t, 1, w.State().Fetched) // корневой fetch был, дальше проход оборвался
}

// TestWarmCyclicTreeTerminates — циклическое дерево (110 → 100) не зацикливает
// BFS: проход конечен, fetched ограничен.
func TestWarmCyclicTreeTerminates(t *testing.T) {
	st := testenv.NewStack(t, time.Hour, time.Minute, 10<<20)
	st.Mock.SetBehavior(func(r *http.Request) (int, []byte, http.Header) {
		switch {
		case r.URL.Path == "/v2/dictionary/category":
			return 200, []byte(`{"category":[{"id":100,"child":[{"id":2000},{"id":2001}]}]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/category/100":
			return 200, []byte(`{"id":100,"category":[{"id":110}]}`), http.Header{}
		case r.URL.Path == "/v2/dictionary/category/110":
			return 200, []byte(`{"id":110,"category":[{"id":100}]}`), http.Header{} // цикл
		case strings.HasPrefix(r.URL.Path, "/v2/dictionary/object/"):
			return 200, []byte(`{"id":2000}`), http.Header{}
		default:
			return 200, []byte(`{}`), http.Header{} // service, country, postsend
		}
	})
	w := newWarmer(t, st)

	w.Run()

	// category(1) + cat/100 + cat/110 (2) + object 2000, 2001 (2)
	// + service + country + postsend (3) = 8; цикл 110→100 отсечён visited.
	require.Equal(t, 8, w.State().Fetched)
	require.Equal(t, 0, w.State().Failed)
	require.False(t, w.State().Running)
}
