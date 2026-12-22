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

# >>> env quoting (tested by .github/scripts/test-env-quoting.sh)
# envq VALUE writes a value for an env file of Docker Compose so that it reads back exactly: in single quotes
# Compose takes it literally; one with a single quote goes into double quotes, \, " and $ escaped.
envq() {
  local v=$1
  if [[ "$v" != *"'"* ]]; then
    printf "'%s'" "$v"
    return
  fi
  v="${v//\\/\\\\}"
  v="${v//\"/\\\"}"
  v="${v//\$/\$\$}"
  printf '"%s"' "$v"
}
# <<< env quoting

# >>> user filter (tested by .github/scripts/test-bookstack-filter.sh)
# Compose does not notice a changed env file: env_changed asks for a new container.
env_changed=
# set_env FILE KEY VALUE replaces the line of KEY; the file keeps its rights.
set_env() {
  local file=$1 key=$2 value=$3 line tmp
  tmp="$(mktemp "$file.XXXXXX")"
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ "$line" == "$key="* ]] && line="$key=$value"
    printf '%s\n' "$line"
  done < "$file" > "$tmp"
  mv "$tmp" "$file"
  env_changed=1
}
# Up to 2.0.0 install.sh wrote "))}" behind the LDAP user filter, so no sign-in through LDAP worked.
# A filter ends with ")", so a value ending in "))}" is only that mistake: a filter changed by hand stays.
repair_filter() {
  local file=$1 line value bad='))}'
  line="$(grep -m1 '^LDAP_USER_FILTER=' "$file" || true)"
  value="${line#LDAP_USER_FILTER=}"
  [[ -n "$line" && "$value" == *"$bad" ]] || return 0
  if [[ "$value" == '(&(sAMAccountName={user))}' ]]; then
    value='(&(sAMAccountName={user}))' # no filter given: the default lost its "}"
  else
    value="${value%"$bad"}"
  fi
  set_env "$file" LDAP_USER_FILTER "$value"
  echo "==> LDAP-Benutzerfilter repariert"
}
# Up to 2.0.1 the LDAP password stood unquoted: Compose read "$…" as a variable and " #…" as a comment.
# Quoted it reads back as typed. A value in quotes already stays.
quote_password() {
  local file=$1 line value
  line="$(grep -m1 '^LDAP_PASS=' "$file" || true)"
  value="${line#LDAP_PASS=}"
  [[ -n "$line" ]] || return 0
  [[ "$value" =~ ^\'.*\'$ || "$value" =~ ^\".*\"$ ]] && return 0
  [[ "$value" == *'$'* || "$value" == *' #'* || "$value" == *$'\t#'* || "$value" == [\'\"]* ]] || return 0
  set_env "$file" LDAP_PASS "$(envq "$value")"
  echo "==> LDAP-Passwort in Anführungszeichen gesetzt"
}
# <<< user filter
repair_filter "$DIR/bookstack.env"
quote_password "$DIR/bookstack.env"

version() { docker inspect --format '{{index .Config.Labels "build_version"}}' bookstack 2>/dev/null | grep -oE 'v[0-9]+(\.[0-9]+)+' | head -n1 || true; }
up() { [[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:${WEB_PORT}/login" || true)" == 200 ]]; }

echo "==> Installiert: $(version)"
docker compose --env-file secrets.env pull -q
docker compose --env-file secrets.env up -d
[[ -z "$env_changed" ]] || docker compose --env-file secrets.env up -d --force-recreate --no-deps bookstack
for _ in $(seq 1 200); do up && break; sleep 3; done
up || { echo "BookStack antwortet nach dem Update nicht" >&2; docker compose --env-file secrets.env logs --tail 40 bookstack >&2; exit 1; }
docker image prune -f >/dev/null
echo "==> BookStack läuft jetzt mit $(version)"
