#!/usr/bin/env bash
# Проверочный e2e базовой поставки (один контейнер):
# контейнер поднят → расчёт MISS → HIT → мок-upstream убит → STALE с 200.
set -euo pipefail
cd "$(dirname "$0")/.."

IMG=rpot:e2e
APP_PORT=18081
MOCK_PORT=18080
QUERY="json&object=2000&weight=20&from=101000&to=190005"
BASE="http://127.0.0.1:${APP_PORT}"

mock_count() { curl -s --max-time 3 "http://127.0.0.1:${MOCK_PORT}/count" | grep -o '[0-9]\+'; }

cleanup() {
  docker rm -f rpot-e2e-app >/dev/null 2>&1 || true
  [[ -n "${MOCK_PID:-}" ]] && kill "$MOCK_PID" 2>/dev/null || true
}
trap cleanup EXIT

echo "== e2e base: build =="
docker build -q -t "$IMG" .

echo "== e2e base: mock upstream on :${MOCK_PORT} =="
python3 scripts/mock_upstream.py "$MOCK_PORT" &
MOCK_PID=$!
sleep 1

echo "== e2e base: run container =="
docker rm -f rpot-e2e-app >/dev/null 2>&1 || true
docker run -d --name rpot-e2e-app \
  --add-host host.docker.internal:host-gateway \
  -e RPOT_UPSTREAM_URL="http://host.docker.internal:${MOCK_PORT}" \
  -e RPOT_TTL_CALCULATE=2s -e RPOT_SWR_WINDOW=3600s -e RPOT_WARM_ON_START=0 \
  -p "${APP_PORT}:8080" "$IMG" >/dev/null

ready=""
for _ in $(seq 1 30); do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "${BASE}/v2/dictionary/category?json" || true)
  [[ "$code" == "200" ]] && { ready=1; break; }
  sleep 1
done
[[ -n "$ready" ]] || { echo "FAIL: service not ready"; exit 1; }

echo "== e2e base: MISS =="
c0=$(mock_count)
h1=$(curl -s -D - -o /dev/null "${BASE}/v2/calculate/tariff?${QUERY}")
grep -qi '^X-Cache-Status: MISS' <<<"$h1" || { echo "FAIL: expected MISS"; grep -i x-cache <<<"$h1"; exit 1; }
c1=$(mock_count)
[[ "$c1" -eq "$((c0 + 1))" ]] || { echo "FAIL: mock delta after MISS: $c0 → $c1"; exit 1; }

echo "== e2e base: HIT =="
h2=$(curl -s -D - -o /dev/null "${BASE}/v2/calculate/tariff?${QUERY}")
grep -qi '^X-Cache-Status: HIT' <<<"$h2" || { echo "FAIL: expected HIT"; grep -i x-cache <<<"$h2"; exit 1; }
c2=$(mock_count)
[[ "$c2" -eq "$c1" ]] || { echo "FAIL: HIT ходит в upstream ($c1 → $c2)"; exit 1; }

echo "== e2e base: OPTIONS preflight (Fix R) =="
h_opt=$(curl -s -D - -o /dev/null -X OPTIONS "${BASE}/v2/calculate/tariff?${QUERY}")
grep -qi '^HTTP/.* 204' <<<"$h_opt" || { echo "FAIL: expected 204"; head -1 <<<"$h_opt"; exit 1; }
grep -qi '^Access-Control-Allow-Origin: \*' <<<"$h_opt" || { echo "FAIL: expected ACAO *"; exit 1; }
grep -qi '^Access-Control-Allow-Methods: GET, HEAD, OPTIONS' <<<"$h_opt" || { echo "FAIL: expected ACAM"; exit 1; }
grep -qi '^Access-Control-Allow-Headers: \*' <<<"$h_opt" || { echo "FAIL: expected ACAH"; exit 1; }
grep -qi '^Access-Control-Max-Age: 600' <<<"$h_opt" || { echo "FAIL: expected Max-Age 600"; exit 1; }
c3=$(mock_count)
[[ "$c3" -eq "$c2" ]] || { echo "FAIL: preflight ходит в upstream ($c2 → $c3)"; exit 1; }

echo "== e2e base: HEAD passthrough (Fix O) =="
# Мок (BaseHTTPRequestHandler) не реализует do_HEAD → 501 Unsupported method
# от мока; passthrough статуса доказывает, что HEAD доходит до upstream
# (наш 404 не отдаётся).
code_head=$(curl -s -o /dev/null -w '%{http_code}' -I "${BASE}/v2/calculate/tariff?${QUERY}")
[[ "$code_head" == "501" ]] || { echo "FAIL: expected 501 passthrough, got $code_head"; exit 1; }

echo "== e2e base: STALE после убийства upstream =="
sleep 3  # ttl 2s: запись устаревает, но остаётся в окне SWR (3600s)
kill "$MOCK_PID"; wait "$MOCK_PID" 2>/dev/null || true; MOCK_PID=""
h3=$(curl -s -D - "${BASE}/v2/calculate/tariff?${QUERY}")
code3=$(head -1 <<<"$h3" | grep -o '[0-9]\{3\}')
grep -qi '^X-Cache-Status: STALE' <<<"$h3" || { echo "FAIL: expected STALE"; grep -i 'x-cache\|HTTP/' <<<"$h3"; exit 1; }
grep -qi '^Warning: 110' <<<"$h3" || { echo "FAIL: expected Warning 110"; exit 1; }
[[ "$code3" == "200" ]] || { echo "FAIL: expected 200, got $code3"; exit 1; }

echo "e2e base: PASS"
