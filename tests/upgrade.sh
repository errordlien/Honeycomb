#!/usr/bin/env bash
# Upgrade test: install everything with one Honeycomb, put data in it, replace
# Honeycomb with a newer one, and move every service to its new version from the
# Updates page. This is what people do, so it catches what a fresh install
# can't: a database that doesn't convert, or a config the new version rejects.
#
#   tests/upgrade.sh honeycomb:old honeycomb:test
#
# SKIP_BRIDGES=1 leaves the bridges out.
set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/images.sh"

OLD_IMAGE=$1
NEW_IMAGE=$2
PORT=${HC_PORT:-18080}
SYNAPSE_PORT=${HC_SYNAPSE_PORT:-18008}
MAS_PORT=${HC_MAS_PORT:-18090}
BRIDGES="whatsapp signal gmessages meta instagram linkedin"
[ "${SKIP_BRIDGES:-0}" = 1 ] && BRIDGES=""
DATA=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-upgrade.XXXXXX")
NET=honeycomb-it
B="http://127.0.0.1:$PORT"
S="http://127.0.0.1:$SYNAPSE_PORT"
JAR="$DATA.cookies"
PW=upgrade-test-pw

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
    -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -e HONEYCOMB_HOST_DATA_DIR="$DATA" -e HONEYCOMB_UPDATE_CHECK=off \
    -v "$DATA:/data" "$1" >/dev/null
  for _ in $(seq 1 60); do curl -fs "$B/api/state" >/dev/null && return; sleep 1; done
  fail "$1 doesn't answer"
}
running() { managed '{{.Names}} {{.Image}}' | sort; }
login() { curl -sS -H 'Content-Type: application/json' -X POST "$1/_matrix/client/v3/login" -d '{"type":"m.login.password","identifier":{"type":"m.id.user","user":"bob"},"password":"bob-password-1"}' | jq_py 'd["access_token"]'; }
healthy() {
  api "$B/api/services" | python3 -c '
import json,sys
d=json.load(sys.stdin); d=d["services"] if isinstance(d,dict) else d
bad=[s["name"] for s in d if s.get("exists") and (s.get("state")!="running" or s.get("health") not in (None,"","healthy","none"))]
sys.exit("not healthy: %s" % bad if bad else 0)'
}

step "Installing with the old Honeycomb"
docker network create "$NET" >/dev/null
docker run -d --name honeycomb-it-proxy --network "$NET" \
  -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e POST=1 -e ALLOW_START=1 -e ALLOW_STOP=1 -e ALLOW_RESTARTS=1 -e ALLOW_LOGS=1 -e DISABLE_IPV6=1 \
  -v /var/run/docker.sock:/var/run/docker.sock:ro --read-only --tmpfs /run \
  "$(proxy_image)" >/dev/null
run_honeycomb "$OLD_IMAGE"
TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"$PW\"}" | grep -q '"ok":true' || fail "admin setup failed"
api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":3,"keep":7,"media":false}' >/dev/null
SYN=$(api "$B/api/settings" | jq_py 'json.dumps({**(d.get("settings") or d)["synapse"], "hostPort": '"$SYNAPSE_PORT"'})')
api -X PUT "$B/api/settings" -d "{\"serverName\":\"honeycomb.test\",\"publicBaseUrl\":\"https://matrix.honeycomb.test/\",\"synapse\":$SYN,\"proxy\":{\"kind\":\"caddy\"},\"host\":{\"uid\":991,\"gid\":991}}" >/dev/null
# This test reaches the services through ports on this machine. Honeycombs from
# before keepPorts always opened them; later ones do when given an address.
if api "$B/api/settings" | jq_py '"keepPorts" in d["proxy"]' | grep -q True; then
  api -X PUT "$B/api/settings" -d '{"proxy":{"upstream":"127.0.0.1"}}' >/dev/null
fi
job "install" -X POST "$B/api/install" -d '{}'
job "creating admin" -X POST "$B/api/users" -d '{"username":"admin","password":"admin-password-1"}'
job "admin Matrix ID" -X PUT "$B/api/settings" -d '{"adminUser":"@admin:honeycomb.test"}'

step "Bob, with a chat"
job "creating bob" -X POST "$B/api/users" -d '{"username":"bob","password":"bob-password-1"}'
BOB=$(login "$S")
mx() { curl -sS -H "Authorization: Bearer $BOB" -H 'Content-Type: application/json' "$@"; }
ROOM=$(mx -X POST "$S/_matrix/client/v3/createRoom" -d '{"name":"Dinner plans"}' | jq_py 'd["room_id"]')
mx -X PUT "$S/_matrix/client/v3/rooms/$ROOM/send/m.room.message/before" -d '{"msgtype":"m.text","body":"Laksa on Friday?"}' | grep -q event_id || fail "bob can't send"

LATE=""
for b in $BRIDGES; do
  step "Adding the $b bridge"
  if ! out=$(job "adding $b" -X POST "$B/api/bridges" -d "{\"type\":\"$b\"}" 2>&1); then
    echo "$out"
    # Honeycomb 0.0.1 looked for the Instagram bridge under a name its image
    # doesn't use, so there it can only be added after the upgrade.
    [ "$b" = instagram ] && grep -q 'stat /usr/bin/mautrix-instagram: no such file' <<<"$out" || exit 1
    echo "   This Honeycomb can't run it. Adding it after the upgrade instead."
    LATE=$b
    continue
  fi
  echo "$out"
