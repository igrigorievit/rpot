# CLAUDE.md — карта кода и правила работы

rp-offline-tarifficator — прозрачный кэширующий реверс-прокси (Go) перед
живым API tariff.pochta.ru v2: офлайн-ответы из накопленного кэша, TTL =
уровень достоверности, SWR, stale-if-error, date-fallback, singleflight.
Архитектура и устройство: docs/architecture.md.

## Команды

```bash
make build      # go build ./...
make test       # go test -race -count=1 ./... (моки upstream — без сети)
make lint       # golangci-lint run (включая gosec; 0 issues — требование)
make fmt        # gofmt -w cmd internal
make tidy       # go mod tidy + go mod tidy -diff
make vulncheck  # govulncheck ./...
make cover      # покрытие: coverage.out + итог go tool cover
make e2e        # scripts/e2e.sh — проверка базовой поставки (docker)
make e2e-fleet  # scripts/e2e-fleet.sh — проверка флот-профиля (docker compose)
```

Прямые команды (если make недоступен): `go build ./...`; `go test -count=1 ./...`;
`make contract` (= `go test -tags=live -count=1 ./contract/`; контракт против
живого API, нужна сеть, skip при недоступности); `golangci-lint run`; `scripts/e2e.sh`.
CI (GitHub Actions, push/PR): build, race-тесты, tidy-drift, линт, govulncheck;
Dependabot: gomod/docker/actions, weekly.

Go: `$HOME/.local/go/bin` (go 1.27), golangci-lint: `$HOME/.local/bin`,
govulncheck: `$HOME/go/bin`.

## Карта кода

| Файл | Что это |
|---|---|
| `cmd/rpot/main.go` | serve (wiring, graceful SIGTERM) + healthcheck (HEALTHCHECK для distroless) |
| `internal/config` | ENV-ручки (caarlos0/env), TTLFor по классу; DataDir = /data |
| `internal/canonical` | классы путей, кэш-ключ sha256(путь?query[|date=МСК-сегодня]), KeyMinus/FallbackKeys, Clock-инъекция |
| `internal/upstream` | http.Client: таймауты, 1 ретрай на connect-error, `Accept-Encoding: identity` |
| `internal/cache` | bbolt: entries/storedat/meta корзины, TTL-запись, cull по stored_at, purge по классу, ErrTooLarge, счётчики |
| `internal/proxy` | политика: MISS/HIT/STALE/UPDATING, SWR-фон, ревалидация по месту, date-fallback D−1…D−7 (резолвнутая дата only), singleflight, 502 JSON |
| `internal/warm` | BFS-прогрев справочников self-GET через собственный прокси (fresh-skip бесплатно), warm-lock, Run/Start |
| `internal/admin` | /admin/{health,stats,purge,warm}, loopback-guard |
| `internal/mockupstream`, `internal/testenv` | тестовые мок upstream и сборка стека (FakeClock) |
| `contract/` | live parity (18 запросов) + live-гейты методов и edge-базлайна (preflight-синтез Fix O, HEAD-parity, 10 edge-кейсов); билд-тег live; волатильные now/place исключаются из сравнения |
| `scripts/e2e.sh`, `scripts/e2e-fleet.sh` | docker-проверка (мок: scripts/mock_upstream.py, счётчик /count сам не учитывается) |
| `docs/` | architecture.md (устройство сервиса), config.md (ENV), api.md (поверхность + админка) |

## Инварианты (не ломать)

- Прокси — байтовый pass-through: тело не трансформируется; Set-Cookie
  снимается; метки свежести только добавляются.
- 5xx upstream никогда не кэшируется; 2xx/4xx кэшируются.
- date-fallback только для запросов с резолвнутой датой; явный `date` —
  честный 502, подмена даты запрещена.
- Кэш-ключ включает московскую дату «сегодня» только при отсутствии явного
  `date` в query; forward в upstream — оригинальный URL без изменений.
- Одни слушатель, один процесс на контейнер; /admin/* — loopback-only.
- Oversized-тела (> RPOT_MAX_ENTRY) не кэшируются; 5xx не кэшируются.
- ENV-имена фиксированы docs/config.md; новые ручки — сначала в docs/config.md.

## Конвенции

- Коммиты — Conventional Commits (`feat:`, `fix:`, `chore:`, `build:`,
  `test:`, `docs:`), тела по-русски, в императиве.
- Комментарии в коде — декларативные «что есть что», без истории и
  без истории и process-нарратива (устройство — в docs/architecture.md).
- Новые тесты — testify require; моки — через internal/mockupstream/
  testenv, не через живую сеть.
- Логирование — slog JSON; ошибки сохранения кэша не мешают ответу клиенту.
