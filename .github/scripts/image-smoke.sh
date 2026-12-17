#!/usr/bin/env bash
# Smoke test of a freshly built image, run on pull requests:
#   1. standalone: starts, /up answers, Docker reports "healthy", the first-run page and code exist,
#      the drawings of the login page are served without a login as image/svg+xml
#   2. PK95 Core mode: /core/health, /core/manifest with the service token (and 401 without)
#   2b. demo mode: the login page shows the demo account, the sample data is there after login,
#       changing something is refused, and nothing was written to the data volume
#   3. upgrade: the last release on a volume, then this image on the same volume
# Usage: image-smoke.sh <image> <expected version> [<previous image>]
set -euo pipefail

image="$1"
version="$2"
previous="${3:-}"
token="$(openssl rand -hex 24)"
containers=()

cleanup() {
  status=$?
  if [[ $status -ne 0 ]]; then
    for c in "${containers[@]}"; do
      echo "::group::docker logs $c" >&2
      docker logs --tail 100 "$c" >&2 || true
      echo "::endgroup::" >&2
    done
  fi
  for c in "${containers[@]}"; do docker rm -f "$c" >/dev/null 2>&1 || true; done
  docker volume rm -f pk95proxapps-smoke >/dev/null 2>&1 || true
}
trap cleanup EXIT

start() { # name port image [docker run args…]
  local name="$1" port="$2" img="$3"
  shift 3
  containers+=("$name")
  docker run -d --name "$name" -p "127.0.0.1:${port}:8080" "$@" "$img" >/dev/null
}

wait_for() { # url
  for _ in $(seq 1 60); do
    curl -sf -o /dev/null --max-time 3 "$1" && return 0
    sleep 2
  done
  echo "Keine Antwort von $1" >&2
  return 1
}

echo "==> Eigenständig"
start smoke-standalone 18081 "$image" -e APP_URL=http://127.0.0.1:18081
wait_for http://127.0.0.1:18081/up
page="$(curl -sfL http://127.0.0.1:18081/)"
grep -q "PK95 ProxApps" <<<"$page" || { echo "Startseite ohne Titel" >&2; exit 1; }
# no "| grep -q" in this script: it closes the pipe early, which pipefail then reports as a failure
logs="$(docker logs smoke-standalone 2>&1)"
grep -q '==> Einrichtungscode: ' <<<"$logs" || { echo "Kein Einrichtungscode im Log" >&2; exit 1; }
for plan in proxapps proxapps-dark; do
  type="$(curl -sf -o /dev/null -w '%{http_code} %{content_type}' "http://127.0.0.1:18081/ui/plans/$plan.svg" || true)"
  [[ "$type" == "200 image/svg+xml"* ]] || { echo "Grafik $plan.svg: $type" >&2; exit 1; }
done
for _ in $(seq 1 30); do
  health="$(docker inspect --format '{{.State.Health.Status}}' smoke-standalone)"
  [[ "$health" == healthy ]] && break
  sleep 5
done
[[ "$health" == healthy ]] || { echo "Docker-Healthcheck: $health" >&2; exit 1; }

echo "==> Unter PK95 Core"
start smoke-core 18082 "$image" -e PK95_CORE_MODE=1 -e PK95_CORE_URL=http://127.0.0.1:9 -e PK95_CORE_TOKEN="$token"
wait_for http://127.0.0.1:18082/core/health
curl -sf http://127.0.0.1:18082/core/health | jq -e '.ok == true' >/dev/null
curl -sf -H "Authorization: Bearer $token" http://127.0.0.1:18082/core/manifest \
  | jq -e --arg v "$version" '.id == "proxapps" and .version == $v' >/dev/null
code="$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18082/core/manifest)"
[[ "$code" == 401 ]] || { echo "Manifest ohne Token: HTTP $code" >&2; exit 1; }

echo "==> Demo"
start smoke-demo 18084 "$image" -e PK95_DEMO=1 -e APP_URL=http://127.0.0.1:18084
wait_for http://127.0.0.1:18084/up
jar="$(mktemp)"
login="$(curl -sf -c "$jar" http://127.0.0.1:18084/login)"
grep -q "pk95-demo-2026" <<<"$login" || { echo "Anmeldeseite ohne Demo-Zugang" >&2; exit 1; }
csrf="$(grep -o 'name="_token" value="[^"]*"' <<<"$login" | sed -n '1{s/.*value="//; s/"$//; p;}')"
curl -sf -b "$jar" -c "$jar" -o /dev/null --data-urlencode "_token=$csrf" -d username=demo -d password=pk95-demo-2026 \
  http://127.0.0.1:18084/login
page="$(curl -sf -b "$jar" http://127.0.0.1:18084/deployments)"
grep -q "192.168.10.51" <<<"$page" || { echo "Demo ohne Beispieldaten" >&2; exit 1; }
csrf="$(curl -sf -b "$jar" -c "$jar" http://127.0.0.1:18084/profile | grep -o 'name="_token" value="[^"]*"' | sed -n '1{s/.*value="//; s/"$//; p;}')"
[[ -n "$csrf" ]] || { echo "Profilseite ohne Token" >&2; exit 1; }
code="$(curl -s -b "$jar" -o /dev/null -w '%{http_code}' -H 'Accept: application/json' --data-urlencode "_token=$csrf" \
  -d password=changed-in-demo http://127.0.0.1:18084/profile)"
[[ "$code" == 403 ]] || { echo "Änderung in der Demo: HTTP $code statt 403" >&2; exit 1; }
rm -f "$jar"
if docker exec smoke-demo sh -c 'ls /app/storage/database.sqlite /app/storage/app/private/app.key /app/storage/app/private/setup.token 2>/dev/null | grep -q .'; then
  echo "Demo hat ins Volume geschrieben" >&2; exit 1
fi

if [[ -n "$previous" ]]; then
  echo "==> Update von $previous"
  docker volume create pk95proxapps-smoke >/dev/null
  docker pull -q "$previous" >/dev/null
  start smoke-previous 18083 "$previous" -v pk95proxapps-smoke:/app/storage -e APP_URL=http://127.0.0.1:18083
  wait_for http://127.0.0.1:18083/up
  key_before="$(docker exec smoke-previous cat /app/storage/app/private/app.key)"
  docker rm -f smoke-previous >/dev/null
  start smoke-upgraded 18083 "$image" -v pk95proxapps-smoke:/app/storage -e APP_URL=http://127.0.0.1:18083
  wait_for http://127.0.0.1:18083/up
  key_after="$(docker exec smoke-upgraded cat /app/storage/app/private/app.key)"
  [[ "$key_before" == "$key_after" ]] || { echo "Anwendungsschlüssel nach dem Update anders" >&2; exit 1; }
  migrations="$(docker exec -u www-data smoke-upgraded php artisan migrate:status --no-interaction)"
if grep -q Pending <<<"$migrations"; then echo "Offene Migrationen nach dem Update" >&2; exit 1; fi
fi

echo "==> Image in Ordnung"