done

step "Turning on MAS, push and calls"
job "MAS" -X POST "$B/api/auth/enable" -d "{\"publicUrl\":\"https://auth.honeycomb.test/\",\"passwords\":true,\"hostPort\":$MAS_PORT,\"providers\":[]}"
openssl genrsa -out "$DATA.pem" 2048 2>/dev/null
python3 - "$DATA.pem" > "$DATA.key" <<'PY'
import json, sys
sa = {"type": "service_account", "project_id": "honeycomb-it", "private_key_id": "x", "private_key": open(sys.argv[1]).read(),
      "client_email": "sygnal@honeycomb-it.iam.gserviceaccount.com", "client_id": "1", "token_uri": "https://oauth2.googleapis.com/token"}
print(json.dumps({"key": json.dumps(sa)}))
PY
job "push key" -X POST "$B/api/push/key" -d @"$DATA.key"
job "push" -X POST "$B/api/push/enable" -d '{}'
job "call settings" -X PUT "$B/api/calls" -d '{"publicUrl":"https://rtc.honeycomb.test/","hostPort":0,"authHostPort":0,"tcpPort":17881,"udpPort":17882,"nodeIp":"127.0.0.1"}'
job "calls" -X POST "$B/api/calls/enable" -d '{}'
# Not every Honeycomb this starts from has it.
swarm_on() { api "$B/api/swarm" | grep -q botId; }
swarm_on && job "Swarm" -X PUT "$B/api/swarm" -d '{"enabled":true}'
healthy || fail "not healthy before the upgrade"
BEFORE=$(running)

step "Replacing Honeycomb: nothing else moves yet"
run_honeycomb "$NEW_IMAGE"
api -X POST "$B/api/login" -d "{\"password\":\"$PW\"}" | grep -q '"ok":true' || fail "can't sign in to the new Honeycomb"
sleep 15 # its start-up check of the services
[ "$(running)" = "$BEFORE" ] || { diff <(echo "$BEFORE") <(running); fail "services moved without a backup"; }
healthy || fail "not healthy under the new Honeycomb"
if [ -n "$LATE" ]; then
  job "adding $LATE" -X POST "$B/api/bridges" -d "{\"type\":\"$LATE\"}"
fi

swarm_on || fail "no Swarm page"

step "Updating every service from the Updates page"
UP=$(api "$B/api/updates")
echo "$UP" | jq_py '"\n".join("   %s: %s -> %s (%s)" % (u["title"], u["current"], u["latest"], u["state"]) for u in d["services"])'
echo "$UP" | jq_py '[u["service"] for u in d["services"] if u["state"] == "custom"]' | grep -qx '\[\]' || fail "a pinned version isn't recognised as newer, so nobody would be offered it"
TODO=$(echo "$UP" | jq_py 'json.dumps({"services": [u["service"] for u in d["services"] if u["state"] == "available"]})')
if [ "$TODO" = '{"services": []}' ]; then
  echo "   No versions changed."
else
  job "updating" -X POST "$B/api/updates" -d "$TODO"
fi
api "$B/api/updates" | jq_py '[u["service"] for u in d["services"] if u["state"] != "current"]' | grep -qx '\[\]' || fail "still not on the new versions"

step "Everything still works, with the data from before"
# Synapse has to have started again with the assistant's new registration.
for _ in $(seq 1 60); do docker logs honeycomb-swarm 2>&1 | grep -q "Ready for encrypted chats" && break; sleep 2; done
swarm_on_now() { api "$B/api/swarm" | grep -q '"enabled":true'; }
swarm_on_now && { docker logs honeycomb-swarm 2>&1 | grep -q "Ready for encrypted chats" || fail "the assistant has no encryption keys"; }
healthy || fail "not healthy after the update"
mx "$S/_matrix/client/v3/account/whoami" | grep -q '@bob:honeycomb.test' || fail "bob was signed out"
mx "$S/_matrix/client/v3/rooms/$ROOM/messages?dir=b&limit=20" | grep -q "Laksa on Friday" || fail "bob's message is gone"
BOB=$(login "http://127.0.0.1:$MAS_PORT")
mx -X PUT "$S/_matrix/client/v3/rooms/$ROOM/send/m.room.message/after" -d '{"msgtype":"m.text","body":"Friday works"}' | grep -q event_id || fail "bob can't sign in and send"
for b in $BRIDGES; do
  api "$B/api/bridges/$b/provision/v3/whoami" | grep -q '"login_flows"' || fail "the $b bridge doesn't answer"
done
api -X POST "$B/api/push/test" -d '{}' | grep -q 'Sygnal answered' || fail "Sygnal doesn't answer"
api -X POST "$B/api/calls/test" -d '{}' | jq_py '[x["name"] for x in d if not x["ok"]]' | grep -qx '\[\]' || fail "the calls self-test fails"

step "Ports from before stay open until someone closes them"
job "closing the ports" -X PUT "$B/api/settings" -d '{"proxy":{"upstream":"","keepPorts":false}}'
{ docker port honeycomb-synapse; docker port honeycomb-mas; docker port honeycomb-sygnal; } | grep . && fail "ports still open"
docker port honeycomb-livekit | grep -q "17882/udp" || fail "calls lost their media port"
healthy || fail "not healthy after closing the ports"

echo
echo "Upgrade checks passed."
