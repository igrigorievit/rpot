# Поверхность API

## Прокси: `GET|HEAD|OPTIONS /v2/*`

Полное зеркало v2 API tariff.pochta.ru. GET пересылается в upstream
байт-в-байт (оригинальный query, bare-параметры `?json` сохраняются) и
участвует в кэш-политике; ответ — status/content-type/тело upstream без
трансформаций, плюс метки:

- `HEAD` — passthrough в upstream **без записи в кэш** (no-store): ответ
  никогда не отравляет GET-записи того же ключа.
- `OPTIONS` — синтез CORS-preflight 204 (`Access-Control-Allow-Origin: *`,
  `Access-Control-Allow-Methods: GET, HEAD, OPTIONS`,
  `Access-Control-Allow-Headers: *`, `Access-Control-Max-Age: 600`) без
  похода в upstream — upstream сам не отдаёт CORS-заголовков на OPTIONS.
- 429 rate-limiter'а — **не кэшируется** (strict pass-through с `Retry-After`):
  закэшированный 429 продлевал бы отказ всем клиентам ключа.
- `Location` (3xx) и `Retry-After` сохраняются в кэш-записи и восстанавливаются
  на HIT.

| Заголовок | Значения |
|---|---|
| `X-Cache-Status` | `MISS` — ответ upstream; `HIT` — свежий кэш; `STALE` — устаревший кэш (окно SWR, отказ upstream, date-fallback); `UPDATING` — stale, ревалидация уже идёт. Кроме синтезированного OPTIONS-preflight (нет кэш-семантики) |
| `Age` | возраст записи, сек. Кроме синтезированного OPTIONS-preflight |
| `Warning` | `110 - "Response is stale"` при отдаче устаревшего |
| `Location` / `Retry-After` | из upstream при наличии (3xx / 429), pass-through и хранятся в записи |
| `Content-Encoding` | gzip — только для клиента (gziphandler); upstream опрашивается с `Accept-Encoding: identity` |
| `Access-Control-Allow-Origin` | `*` от upstream, pass-through и хранится в записи |

`Set-Cookie` upstream снимается и не хранится. Не-`/v2/*`, прочие методы и
запросы без кэш-возможности при отказе upstream → 404/502 JSON.
Ошибка прокси — JSON в формате upstream: `{"errors":[{"msg":"…","type":0}]}`.

Примеры:

```bash
curl 'http://127.0.0.1:8080/v2/calculate/tariff?json&object=2000&weight=20&from=101000&to=190005'
curl 'http://127.0.0.1:8080/v2/calculate/tariff/delivery?json&object=2000&weight=20&from=101000&to=190005'
curl 'http://127.0.0.1:8080/v2/dictionary/category?json'
curl 'http://127.0.0.1:8080/v2/dictionary/postoffice/101000?json'
```

Параметры расчётов и справочников — официальная документация API
(«Описание API Сервиса расчета тарифов и контрольных сроков», v2);
совместимость обеспечивается самим pass-through.

Не поддерживается: legacy `/tariff/v1/*` не проксируется; `/v2/status` требует токен
upstream (закрытая часть официального Тарификатора) и не поддерживается.

## Админка: `/admin/*` (GET/POST, только loopback)

Доступ: client-адрес `127.0.0.1` — изнутри контейнера
(`docker exec <контейнер> /rpot healthcheck`, `docker exec … wget/curl` через
loopback) либо через собственный healthcheck. Снаружи — 403 (gateway-IP
docker-bridge отсекается). Во флоте операции **per-инстансные**: действуют на
инстансе-получателе; повторять на каждом инстансе.

| Метод и путь | Действие |
|---|---|
| `GET /admin/health` | статус сервиса; `?live=1` — живая проверка upstream |
| `GET /admin/stats` | счётчики `hits/misses/stale_served/updating/coalesced/fallback/upstream_errors`, `cache: used_bytes/limit_bytes/entries`, `upstream_version`, `warm` |
| `POST /admin/purge?class=` | удаление записей: `calculate|dictionary|postoffice|all` (по умолчанию all) |
| `POST /admin/warm` | запуск прохода прогрева; во время идущего — `202 {"status":"running", …}`, второй проход не создаётся |

HEALTHCHECK контейнера — `/rpot healthcheck` (сабкоманда бинарника):
0 при 200 от `127.0.0.1:<порт>/admin/health`, иначе 1.
