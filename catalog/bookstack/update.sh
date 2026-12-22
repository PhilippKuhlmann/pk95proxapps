# BookStack – pull the newest images and recreate changed containers.
# Runs inside the container as root. Pages, uploads and the database in /opt/bookstack are kept;
# the image runs the database migrations itself on start.

DIR=/opt/bookstack
# Settings file of a deployment from before 1.3: move it to the current name, the old name
# stays as a link (run.sh and compose commands written back then keep working).
if [[ -f "$DIR/proxapps.env" && ! -L "$DIR/proxapps.env" && ! -e "$DIR/pk95proxapps.env" ]]; then
  mv "$DIR/proxapps.env" "$DIR/pk95proxapps.env" && ln -s pk95proxapps.env "$DIR/proxapps.env"
fi
[[ -f "$DIR/docker-compose.yml" ]] || { echo "BookStack ist nicht unter $DIR eingerichtet" >&2; exit 1; }
cd "$DIR"
. ./pk95proxapps.env

# >>> user filter (tested by .github/scripts/test-bookstack-filter.sh)
# Up to 2.0.0 install.sh wrote "))}" behind the LDAP user filter, so no sign-in through LDAP worked.
# A filter ends with ")", so a value ending in "))}" is only that mistake: a filter changed by hand stays.
# Compose does not notice a changed env file, so filter_repaired asks for new containers.
filter_repaired=
repair_filter() {
  local file=$1 line value fixed bad='))}' tmp
  line="$(grep -m1 '^LDAP_USER_FILTER=' "$file" || true)"
  value="${line#LDAP_USER_FILTER=}"
  [[ -n "$line" && "$value" == *"$bad" ]] || return 0
  if [[ "$value" == '(&(sAMAccountName={user))}' ]]; then
    fixed='(&(sAMAccountName={user}))' # no filter given: the default lost its "}"
  else
    fixed="${value%"$bad"}"
  fi
  tmp="$(mktemp "$file.XXXXXX")"
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ "$line" == LDAP_USER_FILTER=* ]] && line="LDAP_USER_FILTER=$fixed"
    printf '%s\n' "$line"
  done < "$file" > "$tmp"
  mv "$tmp" "$file"
  filter_repaired=1
  echo "==> LDAP-Benutzerfilter repariert"
}
# <<< user filter
repair_filter "$DIR/bookstack.env"

version() { docker inspect --format '{{index .Config.Labels "build_version"}}' bookstack 2>/dev/null | grep -oE 'v[0-9]+(\.[0-9]+)+' | head -n1 || true; }
up() { [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:${WEB_PORT}/login" || true)" == 200 ]]; }

echo "==> Installiert: $(version)"
docker compose --env-file secrets.env pull -q
docker compose --env-file secrets.env up -d
[[ -z "$filter_repaired" ]] || docker compose --env-file secrets.env up -d --force-recreate --no-deps bookstack
for _ in $(seq 1 200); do up && break; sleep 3; done
up || { echo "BookStack antwortet nach dem Update nicht" >&2; docker compose --env-file secrets.env logs --tail 40 bookstack >&2; exit 1; }
docker image prune -f >/dev/null
echo "==> BookStack läuft jetzt mit $(version)"
