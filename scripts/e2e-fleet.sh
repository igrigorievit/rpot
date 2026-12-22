#!/usr/bin/env bash
# Проверочный e2e флот-профиля:
# 1) аффинность: один и тот же запрос дважды через LB → MISS затем HIT,
#    мок-upstream насчитал ровно 1 вызов;
# 2) остановка одного инстанса → ответы продолжаются со 200;
# 3) офлайн-цепочка MISS → HIT → upstream убит → STALE 200 сквозь LB.
set -euo pipefail
cd "$(dirname "$0")/.."

MOCK_PORT=18090
LB_PORT=8080
QUERY="json&object=2000&weight=20&from=101000&to=190005"
BASE="http://127.0.0.1:${LB_PORT}"

cleanup() {
  docker compose -f docker-compose.fleet.yml down -v >/dev/null 2>&1 || true
  [[ -n "${MOCK_PID:-}" ]] && kill "$MOCK_PID" 2>/dev/null || true
}
trap cleanup EXIT

echo "== e2e fleet: build =="
docker build -q -t rpot:local .

echo "== e2e fleet: mock upstream on :${MOCK_PORT} =="
python3 scripts/mock_upstream.py "$MOCK_PORT" &
MOCK_PID=$!
sleep 1

echo "== e2e fleet: compose up =="
docker compose -f docker-compose.fleet.yml down -v >/dev/null 2>&1 || true
RPOT_UPSTREAM_URL="http://host.docker.internal:${MOCK_PORT}" \
RPOT_TTL_CALCULATE=2s RPOT_SWR_WINDOW=3600s RPOT_WARM_ON_START=0 \
  docker compose -f docker-compose.fleet.yml up -d >/dev/null

ready=""
for _ in $(seq 1 30); do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "${BASE}/v2/dictionary/category?json" || true)
  [[ "$code" == "200" ]] && { ready=1; break; }
  sleep 1
done
[[ -n "$ready" ]] || { echo "FAIL: fleet not ready"; exit 1; }

echo "== e2e fleet: affinity MISS → HIT =="
c0=$(curl -s --max-time 3 "http://127.0.0.1:${MOCK_PORT}/count" | grep -o '[0-9]\+')
h1=$(curl -s -D - -o /dev/null "${BASE}/v2/calculate/tariff?${QUERY}")
grep -qi '^X-Cache-Status: MISS' <<<"$h1" || { echo "FAIL: expected MISS"; grep -i x-cache <<<"$h1"; exit 1; }
c1=$(curl -s --max-time 3 "http://127.0.0.1:${MOCK_PORT}/count" | grep -o '[0-9]\+')
[[ "$c1" -eq "$((c0 + 1))" ]] || { echo "FAIL: MISS delta $c0 → $c1, expected +1"; exit 1; }
h2=$(curl -s -D - -o /dev/null "${BASE}/v2/calculate/tariff?${QUERY}")
grep -qi '^X-Cache-Status: HIT' <<<"$h2" || { echo "FAIL: expected HIT (affinity)"; grep -i x-cache <<<"$h2"; exit 1; }
c2=$(curl -s --max-time 3 "http://127.0.0.1:${MOCK_PORT}/count" | grep -o '[0-9]\+')
[[ "$c2" -eq "$c1" ]] || { echo "FAIL: HIT ходит в upstream ($c1 → $c2) — affinity broken"; exit 1; }

echo "== e2e fleet: OPTIONS preflight through LB (Fix R) =="
h_opt=$(curl -s -D - -o /dev/null -X OPTIONS "${BASE}/v2/calculate/tariff?${QUERY}")
grep -qi '^HTTP/.* 204' <<<"$h_opt" || { echo "FAIL: expected 204"; head -1 <<<"$h_opt"; exit 1; }
grep -qi '^Access-Control-Allow-Origin: \*' <<<"$h_opt" || { echo "FAIL: expected ACAO *"; exit 1; }
grep -qi '^Access-Control-Max-Age: 600' <<<"$h_opt" || { echo "FAIL: expected Max-Age 600"; exit 1; }

echo "== e2e fleet: stop one replica → 200 continues =="
docker compose -f docker-compose.fleet.yml stop rpot2 >/dev/null
code=$(curl -s -o /dev/null -w '%{http_code}' "${BASE}/v2/calculate/tariff?${QUERY}")
[[ "$code" == "200" ]] || { echo "FAIL: expected 200 after replica stop, got $code"; exit 1; }
docker compose -f docker-compose.fleet.yml start rpot2 >/dev/null

echo "== e2e fleet: offline STALE через LB =="
sleep 3
kill "$MOCK_PID"; wait "$MOCK_PID" 2>/dev/null || true; MOCK_PID=""
h3=$(curl -s -D - "${BASE}/v2/calculate/tariff?${QUERY}")
code3=$(head -1 <<<"$h3" | grep -o '[0-9]\{3\}')
grep -qi '^X-Cache-Status: STALE' <<<"$h3" || { echo "FAIL: expected STALE"; grep -i 'x-cache\|HTTP/' <<<"$h3"; exit 1; }
[[ "$code3" == "200" ]] || { echo "FAIL: expected 200, got $code3"; exit 1; }

echo "e2e fleet: PASS"
