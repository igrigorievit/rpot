# Архитектура

## Сервис

Прозрачный кэширующий реверс-прокси (семантика RFC 7234 + RFC 5861: TTL,
stale-while-revalidate, stale-if-error) перед живым API tariff.pochta.ru v2.
Один процесс Go, кэш bbolt на named volume, Docker-поставка.

Сервис отдаёт ответы upstream как есть (байтово, минус `Set-Cookie`, плюс
метки свежести) и продолжает отвечать из накопленного кэша, когда upstream
недоступен. Поддерживаемые методы: `GET` (кэш-политика), `HEAD`
(passthrough без записи в кэш), `OPTIONS` (синтез CORS-preflight 204).
Ответы 429 не кэшируются; `Location` и `Retry-After` upstream сохраняются
в записях и восстанавливаются при отдаче.

## Обработка запроса

```
метод + path + query
  ├─ OPTIONS /v2/* → синтез 204 + ACAO */ACAM GET,HEAD,OPTIONS / ACAH * /
  │                  Max-Age: 600 (без похода в upstream)
  ├─ HEAD    /v2/* → singleflight → upstream (HEAD);
  │                  strict pass-through, без записи в кэш
  ├─ GET     /v2/* → кэш-ключ → запись?
  │            ├─ нет → upstream → 2xx/3xx/4xx (кроме 429): сохранить;
  │            │        429/5xx/сеть: date-fallback D−1..D−7 →
  │            │        STALE + Warning 110 или 502
  │            ├─ возраст ≤ TTL → HIT
  │            ├─ TTL < возраст ≤ TTL+SWR → STALE/UPDATING +
  │            │        фоновая ревалидация (singleflight)
  │            └─ дальше → ревалидация по месту; отказ upstream →
  │                     STALE любого возраста (или 502 при
  │                     RPOT_STALE_ON_ERROR=0)
  └─ прочие методы → 404 JSON
```

Служебные метки каждого кэш-ответа: `X-Cache-Status` (MISS/HIT/STALE/
UPDATING), `Age`, `Warning: 110` при отдаче устаревшего.

## Кэш-ключ

```
ключ = sha256(путь + '?' + RawQuery + '|date=' + Д)
Д   = сегодня в Europe/Moscow; добавляется, если в запросе нет параметра
      date= с непустым значением (пустой date= upstream резолвит как «сегодня»)
```

Полный день в ключе закрывает суточный разрыв: после московской полуночи
ключи обновляются, вчерашние записи остаются доступны date-fallback'у
(перебор D−1..D−7 при miss и отказе upstream; для явного `date` fallback
не выполняется).

## Политика свежести

| Класс | ENV | Дефолт TTL |
|---|---|---|
| calculate | `RPOT_TTL_CALCULATE` | 12h |
| dictionary | `RPOT_TTL_DICTIONARY` | 24h |
| postoffice | `RPOT_TTL_POSTOFFICE` | 720h (30 сут) |

- возраст ≤ TTL — HIT без upstream;
- TTL < возраст ≤ TTL+SWR (5 мин, `RPOT_SWR_WINDOW`) — STALE/UPDATING
  немедленно + фоновая ревалидация (singleflight);
- дальше — ревалидация по месту; при отказе upstream и
  `RPOT_STALE_ON_ERROR=1` — STALE любого возраста, иначе 502;
- коалесинг: одновременные дубликаты ключа → один upstream-вызов
  (detached-контекст 60s — отмена клиента не рвёт общий fetch);
- кэшируются статусы 2xx/3xx/4xx кроме 429 (rate-limit недетерминирован
  во времени); 5xx — не кэшируются.

Единственный механизм устаревания — TTL (фиксируется в записи при
сохранении); `version` upstream наблюдается в stats.

## Хранилище

bbolt-файл `/data/cache.bbolt` на named volume. Корзины: `entries`
(ключ → JSON entry), `storedat` (индекс cull'а по времени сохранения),
`meta` (счётчики, used, count, версия upstream). При превышении
`RPOT_CACHE_SIZE_LIMIT` (2 ГиБ) вытесняются старейшие по времени
сохранения записи; записи крупнее `RPOT_MAX_ENTRY` (10 МиБ) не
сохраняются. Порядок размеров ответов upstream: письмо ~1,7 КБ, посылка
1,8–2,6 КБ, country ~273 КБ, object ~48 КБ, postoffice ~0,8 КБ.

## Прогрев

При старте (если `RPOT_WARM_ON_START=1`) и по `POST /admin/warm` — BFS-обход
справочников self-GET через собственный прокси: category → category/{id}
(вложенные, visited-guard против циклов) → object/{id} + service, country,
postsend. Fresh-записи пропускаются; postoffice не греется (перечисления
ОПС в API нет) и наполняется лениво. Автостарт не блокирует готовность.

## Методы

| Метод | Поведение |
|---|---|
| `GET` | кэш-политика (см. выше) |
| `HEAD` | passthrough в upstream без записи в кэш |
| `OPTIONS` | синтез 204 + ACAO `*` / ACAM `GET, HEAD, OPTIONS` / ACAH `*` / Max-Age `600` |

## Флот

Базовая поставка — один инстанс (`docker-compose.yml`). Флот — профиль
`docker-compose.fleet.yml`: nginx LB с `hash $request_uri consistent`
(ketama) + 2 реплики, у каждой свой кэш-файл. Ключ живёт ровно в одном
инстансе — hit-rate флота равен одиночному инстансу. Админ-операции
per-инстансные (повторять на каждом). Переход — `docker compose -f
docker-compose.fleet.yml up` без изменения кода и ENV.

## Конфигурация

Все ручки — ENV с дефолтами: см. docs/config.md. Формат длительностей —
только Go duration (`300s`, `5m`, `12h`).

## Код

- `cmd/rpot` — serve (сборка, graceful shutdown) + healthcheck (HEALTHCHECK
  для distroless, где нет shell/curl/python);
- `internal/config` — ENV-ручки (12-factor) и валидация;
- `internal/canonical` — классы путей, кэш-ключ, Moscow-дата, Clock;
- `internal/upstream` — клиент: пул, таймауты, 1 ретрай на connect-error,
  Accept-Encoding: identity, без следования 3xx;
- `internal/cache` — bbolt: entry, TTL, cull по stored_at, purge, счётчики;
- `internal/proxy` — политика свежести, date-fallback, singleflight;
- `internal/warm` — BFS-прогрев справочников, warm-lock;
- `internal/admin` — /admin/* (loopback-only);
- `contract/` — live parity контракт-набор (билд-тег live).

Тесты: unit + httptest-моки (internal/mockupstream, internal/testenv),
контракт против живого API, edge-query фаззинг. Проверка: scripts/e2e.sh,
scripts/e2e-fleet.sh, make contract.

## Ограничения

Не поддерживается: legacy `/tariff/v1/*` (проксируется только `/v2/*`),
Prometheus-метрики, внешний кэш (Redis), авто-purge по версии upstream,
preflight `Access-Control-Allow-Credentials`.
