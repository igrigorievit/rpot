package canonical_test

import (
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/canonical"
	"github.com/stretchr/testify/require"
)

func TestClassify(t *testing.T) {
	cases := map[string]canonical.Class{
		"/v2/calculate/tariff":             canonical.ClassCalculate,
		"/v2/calculate/tariff/delivery":    canonical.ClassCalculate,
		"/v2/dictionary/postoffice/101000": canonical.ClassPostOffice,
		"/v2/dictionary/category":          canonical.ClassDictionary,
		"/v2/dictionary/object/2000":       canonical.ClassDictionary,
		"/v2/dictionary/service":           canonical.ClassDictionary,
		"/v2/nonsense":                     canonical.ClassDictionary, // неизвестные — словарный TTL
	}
	for path, want := range cases {
		require.Equal(t, want, canonical.Classify(path), path)
	}
}

func TestHasExplicitDate(t *testing.T) {
	require.True(t, canonical.HasExplicitDate("date=20260101&object=2000"))
	require.True(t, canonical.HasExplicitDate("object=2000&date=20260101"))
	require.False(t, canonical.HasExplicitDate("object=2000&weight=20"))
	require.False(t, canonical.HasExplicitDate("date")) // bare-параметр без значения
	require.False(t, canonical.HasExplicitDate(""))
	require.False(t, canonical.HasExplicitDate("object=2000&date="), // пустое значение = «сегодня» у upstream
		"пустое date= семантически равно отсутствию")
}

// TestEmptyDateParamIsDateScoped — запрос с пустым date= скопирован по дням,
// как запрос вовсе без date (upstream резолвит пустое значение в «сегодня»).
func TestEmptyDateParamIsDateScoped(t *testing.T) {
	q := "json&object=2000&weight=20&date="
	d1 := canonical.KeyFor("/v2/calculate/tariff", q, "20261222")
	d2 := canonical.KeyFor("/v2/calculate/tariff", q, "20261223")
	require.NotEqual(t, d1, d2, "ключ с пустым date= должен меняться от дня")
}

func TestMoscowMidnight(t *testing.T) {
	// 21:30 UTC = 00:30 MSK следующего дня — дата уже новая.
	lateUTC := time.Date(2026, 12, 22, 21, 30, 0, 0, time.UTC)
	require.Equal(t, "20261223", canonical.Day(lateUTC))
	// 20:00 UTC = 23:00 MSK — дата ещё вчерашняя.
	earlyUTC := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
	require.Equal(t, "20261222", canonical.Day(earlyUTC))
}

func TestKeyDateInjection(t *testing.T) {
	query := "json&object=2000&weight=20"
	day1 := canonical.KeyFor("/v2/calculate/tariff", query, "20261222")
	day2 := canonical.KeyFor("/v2/calculate/tariff", query, "20261223")
	require.NotEqual(t, day1, day2, "без date ключ меняется от дня")

	withDate := "json&object=2000&date=20260101"
	require.Equal(t,
		canonical.KeyFor("/v2/calculate/tariff", withDate, "20261222"),
		canonical.KeyFor("/v2/calculate/tariff", withDate, "20261223"),
		"явный date делает ключ детерминированным",
	)
}

func TestKeyDeterministicAndSensitive(t *testing.T) {
	a := canonical.KeyFor("/v2/calculate/tariff", "json&object=2000&weight=20", "20261222")
	b := canonical.KeyFor("/v2/calculate/tariff", "json&object=2000&weight=20", "20261222")
	require.Equal(t, a, b)
	c := canonical.KeyFor("/v2/calculate/tariff", "json&object=2000&weight=21", "20261222")
	require.NotEqual(t, a, c)
	// bare-параметр и пустое значение — разные query-строки, разные ключи.
	require.NotEqual(t,
		canonical.KeyFor("/v2/calculate/tariff", "json&object=2000", "20261222"),
		canonical.KeyFor("/v2/calculate/tariff", "json=&object=2000", "20261222"),
	)
}

func TestFallbackKeys(t *testing.T) {
	clock := func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	keys := canonical.FallbackKeys("/v2/dictionary/country", "json", clock, 7)
	require.Len(t, keys, 7)
	unique := map[string]bool{}
	for _, k := range keys {
		unique[k] = true
	}
	require.Len(t, unique, 7)
	require.NotEqual(t, keys[0], canonical.Key("/v2/dictionary/country", "json", clock),
		"fallback-ключ вчерашнего дня не совпадает с сегодняшним")
}
