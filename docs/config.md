# Конфигурация

Только ENV (12-factor). Все ручки имеют дефолты — минимальный запуск не
требует конфигурации. Пример: `.env.example`.

| ENV | Дефолт | Смысл |
|---|---|---|
| `RPOT_UPSTREAM_URL` | `https://tariff.pochta.ru` | базовый URL upstream API |
| `RPOT_LISTEN` | `0.0.0.0:8080` | адрес слушателя (единственный; /admin/* — только loopback) |
| `RPOT_TTL_CALCULATE` | `43200` (12 ч) | TTL расчётов `/v2/calculate/*` — «уровень достоверности» |
| `RPOT_TTL_DICTIONARY` | `86400` (24 ч) | TTL справочников category/object/service/country/postsend |
| `RPOT_TTL_POSTOFFICE` | `2592000` (30 сут) | TTL `/v2/dictionary/postoffice/*` |
| `RPOT_SWR_WINDOW` | `300` | окно stale-while-revalidate, сек: stale отдаётся сразу + фоновая ревалидация |
| `RPOT_STALE_ON_ERROR` | `1` | отдача устаревшего кэша при отказе upstream (офлайн-режим); `0` — 502 |
| `RPOT_WARM_ON_START` | `1` | автопрогрев справочников при старте (фон, готовность не блокирует) |
| `RPOT_CACHE_SIZE_LIMIT` | `2147483648` (2 ГиБ) | предел размера кэша; переполнение → cull старейших по сохранению |
| `RPOT_MAX_ENTRY` | `10485760` (10 МиБ) | тела крупнее не кэшируются (strict pass-through) |

Формат длительностей — только Go duration (`300s`, `5m`, `12h`); голое число
без единицы (например `43200`) — ошибка парсинга на старте.

Не-ENV константы: каталог состояния `/data` (named volume в compose);
глубина date-fallback — 7 дней; окно background-ревалидации upstream-вызова —
60 с; ретрей upstream на connect-error — 1.

## Классы запросов

| Класс | Пути | TTL по умолчанию |
|---|---|---|
| `calculate` | `/v2/calculate/*` | 12 ч |
| `dictionary` | `/v2/dictionary/{category,category/{id},object/{id},service,country,country/{id},postsend}` | 24 ч |
| `postoffice` | `/v2/dictionary/postoffice/*` | 30 сут |

Неизвестные пути `/v2/*` проксируются со словарным TTL.

## Docker-поставка

- `docker-compose.yml` — базовая: один инстанс, volume `rp-data:/data`.
- `docker-compose.fleet.yml` — флот: nginx LB (`hash $request_uri consistent`)
  + 2 реплики с личными volume'ами; переменные для подмены в e2e/стендах:
  `RPOT_UPSTREAM_URL`, `RPOT_TTL_CALCULATE`, `RPOT_SWR_WINDOW`,
  `RPOT_WARM_ON_START`.

Кэш переживает рестарт контейнера (bbolt-файл на volume).
