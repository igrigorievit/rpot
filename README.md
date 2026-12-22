# rp-offline-tarifficator

Офлайн-тарификатор Почты России: прозрачный кэширующий реверс-прокси перед
живым API [tariff.pochta.ru](https://tariff.pochta.ru/) (v2). На каждый запрос
отвечает тем же, что ответило бы живое API; при недоступности upstream —
продолжает отвечать из накопленного кэша (офлайн-режим).

## Быстрый старт

```bash
docker compose up -d --build
# расчёт тарифа через прокси
curl 'http://127.0.0.1:8080/v2/calculate/tariff?json&object=2000&weight=20&from=101000&to=190005'
# справочник стран
curl 'http://127.0.0.1:8080/v2/dictionary/country?json'
```

Ответ — байтово ответ upstream плюс метки свежести:
`X-Cache-Status: MISS|HIT|STALE|UPDATING`, `Age`, `Warning: 110` при отдаче
устаревшего. `Set-Cookie` upstream снимается.

## Как это работает

- **С момента запуска** отдаёт всё, что умеет API: miss = строгий pass-through,
  ответ остаётся в кэше (без предварительного сбора).
- **Уровень достоверности** = TTL по классам запросов (ENV):
  `calculate` 12 ч, `dictionary` 24 ч, `postoffice` 30 суток по умолчанию.
- **Офлайн**: отказ upstream → устаревший кэш любого возраста
  (`X-Cache: STALE` + `Warning: 110`); после московской полуночи —
  date-fallback на записи предыдущих дней (D−1…D−7).
- **Свежесть**: SWR-окно 5 мин — устаревший ответ отдаётся мгновенно,
  ревалидация идёт в фоне; коалесинг одинаковых запросов (singleflight).
- **Прогрев справочников** — фоновый при старте (не блокирует готовность):
  category → object/{id} + service/country/postsend; postoffice наполняется
  лениво (перечисления ОПС в API нет).

Устройство: [docs/architecture.md](docs/architecture.md) ·
поверхность и админка: [docs/api.md](docs/api.md) ·
все ручки: [docs/config.md](docs/config.md).

## Флот (десятки инстансов)

Базовая поставка — один инстанс. Флот с
hash-affinity — готовый профиль той же поставки, без изменения кода и ENV:

```bash
docker compose -f docker-compose.fleet.yml up -d
```

`nginx` LB c `hash $request_uri consistent` + 2 реплики: каждый ключ живёт
ровно в одном инстансе (hit-rate флота = одиночному инстансу, офлайн-свойство
сохраняется по ключу). Админ-операции во флоте — per-инстансные.

## Проверка

```bash
make test        # юнит-тесты с -race
make lint        # golangci-lint (включая gosec) — 0 issues
make tidy        # go mod tidy + детект дрейфа
make vulncheck   # сканер уязвимостей (govulncheck)
make cover       # отчёт покрытия
make e2e         # base: MISS → HIT → мок убит → STALE 200 (docker)
make e2e-fleet   # fleet: аффинность, остановка реплики, офлайн сквозь LB
make contract    # контракт против живого API (нужна сеть; skip при недоступности)
```

CI (GitHub Actions) гоняет build, race-тесты, tidy-drift, линт и govulncheck;
Dependabot еженедельно обновляет gomod/docker/actions.

## Безопасность

Сообщение об уязвимостях — только через [политику безопасности](SECURITY.md)
(частные отчёты GitHub; не публикуйте уязвимости в issue/PR).

## Границы поддержки

Проксируется только `/v2/*`; не поддерживается: legacy `/tariff/v1/*`,
Prometheus-метрики, Redis/внешний кэш, авто-purge по версии upstream.
