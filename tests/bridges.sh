#!/usr/bin/env bash
# Bridges test: ask the registries for every bridge's versions, start each
# bridge the integration and upgrade tests don't, pin and unpin a version, and
# check they all still run once sign-in goes through MAS.
#
#   tests/bridges.sh honeycomb:test
set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/images.sh"

IMAGE=${1:-honeycomb:test}
PORT=${HC_PORT:-18080}
SYNAPSE_PORT=${HC_SYNAPSE_PORT:-18008}
MAS_PORT=${HC_MAS_PORT:-18090}
BRIDGES="telegram discord slack twitter gvoice googlechat bluesky zulip irc wechat"
DATA=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-bridges.XXXXXX")
NET=honeycomb-it
B="http://127.0.0.1:$PORT"
JAR="$DATA.cookies"
PW=bridges-test-pw

managed() { docker ps -a --filter label=net.hive.honeycomb.managed --format "$1"; }
cleanup() {
  status=$?
  if [ $status -ne 0 ]; then
    for c in honeycomb-it $(managed '{{.Names}}'); do
      echo "::group::$c logs"; docker logs "$c" 2>&1 | tail -60 || true; echo "::endgroup::"
    done
  fi
  docker rm -f $(managed '{{.ID}}') >/dev/null 2>&1 || true
  docker rm -f honeycomb-it honeycomb-it-proxy >/dev/null 2>&1 || true
  docker network rm "$NET" honeycomb >/dev/null 2>&1 || true
  sudo rm -rf "$DATA" 2>/dev/null || rm -rf "$DATA" 2>/dev/null || true
  exit $status
}
trap cleanup EXIT

