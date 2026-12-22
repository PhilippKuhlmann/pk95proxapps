#!/usr/bin/env bash
# Writes difficult values with envq into an env file and lets Docker Compose read them back, as for the apps.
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
HOME=/should/not/appear A=wrong docker compose -f "$dir/compose.yml" config --format json > "$dir/config.json"
fail=0
for i in "${!values[@]}"; do
  got="$(jq -r --arg k "V$i" '.services.app.environment[$k]' "$dir/config.json")"
  if [[ "$got" == "${values[$i]}" ]]; then
    echo "ok   $(printf '%q' "${values[$i]}")"
  else
    echo "FAIL $(printf '%q' "${values[$i]}"): erhalten $(printf '%q' "$got")"
    fail=1
  fi
done
exit "$fail"
