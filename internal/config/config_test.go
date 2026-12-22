package config_test

import (
	"testing"
	"time"

	"github.com/igrigorievit/rpot/internal/config"
	"github.com/stretchr/testify/require"
)

// TestValidDefaultsPass — дефолтный конфиг валиден (без внешнего ENV).
func TestValidDefaultsPass(t *testing.T) {
	cfg, err := config.New()
	require.NoError(t, err)
	require.Equal(t, "https://tariff.pochta.ru", cfg.UpstreamURL)
	require.Positive(t, cfg.CacheSizeLimit)
}

// TestBareSecondsDurationRejected — голое число без единицы (как в старом
// .env.example) даёт ошибку парсинга на старте; контракт задокументирован
// в docs/config.md.
func TestBareSecondsDurationRejected(t *testing.T) {
	t.Setenv("RPOT_TTL_CALCULATE", "43200")
	_, err := config.New()
	require.Error(t, err)
	require.Contains(t, err.Error(), "missing unit")

	t.Setenv("RPOT_TTL_CALCULATE", "43200s")
	cfg, err := config.New()
	require.NoError(t, err)
	require.Equal(t, 12*time.Hour, cfg.TTLCalculate)
}

// TestValidListenForms — валидные формы RPOT_LISTEN проходят.
func TestValidListenForms(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8080", "[::1]:8080", ":8080", "127.0.0.1:8081"} {
		t.Setenv("RPOT_LISTEN", listen)
		_, err := config.New()
		require.NoError(t, err, listen)
	}
}

// TestConfigValidation — кривые конфиги дают описательную ошибку на старте
// (fail-fast), а не тихую деградацию в рантайме.
func TestConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"zero calculate ttl", map[string]string{"RPOT_TTL_CALCULATE": "0"}},
		{"negative dictionary ttl", map[string]string{"RPOT_TTL_DICTIONARY": "-5s"}},
		{"zero postoffice ttl", map[string]string{"RPOT_TTL_POSTOFFICE": "0"}},
		{"negative swr window", map[string]string{"RPOT_SWR_WINDOW": "-1s"}},
		{"zero cache size limit", map[string]string{"RPOT_CACHE_SIZE_LIMIT": "0"}},
		{"zero max entry", map[string]string{"RPOT_MAX_ENTRY": "0"}},
		{"limit below max entry", map[string]string{
			"RPOT_CACHE_SIZE_LIMIT": "100", "RPOT_MAX_ENTRY": "1000"}},
		{"listen without port", map[string]string{"RPOT_LISTEN": "no_port"}},
		{"listen port zero", map[string]string{"RPOT_LISTEN": ":0"}},
		{"listen port out of range", map[string]string{"RPOT_LISTEN": ":99999"}},
		{"upstream not http(s) url", map[string]string{"RPOT_UPSTREAM_URL": "htp:/x"}},
		{"upstream without host", map[string]string{"RPOT_UPSTREAM_URL": "http://"}},
		{"upstream url with query", map[string]string{"RPOT_UPSTREAM_URL": "https://tariff.pochta.ru?x=1"}},
		{"upstream url with fragment", map[string]string{"RPOT_UPSTREAM_URL": "https://tariff.pochta.ru#frag"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			_, err := config.New()
			require.Error(t, err)
		})
	}
}

// TestValidUpstreamURLForms — base без query/fragment проходит, включая
// trailing slash (upstream-клиент его триммует).
func TestValidUpstreamURLForms(t *testing.T) {
	for _, base := range []string{"https://tariff.pochta.ru", "https://tariff.pochta.ru/", "http://127.0.0.1:9090/pochta/"} {
		t.Setenv("RPOT_UPSTREAM_URL", base)
		_, err := config.New()
		require.NoError(t, err, base)
	}
}