step() { echo; echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
api() { curl -sS -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' "$@"; }
jq_py() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
# job <what> <curl args…>: runs a job and fails unless it succeeds.
job() {
  local what=$1 out id state; shift
  out=$(api "$@")
  id=$(echo "$out" | jq_py 'd["job"]["id"]') || fail "$what: $out"
  for _ in $(seq 1 400); do
    out=$(api "$B/api/jobs/$id"); state=$(echo "$out" | jq_py 'd["state"]')
    [ "$state" != running ] && break
    sleep 2
  done
  echo "$out" | jq_py '"\n".join("   " + l for l in d["lines"] or [])'
  [ "$state" = succeeded ] || fail "$what: $(echo "$out" | jq_py 'd.get("error", "")')"
}
run_honeycomb() {
  docker rm -f honeycomb-it >/dev/null 2>&1 || true
  docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" \
    -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -e HONEYCOMB_HOST_DATA_DIR="$DATA" \
    -v "$DATA:/data" "$1" >/dev/null
  for _ in $(seq 1 60); do curl -fs "$B/api/state" >/dev/null && return; sleep 1; done
  fail "$1 doesn't answer"
}
healthy() {
  api "$B/api/services" | python3 -c '
import json,sys
d=json.load(sys.stdin); d=d["services"] if isinstance(d,dict) else d
bad=[s["name"] for s in d if s.get("exists") and (s.get("state")!="running" or s.get("health") not in (None,"","healthy","none"))]
sys.exit("not healthy: %s" % bad if bad else 0)'
}

# bridge <id> <expression on b>: something about a bridge from the Bridges page.
bridge() { api "$B/api/bridges" | jq_py "[$2 for b in d['bridges'] if b['id'] == '$1'][0]"; }
running() { docker inspect -f '{{.Config.Image}}' "honeycomb-bridge-$1"; }

step "Installing"
docker network create "$NET" >/dev/null
docker run -d --name honeycomb-it-proxy --network "$NET" \
  -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e POST=1 -e ALLOW_START=1 -e ALLOW_STOP=1 -e ALLOW_RESTARTS=1 -e ALLOW_LOGS=1 -e DISABLE_IPV6=1 \
  -v /var/run/docker.sock:/var/run/docker.sock:ro --read-only --tmpfs /run \
  "$(proxy_image)" >/dev/null
run_honeycomb "$IMAGE"
TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"$PW\"}" | grep -q '"ok":true' || fail "admin setup failed"
api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":3,"keep":7,"media":false}' >/dev/null
SYN=$(api "$B/api/settings" | jq_py 'json.dumps({**(d.get("settings") or d)["synapse"], "hostPort": '"$SYNAPSE_PORT"'})')
api -X PUT "$B/api/settings" -d "{\"serverName\":\"honeycomb.test\",\"publicBaseUrl\":\"https://matrix.honeycomb.test/\",\"synapse\":$SYN,\"proxy\":{\"kind\":\"caddy\",\"upstream\":\"127.0.0.1\"},\"host\":{\"uid\":991,\"gid\":991}}" >/dev/null
job "install" -X POST "$B/api/install" -d '{}'
job "creating admin" -X POST "$B/api/users" -d '{"username":"admin","password":"admin-password-1"}'
job "admin Matrix ID" -X PUT "$B/api/settings" -d '{"adminUser":"@admin:honeycomb.test"}'


step "Asking the registry for versions"
api -X POST "$B/api/updates/check" -d '{}' | jq_py 'd["bridges"].get("error", "")' | grep -qx '' || { api "$B/api/updates"; fail "the check failed"; }
api "$B/api/bridges" | jq_py '"\n".join("   %s: %s" % (k, " ".join(v)) for k, v in d["versions"].items())'
api "$B/api/bridges" | jq_py '[k for k, v in d["versions"].items() if not v]' | grep -qx '\[\]' || fail "a bridge has no versions"

for b in $BRIDGES; do
  step "Adding the $b bridge"
  values='{}'
  if [ "$b" = telegram ]; then
    api -X POST "$B/api/bridges" -d '{"type":"telegram"}' | grep -q 'needs its Telegram API ID' || fail "Telegram went ahead without its keys"
    values='{"network.api_id":1,"network.api_hash":"0123456789abcdef0123456789abcdef"}'
  fi
  job "adding $b" -X POST "$B/api/bridges" -d "{\"type\":\"$b\",\"values\":$values}"
  api "$B/api/bridges/$b/provision/v3/whoami" | grep -q '"login_flows":\[{' || fail "$b doesn't answer with ways to log in"
  bridge "$b" 'b["update"]' | grep -qx current || fail "$b isn't on the newest version"
done
api "$B/api/bridges/telegram/settings" | grep -q '"network.api_id":1[,}]' || fail "Telegram's keys weren't kept"

step "The old frameworks' login tables"
for q in 'discord|discord_token' 'googlechat|cookies'; do
  docker exec honeycomb-postgres sh -c "psql -v ON_ERROR_STOP=1 -U \"\$POSTGRES_USER\" -d bridge_${q%|*} -Atc \"SELECT mxid, '' FROM \\\"user\\\" WHERE coalesce(${q#*|}, '') <> ''\"" || fail "can't read ${q%|*}'s logins"
done
api "$B/api/bridges/discord/provision/v3/login/start/bot" -X POST -d '{}' | grep -q '"user_input"' || fail "no Discord bot login"
api "$B/api/bridges/discord/provision/v3/login/step/bot/bot/user_input" -X POST -d '{"token":"nope"}' | grep -qi 'discord' || fail "a bad Discord token isn't explained"

step "Pinning"
read -r NEWEST OLDER <<<"$(api "$B/api/bridges" | jq_py '" ".join(d["versions"]["signal"][:2])')"
job "adding signal $OLDER" -X POST "$B/api/bridges" -d "{\"type\":\"signal\",\"version\":\"$OLDER\"}"
running signal | grep -q ":$OLDER\$" || fail "signal runs $(running signal), not $OLDER"
bridge signal 'b["update"] + " " + b["newest"]' | grep -qx "pinned $NEWEST" || fail "signal isn't pinned"
job "following the newest" -X POST "$B/api/bridges/signal/version" -d '{"version":""}'
running signal | grep -q ":$NEWEST\$" || fail "signal runs $(running signal), not $NEWEST"
bridge signal 'b["pinned"]' | grep -qx False || fail "signal is still pinned"
job "pinning where it is" -X POST "$B/api/bridges/signal/version" -d "{\"version\":\"$NEWEST\"}"
bridge signal 'b["pinned"]' | grep -qx True || fail "signal isn't pinned"
if out=$(job "a version there never was" -X POST "$B/api/bridges/signal/version" -d '{"version":"v20.01"}' 2>&1); then echo "$out"; fail "moved to a version that doesn't exist"; fi
running signal | grep -q ":$NEWEST\$" || fail "a missing version took signal down"
healthy || fail "not healthy after pinning"

step "Moving sign-in to MAS"
job "MAS" -X POST "$B/api/auth/enable" -d "{\"publicUrl\":\"https://auth.honeycomb.test/\",\"passwords\":true,\"hostPort\":$MAS_PORT,\"providers\":[]}"
# Their encryption devices are only made at a start, so make them start again.
for b in $BRIDGES; do docker restart "honeycomb-bridge-$b" >/dev/null & done; wait
for _ in $(seq 1 30); do healthy 2>/dev/null && break; sleep 3; done
healthy || fail "a bridge doesn't start under MAS"

echo
echo "Bridge checks passed."
