#!/usr/bin/env bash
# Smoke test of a freshly built image, run on pull requests:
#   1. standalone: starts, /up answers, Docker reports "healthy", the first-run page and code exist,
#      the drawings of the login page are served without a login as image/svg+xml
#   2. PK95 Core mode: /core/health, /core/manifest with the service token (and 401 without)
#   2b. demo mode: the login page shows the demo account, the sample data is there after login,
#       changing something is refused, and nothing was written to the data volume
#   3. upgrade and way back: the last release on a volume, this image on the same volume, then the last
#      release again; the account made at the beginning signs in every time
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
  type="$(curl -sf -o /dev/null -w '%{http_code} %{content_type}' "http://127.0.0.1:18081/pk95/plans/$plan.svg" || true)"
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

# account: "setup <code>" creates the account, "login" signs in with it; fails when the page does not open then.
account() { # port setup|login [code]
  local url="http://127.0.0.1:$1" jar page token code
  jar="$(mktemp)"
  page="$(curl -sf -c "$jar" "$url/$2")"
  token="$(grep -o 'name="_token" value="[^"]*"' <<<"$page" | sed -n '1{s/.*value="//; s/"$//; p;}')"
  curl -sf -b "$jar" -c "$jar" -o /dev/null --data-urlencode "_token=$token" --data-urlencode "code=${3:-}" \
    -d username=smoke --data-urlencode "password=$password" --data-urlencode "password2=$password" "$url/$2"
  code="$(curl -s -b "$jar" -o /dev/null -w '%{http_code}' "$url/connections")"
  rm -f "$jar"
  [[ "$code" == 200 ]] || { echo "Anmeldung an $url ($2): HTTP $code" >&2; return 1; }
}

if [[ -n "$previous" ]]; then
  password="$(openssl rand -hex 16)"
  docker volume create pk95proxapps-smoke >/dev/null
  docker pull -q "$previous" >/dev/null
  # on the same volume: the last release, this image, and back again – data and key stay usable both ways
  for step in "before $previous" "upgraded $image" "back $previous"; do
    name="smoke-${step%% *}" img="${step#* }"
    echo "==> Auf demselben Volume: $img"
    start "$name" 18083 "$img" -v pk95proxapps-smoke:/app/storage -e APP_URL=http://127.0.0.1:18083
    wait_for http://127.0.0.1:18083/up
    if [[ "$name" == smoke-before ]]; then
      logs="$(docker logs "$name" 2>&1)"
      account 18083 setup "$(sed -n 's/^.*==> Einrichtungscode: *//p' <<<"$logs" | sed -n '1p' | tr -d '\r')"
      key="$(docker exec "$name" cat /app/storage/app/private/app.key)"
    fi
    account 18083 login
    [[ "$(docker exec "$name" cat /app/storage/app/private/app.key)" == "$key" ]] || { echo "Anwendungsschlüssel anders" >&2; exit 1; }
    docker rm -f "$name" >/dev/null
  done
fi

echo "==> Image in Ordnung"
