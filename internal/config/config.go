// Package config — параметры сервиса из переменных окружения (12-factor).
// ENV-имена и дефолты зафиксированы в docs/config.md.
package config

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

// DataDir — каталог состояния сервиса внутри контейнера (named volume).
const DataDir = "/data"

// Config — все ручки сервиса.
type Config struct {
	UpstreamURL    string        `env:"RPOT_UPSTREAM_URL" envDefault:"https://tariff.pochta.ru"`
	Listen         string        `env:"RPOT_LISTEN" envDefault:"0.0.0.0:8080"`
	TTLCalculate   time.Duration `env:"RPOT_TTL_CALCULATE" envDefault:"12h"`
	TTLDictionary  time.Duration `env:"RPOT_TTL_DICTIONARY" envDefault:"24h"`
	TTLPostOffice  time.Duration `env:"RPOT_TTL_POSTOFFICE" envDefault:"720h"`
	SWRWindow      time.Duration `env:"RPOT_SWR_WINDOW" envDefault:"5m"`
	StaleOnError   bool          `env:"RPOT_STALE_ON_ERROR" envDefault:"true"`
	WarmOnStart    bool          `env:"RPOT_WARM_ON_START" envDefault:"true"`
	CacheSizeLimit int64         `env:"RPOT_CACHE_SIZE_LIMIT" envDefault:"2147483648"`
	MaxEntry       int64         `env:"RPOT_MAX_ENTRY" envDefault:"10485760"`
}

// New — парсинг ENV с дефолтами и fail-fast валидацией: кривой конфиг
// убивает сервис на старте с понятной ошибкой, а не приводит к тихой
// деградации в рантайме.
func New() (Config, error) {
	cfg, err := env.ParseAs[Config]()
	if err != nil {
		return cfg, err
	}
	if err := validate(&cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// validate — правила корректного конфига.
func validate(cfg *Config) error {
	if cfg.TTLCalculate <= 0 {
		return fmt.Errorf("RPOT_TTL_CALCULATE must be > 0, got %s", cfg.TTLCalculate)
	}
	if cfg.TTLDictionary <= 0 {
		return fmt.Errorf("RPOT_TTL_DICTIONARY must be > 0, got %s", cfg.TTLDictionary)
	}
	if cfg.TTLPostOffice <= 0 {
		return fmt.Errorf("RPOT_TTL_POSTOFFICE must be > 0, got %s", cfg.TTLPostOffice)
	}
	if cfg.SWRWindow < 0 {
		return fmt.Errorf("RPOT_SWR_WINDOW must be >= 0, got %s", cfg.SWRWindow)
	}
	if cfg.CacheSizeLimit <= 0 {
		return fmt.Errorf("RPOT_CACHE_SIZE_LIMIT must be > 0, got %d", cfg.CacheSizeLimit)
	}
	if cfg.MaxEntry <= 0 {
		return fmt.Errorf("RPOT_MAX_ENTRY must be > 0, got %d", cfg.MaxEntry)
	}
	if cfg.CacheSizeLimit < cfg.MaxEntry {
		return fmt.Errorf("RPOT_CACHE_SIZE_LIMIT (%d) must be >= RPOT_MAX_ENTRY (%d): entries larger than MaxEntry would never be cached",
			cfg.CacheSizeLimit, cfg.MaxEntry)
	}
	if _, portStr, err := net.SplitHostPort(cfg.Listen); err != nil {
		return fmt.Errorf("RPOT_LISTEN must be host:port, got %q: %w", cfg.Listen, err)
	} else {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("RPOT_LISTEN port must be 1..65535, got %q", portStr)
		}
	}
	u, err := url.Parse(cfg.UpstreamURL)
	if err != nil {
		return fmt.Errorf("RPOT_UPSTREAM_URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("RPOT_UPSTREAM_URL must be an http(s) URL with host, got %q", cfg.UpstreamURL)
	}
	// Клиент собирает URL конкатенацией base+path: query/fragment в base
	// «съедает» путь целиком (эмпирически: upstream отвечает 200 с телом
	// корня на каждый API-запрос). Отвергаем на старте.
	if strings.ContainsAny(cfg.UpstreamURL, "?#") {
		return fmt.Errorf("RPOT_UPSTREAM_URL must be a base URL without query or fragment (scheme://host[/prefix]), got %q", cfg.UpstreamURL)
	}
	return nil
}

// TTLFor — TTL по классу запроса.
func (c Config) TTLFor(class string) time.Duration {
	switch class {
	case "calculate":
		return c.TTLCalculate
	case "postoffice":
		return c.TTLPostOffice
	default:
		return c.TTLDictionary
	}
}
