#!/usr/bin/env bash
# Writes difficult values with envq into an env file and reads them back in a container started by Docker
# Compose, as for the apps.
# Every catalog script that carries envq must carry the same one.
set -euo pipefail
cd "$(dirname "$0")/../.."
first=""
for f in catalog/*/install.sh catalog/*/update.sh; do
  block="$(sed -n '/^# >>> env quoting/,/^# <<< env quoting/p' "$f")"
  [[ -n "$block" ]] || continue
  if [[ -z "$first" ]]; then
    first="$block"
    eval "$block"
  elif [[ "$block" != "$first" ]]; then
    echo "FAIL envq in $f weicht ab"
    exit 1
  fi
done
declare -F envq >/dev/null || { echo "FAIL envq nicht gefunden"; exit 1; }
docker compose version

values=('ab$cd12' 'ab #cd' 'x$$y' 'a"b' '${HOME}z' 'ab#cd' "it's" "it's \$HOME #x \\ \"q\" \${A:-b}" '\back\slash' 'trailing  '
  ' lead' '=eq=' 'false' 'ä€😀' "'quoted'" '"double"' '#first')
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
for i in "${!values[@]}"; do
  echo "V$i=$(envq "${values[$i]}")"
done > "$dir/app.env"
cat > "$dir/compose.yml" <<'YAML'
services:
  app:
    image: docker.io/library/busybox:1.37
    env_file: app.env
YAML
# What the app sees: printed in a container. "docker compose config" would write each $ as $$ again.
args=()
for i in "${!values[@]}"; do args+=("V$i"); done
mapfile -t got < <(HOME=/should/not/appear A=wrong docker compose -f "$dir/compose.yml" run --rm -T app printenv "${args[@]}")
fail=0
for i in "${!values[@]}"; do
  if [[ "${got[$i]-}" == "${values[$i]}" ]]; then
    echo "ok   $(printf '%q' "${values[$i]}")"
  else
    echo "FAIL $(printf '%q' "${values[$i]}"): erhalten $(printf '%q' "${got[$i]-}")"
    fail=1
  fi
done
docker compose -f "$dir/compose.yml" down --rmi all >/dev/null 2>&1 || true
exit "$fail"
