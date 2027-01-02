#!/usr/bin/env bash
# End-to-end test: run the Honeycomb image behind a socket proxy, do a fresh
# install, then exercise Advanced apply and automatic rollback.
#
#   tests/integration.sh honeycomb:test
set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/images.sh"

IMAGE=${1:-honeycomb:test}
PORT=${HC_PORT:-18080}
SYNAPSE_PORT=${HC_SYNAPSE_PORT:-18008}
DATA=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-it.XXXXXX")
NET=honeycomb-it
B="http://127.0.0.1:$PORT"
JAR="$DATA.cookies"

cleanup() {
  status=$?
  # HC_KEEP=1 leaves a passing run up, to try the UI against it.
  if [ "${HC_KEEP:-0}" = 1 ] && [ $status -eq 0 ]; then exit 0; fi
  if [ $status -ne 0 ]; then
    echo "::group::honeycomb logs"; docker logs honeycomb-it 2>&1 | tail -100 || true; echo "::endgroup::"
    echo "::group::synapse logs"; docker logs honeycomb-synapse 2>&1 | tail -100 || true; echo "::endgroup::"
    echo "::group::mas logs"; docker logs honeycomb-mas 2>&1 | tail -60 || true; echo "::endgroup::"
  fi
  if [ $status -ne 0 ]; then
    for c in $(docker ps -a --format '{{.Names}}' | grep '^honeycomb-bridge-' || true); do
      echo "::group::$c logs"; docker logs "$c" 2>&1 | tail -60 || true; echo "::endgroup::"
    done
  fi
  docker rm -f $(docker ps -aq --filter label=net.hive.honeycomb.managed) >/dev/null 2>&1 || true
  docker rm -f honeycomb-it honeycomb-it-proxy honeycomb-it-squatter honeycomb-synapse honeycomb-postgres honeycomb-mas honeycomb-sygnal honeycomb-livekit honeycomb-lk-jwt honeycomb-searxng honeycomb-it-searx >/dev/null 2>&1 || true
  docker network rm "$NET" honeycomb >/dev/null 2>&1 || true
  [ -n "${DATA2:-}" ] && { sudo rm -rf "$DATA2" 2>/dev/null || rm -rf "$DATA2" 2>/dev/null || true; }
  exit $status
}
trap cleanup EXIT

step() { echo; echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
api() { curl -sS -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' "$@"; }
jq_py() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
job_wait() {
  local id; id=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["id"])')
  for _ in $(seq 1 200); do
    out=$(api "$B/api/jobs/$id")
    state=$(echo "$out" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])')
    [ "$state" != running ] && break
    sleep 3
  done
  echo "$out" | python3 -c 'import json,sys; j=json.load(sys.stdin); print("\n".join("   " + l for l in (j["lines"] or []))); print("   error:", j.get("error", "")[:400])'
  echo "$state"
}

step "Starting socket proxy and Honeycomb"
docker network create "$NET" >/dev/null
docker run -d --name honeycomb-it-proxy --network "$NET" \
  -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e POST=1 -e ALLOW_START=1 -e ALLOW_STOP=1 -e ALLOW_RESTARTS=1 -e ALLOW_LOGS=1 -e DISABLE_IPV6=1 \
  -v /var/run/docker.sock:/var/run/docker.sock:ro --read-only --tmpfs /run \
  "$(proxy_image)" >/dev/null
docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" \
  -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -e HONEYCOMB_HOST_DATA_DIR="$DATA" \
  -v "$DATA:/data" "$IMAGE" >/dev/null
for _ in $(seq 1 30); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
api "$B/api/state"; echo

step "Creating the admin with the setup token from the log"
TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
[ -n "$TOKEN" ] || fail "no setup token in the log"
api -X POST "$B/api/setup/admin" -d '{"token":"wrong","password":"integration-test-pw"}' | grep -q error || fail "wrong token accepted"
api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"integration-test-pw\"}" | grep -q '"ok":true' || fail "admin setup failed"
# A scheduled backup would make the other jobs wait; the backup checks at
# the end turn it back on.
api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":3,"keep":7,"media":false}' | grep -q '"schedule":"off"' || fail "turning scheduled backups off failed"

step "Saving settings and installing"
api -X PUT "$B/api/settings" -d "{\"serverName\":\"honeycomb.test\",\"publicBaseUrl\":\"https://matrix.honeycomb.test/\",\"synapse\":{\"image\":\"$(image synapse)\",\"hostPort\":$SYNAPSE_PORT,\"maxUploadMb\":100,\"federation\":true,\"urlPreviews\":true,\"presence\":true,\"scheduledSend\":true},\"proxy\":{\"kind\":\"caddy\"},\"host\":{\"uid\":991,\"gid\":991}}" >/dev/null
result=$(api -X POST "$B/api/install" -d '{}' | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "install failed"
curl -fsS "$B/.well-known/matrix/server" | grep -q "matrix.honeycomb.test:443" || fail "server well-known wrong"
curl -fsS "$B/.well-known/matrix/client" | grep -q "https://matrix.honeycomb.test" || fail "client well-known wrong"

step "By default the proxy goes straight to the containers, and no port is open"
docker port honeycomb-synapse | grep . && fail "Synapse has a port on the host"
out=$(api "$B/api/proxy/caddy")
echo "$out" | grep -q "reverse_proxy /_matrix/\* honeycomb-synapse:8008" || fail "Synapse isn't named in the Caddyfile: $out"
echo "$out" | jq_py 'd["byName"] and d["neighbours"] == []' | grep -q True || fail "containers listed that aren't there: $out"
# Another container on the network, like the proxy, reaches both by name.
docker run --rm --network honeycomb --entrypoint python "$(image synapse)" -c 'import urllib.request as u
for a in ("honeycomb-synapse:8008/_matrix/client/versions", "honeycomb:8080/.well-known/matrix/server"): u.urlopen("http://" + a, timeout=10).read()' || fail "container names don't resolve"

step "A server address for the proxy opens the ports and goes into the config"
# proxy_address <address>: the outcome of the job is the last line.
proxy_address() { api -X PUT "$B/api/settings" -d "{\"proxy\":{\"upstream\":\"$1\"}}" | job_wait; }
result=$(proxy_address 127.0.0.1); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "setting the address failed"
curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/versions" | grep -q '"versions"' || fail "Synapse client API not answering"
api "$B/api/proxy/caddy" | grep -q "reverse_proxy /_matrix/\* 127.0.0.1:$SYNAPSE_PORT" || fail "the address isn't in the Caddyfile"

CFG=$(api "$B/api/config/synapse" | python3 -c 'import json,sys; print(json.load(sys.stdin)["yaml"])')
payload() { python3 -c 'import json,sys; print(json.dumps({"yaml": sys.argv[1], "reason": sys.argv[2]}))' "$1" "$2"; }

step "Validation rejects a bad value"
BAD=$(echo "$CFG" | sed 's/^max_upload_size: .*/max_upload_size: banana/')
api -X POST "$B/api/config/synapse/validate" -d "$(payload "$BAD" x)" | grep -q '"ok":false' || fail "bad value passed validation"

step "Applying an override"
GOOD=$(echo "$CFG" | sed 's/^max_upload_size: .*/max_upload_size: 250M/')
result=$(api -X POST "$B/api/config/synapse/apply" -d "$(payload "$GOOD" 'bigger uploads')" | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "apply failed"
api "$B/api/config/synapse" | grep -q max_upload_size || fail "override not listed"

step "A config that breaks Synapse at runtime is rolled back"
BROKEN=$(echo "$GOOD" | sed 's/    host: honeycomb-postgres/    host: no-such-db/')
result=$(api -X POST "$B/api/config/synapse/apply" -d "$(payload "$BROKEN" 'break it')" | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = failed ] || fail "broken config should fail"
echo "$result" | grep -q "Rolled back" || fail "no rollback happened"
curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/versions" >/dev/null || fail "Synapse down after rollback"
grep -q 'host: honeycomb-postgres' "$DATA/synapse/homeserver.yaml" 2>/dev/null || sudo grep -q 'host: honeycomb-postgres' "$DATA/synapse/homeserver.yaml" || fail "config not restored"

step "History has both changes"
n=$(api "$B/api/config/synapse/history" | python3 -c 'import json,sys; print(len(json.load(sys.stdin)["history"]))')
[ "$n" -ge 2 ] || fail "expected 2+ history entries, got $n"

step "Users: create, password, admin, deactivate, invites and usage"
ulogin() { curl -sS -H 'Content-Type: application/json' -X POST "$1/_matrix/client/v3/login" -d "{\"type\":\"m.login.password\",\"identifier\":{\"type\":\"m.id.user\",\"user\":\"$2\"},\"password\":\"$3\"}"; }
result=$(api -X POST "$B/api/users" -d '{"username":"Bob","displayName":"Bob","password":"bob-password-1"}' | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "creating bob failed"
ulogin "http://127.0.0.1:$SYNAPSE_PORT" bob bob-password-1 | grep -q access_token || fail "bob can't sign in"
result=$(api -X POST "$B/api/users" -d '{"username":"bob","password":"bob-password-9"}' | job_wait)
echo "$result" | grep -q "already exists" || fail "existing user overwritten"
result=$(api -X POST "$B/api/users/%40bob%3Ahoneycomb.test/change" -d '{"action":"password","password":"bob-password-2"}' | job_wait)
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "password change failed"
ulogin "http://127.0.0.1:$SYNAPSE_PORT" bob bob-password-2 | grep -q access_token || fail "new password doesn't work"
ulogin "http://127.0.0.1:$SYNAPSE_PORT" bob bob-password-1 | grep -q access_token && fail "old password still works"
step "User portal: bob signs in with his Matrix password and sees only his own page"
UJAR="$DATA.bob-cookies"
uapi() { curl -sS -b "$UJAR" -c "$UJAR" -H 'Content-Type: application/json' "$@"; }
uapi -X POST "$B/api/me/login" -d '{"username":"bob","password":"wrong-password"}' | grep -q "wrong username or password" || fail "wrong portal password accepted"
uapi -X POST "$B/api/me/login" -d '{"username":"bob","password":"bob-password-2"}' | grep -q '"user":"@bob:honeycomb.test"' || fail "portal sign-in failed"
uapi "$B/api/state" | grep -q '"user":"@bob:honeycomb.test"' || fail "portal session not recognised"
uapi "$B/api/state" | grep -q '"authenticated":true' && fail "portal user got the admin side"
uapi "$B/api/users" | grep -q "sign in first" || fail "portal user reached the admin API"
ME=$(uapi "$B/api/me"); echo "$ME" | head -c 300; echo
echo "$ME" | grep -q '"userId":"@bob:honeycomb.test"' || fail "portal page missing"
echo "$ME" | grep -q 'Honeycomb sign-in check' && fail "the password check left a device behind"
cp "$UJAR" "$UJAR.copy"
uapi -X POST "$B/api/logout" -d '{}' >/dev/null
uapi "$B/api/me" | grep -q "sign in first" || fail "portal sign-out didn't work"
curl -sS -b "$UJAR.copy" "$B/api/me" | grep -q "sign in first" || fail "a copied cookie still works after signing out"
uapi -X POST "$B/api/me/login" -d '{"username":"bob","password":"bob-password-2"}' | grep -q '"user"' || fail "bob can't sign in again"

USERS=$(api "$B/api/users"); echo "$USERS" | head -c 400; echo
echo "$USERS" | grep -q '"@bob:honeycomb.test"' || fail "bob not listed"
echo "$USERS" | grep -q 'honeycomb-service' && fail "service account listed"
INV=$(api -X POST "$B/api/invites" -d '{"days":7}'); echo "$INV"
code=$(echo "$INV" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')
api "$B/api/invites" | grep -q -- "$code" || fail "invite not listed"
api -X POST "$B/api/invites/$code/delete" -d '{}' | grep -q '"ok":true' || fail "invite not removed"
result=$(api -X POST "$B/api/users/%40bob%3Ahoneycomb.test/change" -d '{"action":"deactivate"}' | job_wait)
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "deactivating failed"
uapi "$B/api/me" | grep -q "sign in first" || fail "a deactivated user is still signed in to the portal"
ulogin "http://127.0.0.1:$SYNAPSE_PORT" bob bob-password-2 | grep -q access_token && fail "deactivated user can sign in"
api "$B/api/usage" | python3 -c '
import json,sys
u=json.load(sys.stdin); s={x["name"]:x for x in u["services"]}
assert s["synapse"]["running"] and s["synapse"]["memBytes"]>0 and s["synapse"]["dbBytes"]>0, s["synapse"]
assert u["diskTotal"]>0, u
' || fail "usage figures missing"

# --- AI access ----------------------------------------------------------------
AIHOST=matrix.honeycomb.test
AI=/ai
# aicurl <key> <curl args…>: a request to the public AI address.
aicurl() { local key=$1; shift; curl -sS -H "Host: $AIHOST" -H "Authorization: Bearer $key" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' "$@"; }
aitool() { aicurl "$1" -X POST "$B$AI/mcp" -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$2\",\"arguments\":$3}}"; }
aistatus() { curl -s -o /dev/null -w '%{http_code}' -H "Host: $AIHOST" "$@"; }

step "AI access: turning it on"
api -X POST "$B/api/users" -d '{"username":"dave","password":"dave-password-1"}' | job_wait | tail -1 | grep -q succeeded || fail "creating dave failed"
DJAR="$DATA.dave-cookies"
dapi() { curl -sS -b "$DJAR" -c "$DJAR" -H 'Content-Type: application/json' "$@"; }
dapi -X POST "$B/api/me/login" -d '{"username":"dave","password":"dave-password-1"}' | grep -q '"user"' || fail "dave can't sign in to the portal"
dapi -X POST "$B/api/me/ai/keys" -d '{"name":"early","canSend":true}' | grep -q "turned off" || fail "key made while AI access is off"
dapi -X PUT "$B/api/ai" -d '{"enabled":true,"publicUrl":"https://matrix.honeycomb.test/ai/"}' | grep -q "sign in first" || fail "a portal user turned AI access on"
api -X PUT "$B/api/ai" -d '{"enabled":true,"publicUrl":"https://matrix.honeycomb.test/"}' | grep -q "Add a path" || fail "AI access took the whole Matrix address"
result=$(api -X PUT "$B/api/ai" -d '{"enabled":true,"publicUrl":"https://matrix.honeycomb.test/ai/"}' | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "turning AI access on failed"
api "$B/api/proxy/caddy" | grep -q "@ai path_regexp ^(/ai/" || fail "no AI lines in the Caddyfile"

step "AI access: the public address shows nothing of Honeycomb's own"
for path in /ai/ /ai/api/state /ai/api/login /ai/api/me; do
  [ "$(aistatus "$B$path")" = 404 ] || fail "$path answered on the AI address"
done
[ "$(aistatus -X POST "$B$AI/mcp")" = 401 ] || fail "MCP answered without a key"
curl -fsS -H "Host: $AIHOST" "$B/.well-known/oauth-authorization-server/ai" | grep -q '"registration_endpoint":"https://matrix.honeycomb.test/ai/oauth/register"' || fail "no OAuth metadata"

step "AI access: dave's key reads and answers dave's chats"
DTOK=$(ulogin "http://127.0.0.1:$SYNAPSE_PORT" dave dave-password-1 | jq_py 'd["access_token"]')
mx() { curl -sS -H "Authorization: Bearer $DTOK" -H 'Content-Type: application/json' "$@"; }
ROOM=$(mx -X POST "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3/createRoom" -d '{"name":"Dinner plans"}' | jq_py 'd["room_id"]')
mx -X PUT "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3/rooms/$ROOM/send/m.room.message/t1" -d '{"msgtype":"m.text","body":"Laksa on Friday?"}' | grep -q event_id || fail "dave can't send"
KEY=$(dapi -X POST "$B/api/me/ai/keys" -d '{"name":"Claude","canSend":true}' | jq_py 'd["key"]')
dapi "$B/api/me/ai" | grep -q '"connected":true' || fail "AI access isn't connected"
dapi "$B/api/me/ai" | grep -q -- "$KEY" && fail "the key is shown again"
aitool "$KEY" list_chats '{}' | grep -q "Dinner plans" || fail "chat not listed"
aitool "$KEY" read_messages "{\"chat_id\":\"$ROOM\"}" | grep -q "Laksa on Friday" || fail "message not read"
aitool "$KEY" send_message "{\"chat_id\":\"$ROOM\",\"text\":\"Friday works\"}" | grep -q '"isError":true' && fail "sending failed"
mx "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3/rooms/$ROOM/messages?dir=b&limit=5" | grep -q "Friday works" || fail "the assistant's message didn't arrive"

step "AI access: off closes it at once, on brings the keys back"
api -X PUT "$B/api/ai" -d '{"enabled":false,"publicUrl":"https://matrix.honeycomb.test/ai/"}' | job_wait | tail -1 | grep -q succeeded || fail "turning AI access off failed"
aitool "$KEY" list_chats '{}' | grep -q "Dinner plans" && fail "AI access still answers while off"
[ "$(aistatus -X POST "$B$AI/mcp")" = 404 ] || fail "the AI address answers while AI access is off"
api -X PUT "$B/api/ai" -d '{"enabled":true,"publicUrl":"https://matrix.honeycomb.test/ai/"}' | job_wait | tail -1 | grep -q succeeded || fail "turning AI access back on failed"
aitool "$KEY" list_chats '{}' | grep -q "Dinner plans" || fail "dave's key didn't come back"

# --- Bridges ------------------------------------------------------------------
# Needs dock.mau.dev/mautrix/whatsapp (pulled by Honeycomb, or pre-pulled).
if [ "${SKIP_BRIDGES:-0}" != 1 ]; then
  ok() { [ "$(echo "$1" | tail -1)" = succeeded ]; }

  step "Setting the admin Matrix ID (Synapse restarts)"
  api -X PUT "$B/api/settings" -d '{"adminUser":"@admin:honeycomb.test"}' | grep -q "no account called" || fail "a Matrix ID nobody has became the admin"
  api -X POST "$B/api/users" -d '{"username":"admin","password":"admin-password-1"}' | job_wait | tail -1 | grep -q succeeded || fail "creating admin failed"
  result=$(api -X PUT "$B/api/settings" -d '{"adminUser":"@admin:honeycomb.test"}' | job_wait)
  echo "$result"; ok "$result" || fail "settings apply failed"

  step "Adding the WhatsApp bridge"
  result=$(api -X POST "$B/api/bridges" -d '{"type":"whatsapp"}' | job_wait)
  echo "$result"; ok "$result" || fail "adding the bridge failed"
  api "$B/api/bridges" | python3 -c '
import json,sys
b={x["id"]:x for x in json.load(sys.stdin)["bridges"]}["whatsapp"]
assert b["enabled"] and b["health"]=="healthy", b
assert b["prefix"]=="whatsapp_" and b["botUser"]=="@whatsappbot:honeycomb.test", b
' || fail "bridge not healthy"
  grep -q "/data/appservices/whatsapp.yaml" "$DATA/synapse/homeserver.yaml" 2>/dev/null || sudo grep -q "/data/appservices/whatsapp.yaml" "$DATA/synapse/homeserver.yaml" || fail "registration not in homeserver.yaml"

  step "Bridge alerts reach their owner in a chat, without an invitation"
  api -X POST "$B/api/alerts/test" -d '{}' | grep -q '"ok":true' || fail "the test alert failed"
  ATOKEN=$(ulogin "http://127.0.0.1:$SYNAPSE_PORT" admin admin-password-1 | jq_py 'd["access_token"]')
  # Synapse keeps the answer to a first sync for two minutes. Another timeout gets a new one.
  alerts() { curl -sS -H "Authorization: Bearer $ATOKEN" "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3/sync?timeout=$RANDOM" | python3 -c '
import json,sys
rooms=json.load(sys.stdin)["rooms"]
assert not rooms.get("invite"), rooms["invite"]
found=[(r,e) for r,d in rooms["join"].items() for e in d["timeline"]["events"] if "net.hive.honeycomb.bridge_alert" in e["content"]]
rules=[e["content"]["join_rule"] for d in rooms["join"].values() for e in d["state"]["events"]+d["timeline"]["events"] if e["type"]=="m.room.join_rules"]
assert all(e["sender"]=="@honeycomb-service:honeycomb.test" for _,e in found), found
assert rules[-1]=="invite", rules
print(len(found), len({r for r,_ in found}))'; }
  got=$(alerts); [ "$got" = "1 1" ] || fail "the alert didn't arrive: $got"
  api -X POST "$B/api/alerts/test" -d '{}' | grep -q '"ok":true' || fail "the second test alert failed"
  got=$(alerts); [ "$got" = "2 1" ] || fail "the second alert isn't in the same chat (messages, chats: $got)"
  api "$B/api/config/bridge-whatsapp" | grep -q 'bridge_status_notices: none' || fail "the bridge's bot reports lost logins too"

  step "Login flows come back through Honeycomb's login proxy"
  api "$B/api/bridges/whatsapp/provision/v3/login/flows" | grep -q '"flows"' || fail "no login flows"
  api "$B/api/bridges/whatsapp/provision/v3/whoami" | grep -q '"login_flows"' || fail "whoami failed"
  step "A portal user logs in to the bridge as themselves"
  api -X POST "$B/api/users" -d '{"username":"erin","password":"erin-password-1"}' | job_wait | tail -1 | grep -q succeeded || fail "creating erin failed"
  EJAR="$DATA.erin-cookies"
  curl -sS -b "$EJAR" -c "$EJAR" -H 'Content-Type: application/json' -X POST "$B/api/me/login" -d '{"username":"erin","password":"erin-password-1"}' | grep -q '"user"' || fail "erin can't sign in to the portal"
  curl -sS -b "$EJAR" "$B/api/me" | grep -q '"id":"whatsapp"' || fail "bridge missing from erin's page"
  curl -sS -b "$EJAR" "$B/api/me/bridges/whatsapp/provision/v3/whoami" | grep -q '"login_flows"' || fail "erin's whoami failed"

  step "The client API for apps, with a Matrix access token"
  curl -fsS "$B/_honeycomb/client/v1/info" | grep -q '"name":"honeycomb"' || fail "client info missing"
  curl -fsS "$B/.well-known/matrix/client" | grep -q '"net.hive.honeycomb":{"api":"https://matrix.honeycomb.test/_honeycomb/client/v1"}' || fail "Honeycomb missing from the client well-known"
  ETOKEN=$(ulogin "http://127.0.0.1:$SYNAPSE_PORT" erin erin-password-1 | python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')
  capi() { curl -sS -H "Authorization: Bearer $ETOKEN" -H 'Content-Type: application/json' "$@"; }
  curl -sS "$B/_honeycomb/client/v1/bridges" | grep -q M_MISSING_TOKEN || fail "client API without a token"
  curl -sS -H "Authorization: Bearer nope" "$B/_honeycomb/client/v1/bridges" | grep -q M_UNKNOWN_TOKEN || fail "client API took a bad token"
  CB=$(capi "$B/_honeycomb/client/v1/bridges"); echo "$CB"
  echo "$CB" | grep -q '"userId":"@erin:honeycomb.test"' && echo "$CB" | grep -q '"id":"whatsapp"' || fail "client bridge list wrong"
  capi "$B/_honeycomb/client/v1/bridges/whatsapp/provision/v3/whoami" | grep -q '"login_flows"' || fail "client whoami failed"
  capi "$B/_honeycomb/client/v1/bridges/whatsapp/provision/v3/debug" | grep -q "not a login route" || fail "client reached a non-login route"
  capi -X PUT -H 'If-None-Match: *' --data-binary sealed-bytes "$B/_honeycomb/client/v1/store/swarm/one" | grep -q '"tag"' || fail "app storage didn't take a file"
  capi "$B/_honeycomb/client/v1/store/swarm" | grep -q '"one":{"tag"' || fail "app storage doesn't list its file"

  step "A message to the bridge is answered, as an app would send it"
  MX="http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3"
  BROOM=$(capi -X POST "$MX/createRoom" -d '{"invite":["@whatsappbot:honeycomb.test"],"is_direct":true,"preset":"trusted_private_chat"}' | jq_py 'd["room_id"]')
  # heard <word>: the bot has said something with that word in the chat.
  heard() { capi "$MX/rooms/$BROOM/messages?dir=b&limit=20" | python3 -c '
import json,sys
sys.exit(not any(e["sender"] == "@whatsappbot:honeycomb.test" and sys.argv[1] in e.get("content", {}).get("body", "").lower() for e in json.load(sys.stdin)["chunk"]))' "$1"; }
  for _ in $(seq 60); do heard bridge && break; sleep 1; done
  heard bridge || fail "the bot didn't join and greet"
  capi -X PUT "$MX/rooms/$BROOM/send/m.room.message/help1" -d '{"msgtype":"m.text","body":"help"}' | grep -q event_id || fail "erin can't write to the bot"
  # Only the list of commands names logout.
  for _ in $(seq 60); do heard logout && break; sleep 1; done
  heard logout || { capi "$MX/rooms/$BROOM/messages?dir=b&limit=20"; fail "the bot didn't answer"; }

  step "AI tools: the code sandbox and web search"
  RUN='{"language":"python","code":"import pandas as pd\nt = pd.read_csv(\"a.csv\")\nt.to_excel(\"a.xlsx\")\nt.x.sum()","files":[{"name":"a.csv","data":"eAoxCjIK"}]}'
  capi -X POST "$B/_honeycomb/client/v1/sandbox/run" -d "$RUN" | grep -q M_UNRECOGNIZED || fail "code runs while the sandbox is off"
  for tool in sandbox internet browser search; do
    result=$(api -X POST "$B/api/tools/$tool/enable" -d '{}' | job_wait); echo "$result"
    [ "$(echo "$result" | tail -1)" = succeeded ] || { docker logs honeycomb-searxng 2>&1 | tail -30; fail "turning $tool on failed"; }
  done
  curl -sS "$B/_honeycomb/client/v1/info" | grep -q '"sandbox":1' || fail "info doesn't offer the sandbox"
  curl -sS "$B/_honeycomb/client/v1/info" | grep -q '"browser":1' || fail "info doesn't offer the browser"
  { capi -N --max-time 40 -X POST "$B/_honeycomb/client/v1/browser" 2>/dev/null || true; } | head -c 12 | grep -q '{"line":"' || fail "no line to the browser"
  docker ps --format '{{.Names}}' | grep -q honeycomb-browser- || fail "the person's browser isn't running"
  capi -X DELETE "$B/_honeycomb/client/v1/browser" | grep -q '{}' || fail "couldn't delete what the browser kept"
  [ -z "$(docker ps -aq --filter label=net.hive.honeycomb.browser)" ] || fail "a browser is left over"
  OUT=$(capi -X POST "$B/_honeycomb/client/v1/sandbox/run" -d "$RUN"); echo "$OUT" | head -c 300; echo
  [ "$(echo "$OUT" | jq_py '" ".join([d["output"].strip()] + [f["name"] for f in d["files"]])')" = "3 a.xlsx" ] || fail "the sandbox answered something else"
  [ -z "$(docker ps -aq --filter label=net.hive.honeycomb.sandbox)" ] || fail "a sandbox is left over"
  [ -z "$(sudo ls "$DATA/sandbox")" ] || fail "files from a run are left on disk"
  curl -sS "$B/_honeycomb/client/v1/info" | grep -q '"office":1' || fail "info doesn't offer work on documents"
  STEP='{"language":"bash","session":"integration-0123456789","code":"cat note 2>/dev/null; echo kept > note; echo x > outputs/x.txt"}'
  capi -X POST "$B/_honeycomb/client/v1/sandbox/run" -d "$STEP" | grep -q '"fresh":true' || fail "a new folder isn't new"
  capi -X POST "$B/_honeycomb/client/v1/sandbox/run" -d "$STEP" | grep -q '"output":"kept' || fail "the folder didn't last"
  curl -sS "$B/_honeycomb/client/v1/info" | grep -q '"internet":1' || fail "info doesn't offer internet for the sandbox"
  ONLINE='{"language":"bash","sites":["pypi.org"],"code":"for h in pypi.org example.com; do python -c \"import urllib.request as u; print(u.urlopen(\\\"https://$h\\\").status)\" 2>&1 | tail -1; done"}'
  OUT=$(capi -X POST "$B/_honeycomb/client/v1/sandbox/run" -d "$ONLINE"); echo "$OUT" | head -c 400; echo
  echo "$OUT" | grep -q '"output":"200.*403' && echo "$OUT" | grep -q '"refused":\["example.com"\]' || fail "a run with internet reached something else than it should"
  [ -z "$(docker network ls -q --filter label=net.hive.honeycomb.sandbox)$(docker ps -aq --filter label=net.hive.honeycomb.sandbox)" ] || fail "a way to the internet is left over"
  # What the search engines answer to a test machine varies, so only that it asked them.
  capi "$B/_honeycomb/client/v1/search?q=brisbane" | tee /dev/stderr | head -c 2000 | grep -q '"results":' || fail "search didn't answer"
  # A SearXNG the admin has already, as it comes and then set up for programs.
  SEARX=$(docker inspect -f '{{.Config.Image}}' honeycomb-searxng)
  OWN=$(mktemp)
  own_searx() {
    docker rm -f honeycomb-it-searx >/dev/null 2>&1 || true
    printf 'use_default_settings: true\nserver:\n  secret_key: only-a-test\n%b' "$1" > "$OWN"
    chmod 644 "$OWN"
    docker run -d --name honeycomb-it-searx --network honeycomb -e GRANIAN_HOST=0.0.0.0 -v "$OWN:/etc/searxng/settings.yml:ro" "$SEARX" >/dev/null
    for _ in $(seq 60); do docker exec honeycomb-it-searx wget -qO- http://127.0.0.1:8080/healthz >/dev/null 2>&1 && return; sleep 1; done
    docker logs honeycomb-it-searx; fail "the other SearXNG didn't start"
  }
  own_searx ''
  result=$(api -X POST "$B/api/tools/search/enable" -d '{"url":"honeycomb-it-searx:8080"}' | job_wait); echo "$result"
  echo "$result" | grep -q 'formats: \[html, json\]' || fail "no advice about a SearXNG that refuses"
  docker inspect honeycomb-searxng >/dev/null || fail "gave up its own SearXNG for one that doesn't work"
  own_searx 'search:\n  formats: [html, json]\n'
  result=$(api -X POST "$B/api/tools/search/enable" -d '{"url":"honeycomb-it-searx:8080"}' | job_wait); echo "$result"
  [ "$(echo "$result" | tail -1)" = succeeded ] || fail "didn't take the admin's own SearXNG"
  docker inspect honeycomb-searxng >/dev/null 2>&1 && fail "still runs its own SearXNG"
  api "$B/api/tools" | grep -q '"searchUrl":"http://honeycomb-it-searx:8080"' || fail "doesn't say which SearXNG it uses"
  capi "$B/_honeycomb/client/v1/search?q=brisbane" | grep -q '"results":' || fail "the admin's own SearXNG didn't answer"
  [ "$(api -X POST "$B/api/tools/search/enable" -d '{}' | job_wait | tail -1)" = succeeded ] || fail "couldn't go back to its own SearXNG"
  docker inspect honeycomb-searxng >/dev/null || fail "says it runs its own SearXNG, but doesn't"
  docker rm -f honeycomb-it-searx >/dev/null; rm -f "$OWN"
  curl -sS "$B/_honeycomb/client/v1/search?q=x" | grep -q M_MISSING_TOKEN || fail "search without a token"
  curl -sS -b "$EJAR" "$B/api/bridges/whatsapp/provision/v3/whoami" | grep -q "sign in first" || fail "portal user reached the admin login proxy"
  api "$B/api/bridges/whatsapp/provision/v1/bridge" | grep -q 'not a login route' || fail "proxy forwarded a non-login route"

  step "Settings that follow a person across Hive apps"
  ESET="http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3/user/%40erin%3Ahoneycomb.test/account_data/net.hive.settings.shared"
  esess() { curl -sS -b "$EJAR" -H 'Content-Type: application/json' "$@"; }
  esess "$B/api/me/settings" | grep -q '"synced":true,"theme":""' || fail "settings before any were stored"
  # As another app would, with a setting Honeycomb doesn't know.
  capi -X PUT "$ESET" -d '{"version":1,"entries":{"theme":{"value":"light","at":1000,"by":"aaaaaaaa"},"later":{"value":[1],"at":1000,"by":"aaaaaaaa"}}}' | grep -q '^{}$' || fail "storing settings failed"
  esess "$B/api/me/settings" | grep -q '"theme":"light"' || fail "another app's theme not picked up"
  esess -X POST "$B/api/me/settings/theme" -d '{"theme":"dark"}' | grep -q '"synced":true' || fail "theme not saved"
  esess -X POST "$B/api/me/settings/theme" -d '{"theme":"pink"}' | grep -q error || fail "took a theme that doesn't exist"
  capi "$ESET" | python3 -c '
import json,sys
e=json.load(sys.stdin)["entries"]
assert e["theme"]["value"] == "dark" and e["theme"]["at"] > 1000, e
assert e["later"] == {"value":[1],"at":1000,"by":"aaaaaaaa"}, e
' || fail "the stored settings are wrong"

  step "The bot avatar is uploaded locally, not fetched from maunium.net"
  api "$B/api/config/bridge-whatsapp" | grep -q 'avatar: mxc://honeycomb.test/' || fail "bot avatar isn't local"

  step "Simple settings form"
  api "$B/api/bridges/whatsapp/settings" | python3 -c '
import json,sys
r=json.load(sys.stdin); paths={o["path"] for o in r["options"]}
assert {"backfill.enabled","network.history_sync.request_full_sync"} <= paths, paths
assert r["values"]["backfill.enabled"] is True, r["values"]
' || fail "settings form wrong"
  api -X POST "$B/api/bridges/whatsapp/settings" -d '{"values":{"backfill.enabled":"yes"}}' | job_wait | tail -1 | grep -q failed || fail "bad value accepted"
  result=$(api -X POST "$B/api/bridges/whatsapp/settings" -d '{"values":{"backfill.max_initial_messages":120,"network.call_start_notices":false}}' | job_wait)
  echo "$result"; ok "$result" || fail "settings form apply failed"
  api "$B/api/bridges/whatsapp/settings" | grep -q '"backfill.max_initial_messages":120' || fail "setting not saved"

  BCFG=$(api "$B/api/config/bridge-whatsapp" | python3 -c 'import json,sys; print(json.load(sys.stdin)["yaml"])')

  step "Bridge guard rails"
  RENAMED=$(echo "$BCFG" | sed 's/^  username_template: .*/  username_template: wa_{{.}}/')
  [ "$RENAMED" != "$BCFG" ] || fail "RENAMED: the test edit matched nothing"
  api -X POST "$B/api/config/bridge-whatsapp/validate" -d "$(payload "$RENAMED" x)" | grep -q 'username_template must stay' || fail "prefix change allowed"

  step "Applying a bridge override"
  GOODB=$(echo "$BCFG" | sed "s/^  command_prefix: .*/  command_prefix: '!whatsapp'/")
  [ "$GOODB" != "$BCFG" ] || fail "GOODB: the test edit matched nothing"
  result=$(api -X POST "$B/api/config/bridge-whatsapp/apply" -d "$(payload "$GOODB" 'longer prefix')" | job_wait)
  echo "$result"; ok "$result" || fail "bridge apply failed"

  step "A bridge config that breaks the bridge is rolled back"
  BROKENB=$(echo "$GOODB" | sed 's/@honeycomb-postgres\//@no-such-db\//')
  [ "$BROKENB" != "$GOODB" ] || fail "BROKENB: the test edit matched nothing"
  result=$(api -X POST "$B/api/config/bridge-whatsapp/apply" -d "$(payload "$BROKENB" 'break it')" | job_wait)
  echo "$result"
  [ "$(echo "$result" | tail -1)" = failed ] || fail "broken bridge config should fail"
  echo "$result" | grep -q "Rolled back" || fail "no bridge rollback"
  api "$B/api/bridges" | grep -q '"health":"healthy"' || fail "bridge down after rollback"

  step "A second WhatsApp instance gets its own user prefix"
  result=$(api -X POST "$B/api/bridges" -d '{"type":"whatsapp","id":"whatsappwork"}' | job_wait)
  echo "$result"; ok "$result" || fail "second instance failed"
  api "$B/api/bridges" | python3 -c '
import json,sys
b={x["id"]:x for x in json.load(sys.stdin)["bridges"]}["whatsappwork"]
assert b["health"]=="healthy" and b["prefix"]=="whatsappwork_", b
' || fail "second instance wrong"

  step "Removing it, with its data"
  result=$(api -X POST "$B/api/bridges/whatsappwork/remove" -d '{"deleteData":true}' | job_wait)
  echo "$result"; ok "$result" || fail "remove failed"
  docker inspect honeycomb-bridge-whatsappwork >/dev/null 2>&1 && fail "container still there"
  grep -q "whatsappwork" "$DATA/synapse/homeserver.yaml" 2>/dev/null && fail "registration still listed"

  step "Turning the first bridge off and on"
  result=$(api -X POST "$B/api/bridges/whatsapp/disable" -d '{}' | job_wait); ok "$result" || fail "disable failed"
  result=$(api -X POST "$B/api/bridges/whatsapp/enable" -d '{}' | job_wait); ok "$result" || fail "enable failed"
  curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/versions" >/dev/null || fail "Synapse down"

  # monitored <expression on w (WhatsApp's row), d>: something from the live page.
  monitored() { api "$B/api/monitor" | python3 -c "import json,sys; d=json.load(sys.stdin); w=[s for s in d['services'] if s.get('bridge')=='whatsapp'][0]; print($1)"; }
  bridge_db() { docker exec honeycomb-postgres sh -c "psql -v ON_ERROR_STOP=1 -U \"\$POSTGRES_USER\" -d bridge_whatsapp -Atc \"$1\""; }

  step "Rebuilding the bridge keeps its data and repairs what's around it"
  bridge_db "CREATE TABLE kept (x int); INSERT INTO kept VALUES (42)" >/dev/null || fail "can't write to the bridge's database"
  OLDID=$(docker inspect -f '{{.Id}}' honeycomb-bridge-whatsapp)
  docker rm -f honeycomb-bridge-whatsapp >/dev/null
  sudo sh -c "echo 'id: broken' > '$DATA/synapse/appservices/whatsapp.yaml'"
  result=$(api -X POST "$B/api/bridges/whatsapp/rebuild" -d '{}' | job_wait)
  echo "$result"; ok "$result" || fail "rebuild failed"
  echo "$result" | grep -q "registration of whatsapp was wrong" || fail "the registration wasn't repaired"
  [ "$(docker inspect -f '{{.Id}}' honeycomb-bridge-whatsapp)" != "$OLDID" ] || fail "the container is the old one"
  [ "$(bridge_db 'SELECT x FROM kept')" = 42 ] || fail "the rebuild lost the bridge's data"

  step "The live page, and restarting a bridge that hangs"
  for _ in $(seq 1 12); do [ "$(monitored 'len(w["points"]) > 1')" = True ] && break; sleep 5; done
  monitored 'w["status"], w["points"][-1]'
  monitored 'w["status"] == "ok" and w["points"][-1][2] > 1e6 and d["cores"] > 0' | grep -qx True || fail "the live numbers are wrong"
  monitored '[e["kind"] for e in d["events"]]' | grep -q rebuilt || fail "the rebuild isn't in the log"
  # It still runs, but doesn't answer any more.
  sudo kill -STOP "$(docker inspect -f '{{.State.Pid}}' honeycomb-bridge-whatsapp)"
  for _ in $(seq 1 60); do [ "$(monitored 'w["restarts"], w["status"]')" = "1 ok" ] && break; sleep 5; done
  monitored 'w["restarts"], w["status"], d["events"][0]["kind"]' | tee /dev/stderr | grep -qx "1 ok restarted" || fail "the hung bridge wasn't restarted"
fi

if [ "${SKIP_MAS:-0}" != 1 ]; then
  MAS_PORT=${HC_MAS_PORT:-18090}
  okj() { [ "$(echo "$1" | tail -1)" = succeeded ]; }
  login() { curl -sS -H 'Content-Type: application/json' -X POST "$1/_matrix/client/v3/login" -d "{\"type\":\"m.login.password\",\"identifier\":{\"type\":\"m.id.user\",\"user\":\"alice\"},\"password\":\"$2\"}"; }
  token() { python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])'; }
  whoami() { curl -sS -H "Authorization: Bearer $1" "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v3/account/whoami"; }

  step "A Synapse account signed in before the move to MAS"
  docker exec honeycomb-synapse register_new_matrix_user -u alice -p alice-password-1 -a -c /data/homeserver.yaml http://localhost:8008 >/dev/null
  OLD=$(login "http://127.0.0.1:$SYNAPSE_PORT" alice-password-1 | token)
  whoami "$OLD" | grep -q '@alice:honeycomb.test' || fail "no Synapse session before MAS"

  step "What an imported server can bring: its own provider, a phone number, links to an earlier MAS"
  synsql() { docker exec honeycomb-postgres psql -U synapse -d synapse -At -v ON_ERROR_STOP=1 -c "$1"; }
  OIDC=$(api "$B/api/config/synapse" | python3 -c '
import json,sys
print(json.load(sys.stdin)["yaml"])
print("""enable_3pid_changes: true
password_config: {enabled: true}
oidc_providers:
  - {idp_id: authentik, idp_name: Old Authentik, issuer: "https://sso.honeycomb.test/application/o/old/", client_id: old, client_secret: old-secret, scopes: [openid, profile, email], discover: false, authorization_endpoint: "https://sso.honeycomb.test/a", token_endpoint: "https://sso.honeycomb.test/t", userinfo_endpoint: "https://sso.honeycomb.test/u", user_profile_method: userinfo_endpoint, user_mapping_provider: {config: {localpart_template: "{{ user.preferred_username }}"}}}""")')
  result=$(api -X POST "$B/api/config/synapse/apply" -d "$(payload "$OIDC" 'old provider')" | job_wait)
  okj "$result" || { echo "$result"; fail "Synapse didn't take its own provider"; }
  synsql "INSERT INTO user_threepids (user_id, medium, address, validated_at, added_at) VALUES ('@alice:honeycomb.test', 'msisdn', '61400000000', 1, 1)" >/dev/null
  synsql "INSERT INTO user_external_ids (auth_provider, external_id, user_id) VALUES ('oidc-authentik', 'alice-sub', '@alice:honeycomb.test'), ('oauth-delegated', '01JAAAAAAAAAAAAAAAAAAAAAAA', '@alice:honeycomb.test')" >/dev/null
  AUTH="{\"publicUrl\":\"https://auth.honeycomb.test/\",\"passwords\":true,\"hostPort\":$MAS_PORT,\"providers\":[]}"

  step "Moving without that provider is refused, and says why"
  result=$(api -X POST "$B/api/auth/enable" -d "$AUTH" | job_wait); echo "$result"
  okj "$result" && fail "linked accounts would have been lost"
  echo "$result" | grep -q "error:.*oidc-authentik" || fail "the reason is hidden"
  whoami "$OLD" | grep -q '@alice:honeycomb.test' || fail "Synapse down after a refused move"

  step "Moving sign-in to MAS (accounts are copied with syn2mas)"
  IMPORTED=$(api "$B/api/auth" | python3 -c '
import json,sys
a=json.load(sys.stdin); p=a["providers"]
assert len(p)==1 and p[0]["synapseIdpId"]=="oidc-authentik" and a["hasSecret"][p[0]["id"]] and p[0]["id"] in a["imported"], a
print(json.dumps(p))') || fail "Synapse's provider isn't on the Sign-in page"
  result=$(api -X POST "$B/api/auth/enable" -d "${AUTH/\"providers\":\[\]/\"providers\":$IMPORTED}" | job_wait)
  echo "$result"; okj "$result" || fail "moving to MAS failed"
  [ "$(docker exec honeycomb-postgres psql -U synapse -d mas -At -c "SELECT count(*) FROM upstream_oauth_links WHERE subject = 'alice-sub' AND user_id IS NOT NULL")" = 1 ] || fail "alice's link to the provider was lost"
  sudo -n test -e "$DATA/mas/.syn2mas.yaml" 2>/dev/null && fail "syn2mas's config was left behind"
  api "$B/api/services" | python3 -c '
import json,sys
m={x["name"]:x for x in json.load(sys.stdin)["services"]}["mas"]
assert m["state"]=="running" and m["health"]=="healthy", m
' || fail "MAS not healthy on the dashboard"

  step "The old session survives, and passwords now go through MAS"
  whoami "$OLD" | grep -q '@alice:honeycomb.test' || fail "old session lost in the move"
  NEW=$(login "http://127.0.0.1:$MAS_PORT" alice-password-1 | token)
  whoami "$NEW" | grep -q '@alice:honeycomb.test' || fail "password login through MAS failed"
  curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/v1/auth_metadata" | grep -q '"issuer":"https://auth.honeycomb.test/"' || fail "Synapse doesn't point clients at MAS"
  if [ "${SKIP_BRIDGES:-0}" != 1 ]; then
    api "$B/api/bridges" | grep -q '"health":"healthy"' || fail "bridge unhealthy under MAS"
  fi

  api "$B/api/state" | grep -q '"portalClosed":true' || fail "the sign-in page still offers Matrix passwords under MAS"

  step "Adding and removing a sign-in provider"
  WITH=$(echo "$AUTH" | sed 's#"providers":\[\]#"providers":[{"enabled":true,"name":"Authentik","issuer":"https://sso.honeycomb.test/application/o/matrix/","clientId":"matrix","clientSecret":"s3cret"}]#')
  result=$(api -X PUT "$B/api/auth" -d "$WITH" | job_wait); okj "$result" || fail "adding a provider failed"
  curl -fsS "http://127.0.0.1:$MAS_PORT/login" | grep -q Authentik || fail "provider not on MAS's sign-in page"
  api "$B/api/auth" | grep -q '"clientSecret"' && fail "client secret sent to the browser"
  result=$(api -X PUT "$B/api/auth" -d "$AUTH" | job_wait); okj "$result" || fail "removing the provider failed"
  curl -fsS "http://127.0.0.1:$MAS_PORT/login" | grep -q Authentik && fail "removed provider still offered"

  step "MAS guard rails and rollback"
  MCFG=$(api "$B/api/config/mas" | python3 -c 'import json,sys; print(json.load(sys.stdin)["yaml"])')
  BADM=$(echo "$MCFG" | sed 's/^  secret: .*/  secret: changed/')
  [ "$BADM" != "$MCFG" ] || fail "BADM: the test edit matched nothing"
  api -X POST "$B/api/config/mas/validate" -d "$(payload "$BADM" x)" | grep -q 'matrix must stay' || fail "MAS secret change allowed"
  BROKENM="$MCFG
policy:
  wasm_module: /nonexistent/policy.wasm"
  result=$(api -X POST "$B/api/config/mas/apply" -d "$(payload "$BROKENM" 'break MAS')" | job_wait)
  echo "$result"
  [ "$(echo "$result" | tail -1)" = failed ] || fail "broken MAS config should fail"
  echo "$result" | grep -q "Rolled back" || fail "no MAS rollback"
  NEW=$(login "http://127.0.0.1:$MAS_PORT" alice-password-1 | token)
  whoami "$NEW" | grep -q '@alice:honeycomb.test' || fail "MAS login broken after rollback"

  step "AI access: keys made before MAS still work, and MAS issues new sessions"
  aitool "$KEY" list_chats '{}' | grep -q "Dinner plans" || fail "dave's key stopped working after the move"
  dapi -X POST "$B/api/me/ai/reconnect" -d '{}' | grep -q '"ok":true' || fail "MAS didn't issue a new AI session"
  dapi "$B/api/me/ai" | grep -q '"connected":true' || fail "AI access isn't connected under MAS"
  dapi "$B/api/me" | grep -q '"name":"Honeycomb AI access"' || fail "the AI session has no name in dave's devices"
  aitool "$KEY" read_messages "{\"chat_id\":\"$ROOM\"}" | grep -q "Laksa on Friday" || fail "message not read under MAS"
  dapi -X POST "$B/api/me/ai/keys/$(dapi "$B/api/me/ai" | jq_py 'd["keys"][0]["id"]')/delete" -d '{}' | grep -q '"ok":true' || fail "deleting the key failed"
  aitool "$KEY" list_chats '{}' | grep -q "Dinner plans" && fail "a deleted key still works"
  # That was the last key, so its session ended. The next key needs a new one
  # from MAS; Reconnect above left the old one alone, since it still worked.
  made=$(dapi -X POST "$B/api/me/ai/keys" -d '{"name":"After MAS","canSend":true}'); KEY=$(echo "$made" | jq_py 'd.get("key", "")')
  [ -n "$KEY" ] || fail "no key under MAS: $made"
  got=$(aitool "$KEY" list_chats '{}'); echo "$got" | grep -q "Dinner plans" || fail "a key made under MAS doesn't work: $got"
  aitool "$KEY" send_message "{\"chat_id\":\"$ROOM\",\"text\":\"Sent under MAS\"}" | grep -q '"isError":true' && fail "sending under MAS failed"
  mine=$(dapi "$B/api/me/ai"); echo "$mine" | grep -q '"connected":true' || fail "AI access isn't connected with a session from MAS: $mine"

  if [ "${SKIP_BRIDGES:-0}" != 1 ]; then
    step "Bridge alerts still arrive under MAS"
    api -X POST "$B/api/alerts/test" -d '{}' | grep -q '"ok":true' || fail "the test alert failed under MAS"
    got=$(alerts); [ "$got" = "3 1" ] || fail "the alert didn't arrive under MAS (messages, chats: $got)"
  fi

  step "Users through MAS"
  result=$(api -X POST "$B/api/users" -d '{"username":"carol","password":"carol-password-1"}' | job_wait); echo "$result"
  okj "$result" || fail "creating carol in MAS failed"
  ulogin "http://127.0.0.1:$MAS_PORT" carol carol-password-1 | grep -q access_token || fail "carol can't sign in through MAS"
  MUSERS=$(api "$B/api/users"); echo "$MUSERS" | head -c 600; echo
  echo "$MUSERS" | grep -q '"@carol:honeycomb.test"' || fail "carol not listed under MAS"
  api "$B/api/users" | grep -q '"mas":true' || fail "users page doesn't know about MAS"
  result=$(api -X POST "$B/api/users/%40carol%3Ahoneycomb.test/change" -d '{"action":"password","password":"carol-password-2"}' | job_wait)
  okj "$result" || fail "MAS password change failed"
  ulogin "http://127.0.0.1:$MAS_PORT" carol carol-password-2 | grep -q access_token || fail "new MAS password doesn't work"
  result=$(api -X POST "$B/api/users/%40carol%3Ahoneycomb.test/change" -d '{"action":"deactivate"}' | job_wait)
  okj "$result" || fail "MAS deactivate failed"
  ulogin "http://127.0.0.1:$MAS_PORT" carol carol-password-2 | grep -q access_token && fail "locked MAS user can sign in"
  api -X POST "$B/api/invites" -d '{"days":1}' | grep -q '"token"' || fail "MAS invite failed"
fi

step "Push: Firebase key, Sygnal and the test button"
KEYDIR=$(mktemp -d)
openssl genrsa -out "$KEYDIR/k.pem" 2048 2>/dev/null
python3 - "$KEYDIR/k.pem" > "$KEYDIR/key.json" <<'PY'
import json, sys
key = open(sys.argv[1]).read()
sa = {"type": "service_account", "project_id": "honeycomb-it", "private_key_id": "x", "private_key": key,
      "client_email": "sygnal@honeycomb-it.iam.gserviceaccount.com", "client_id": "1", "token_uri": "https://oauth2.googleapis.com/token"}
print(json.dumps({"key": json.dumps(sa)}))
PY
api -X POST "$B/api/push/key" -d '{"key":"{\"type\":\"authorized_user\"}"}' | grep -q "isn't a service account key" || fail "wrong key type accepted"
result=$(api -X POST "$B/api/push/key" -d @"$KEYDIR/key.json" | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "key upload failed"
api "$B/api/push" | grep -q '"projectId":"honeycomb-it"' || fail "project not read from the key"
api "$B/api/push" | grep -q "PRIVATE KEY" && fail "key sent back to the browser"
result=$(api -X POST "$B/api/push/enable" -d '{}' | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "Sygnal didn't start"

step "Ports follow the server address, and a taken one puts everything back"
docker port honeycomb-sygnal | grep -q 5005 || fail "Sygnal's port isn't open"
result=$(proxy_address ""); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "clearing the address failed"
{ docker port honeycomb-synapse; docker port honeycomb-sygnal; } | grep . && fail "ports still open without an address"
docker run -d --name honeycomb-it-squatter -p 5005:5005 --entrypoint sleep "$(image synapse)" 600 >/dev/null
result=$(proxy_address 127.0.0.1); echo "$result"
echo "$result" | grep -q "rolled back" || fail "a taken port wasn't noticed"
docker port honeycomb-synapse | grep . && fail "Synapse's port stayed open after the rollback"
[ "$(docker inspect -f '{{.State.Running}}' honeycomb-synapse honeycomb-sygnal | sort -u)" = true ] || fail "services down after the rollback"
api "$B/api/settings" | jq_py 'd["proxy"]["upstream"] == ""' | grep -q True || fail "the address stayed after the rollback"
docker rm -f honeycomb-it-squatter >/dev/null
result=$(proxy_address 127.0.0.1); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "setting the address again failed"
docker port honeycomb-sygnal | grep -q 5005 || fail "Sygnal's port didn't open again"
api "$B/api/push" | grep -q '"health":"healthy"' || fail "Sygnal not healthy"
# The made-up key can't get a Google token, but the test must reach Sygnal.
api -X POST "$B/api/push/test" -d '{}' | grep -q 'Sygnal answered' || fail "test push didn't reach Sygnal"
api "$B/api/proxy/caddy" | grep -q "/_matrix/push/" || fail "no push route in the Caddyfile"
result=$(api -X POST "$B/api/push/disable" -d '{}' | job_wait)
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "turning push off failed"
docker inspect honeycomb-sygnal >/dev/null 2>&1 && fail "Sygnal still running"

step "Calls: LiveKit, lk-jwt-service and what Synapse advertises"
result=$(api -X PUT "$B/api/calls" -d '{"publicUrl":"https://rtc.honeycomb.test/","hostPort":0,"authHostPort":0,"tcpPort":17881,"udpPort":17882,"nodeIp":"127.0.0.1"}' | job_wait)
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "saving call settings failed"
out=$(api -X PUT "$B/api/calls" -d '{"publicUrl":"http://rtc.honeycomb.test/","tcpPort":17881,"udpPort":17882}'); echo "$out"
res=$(echo "$out" | job_wait); echo "$res"
echo "$res" | grep -q "should look like https://rtc" || fail "http calls address accepted"
result=$(api -X POST "$B/api/calls/enable" -d '{}' | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "calls didn't start"
api "$B/api/calls" | grep -q '"livekitHealth":"healthy"' || fail "LiveKit not healthy"
api "$B/api/calls" | grep -q '"authHealth":"healthy"' || fail "lk-jwt-service not healthy"
api "$B/api/calls" | grep -q "api_secret\|APISecret" && fail "call secrets sent to the browser"
tests=$(api -X POST "$B/api/calls/test" -d '{}'); echo "$tests"
echo "$tests" | python3 -c 'import json,sys; t=json.load(sys.stdin); bad=[x["name"] for x in t if not x["ok"]]; sys.exit(1 if bad else 0)' || fail "calls self-test failed"
docker port honeycomb-livekit | grep -q "17882/udp" || fail "UDP media port not published"

step "Calls through caddy-l4: LiveKit gives up its media ports"
# media_proxy <true|false>: the outcome of the job is the last line.
media_proxy() { api -X PUT "$B/api/calls" -d "{\"publicUrl\":\"https://rtc.honeycomb.test/\",\"hostPort\":0,\"authHostPort\":0,\"tcpPort\":17881,\"udpPort\":17882,\"nodeIp\":\"127.0.0.1\",\"mediaProxy\":$1}" | job_wait; }
result=$(proxy_address ""); [ "$(echo "$result" | tail -1)" = succeeded ] || fail "clearing the address failed: $result"
result=$(media_proxy true); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "sending calls through Caddy failed"
docker port honeycomb-livekit | grep . && fail "LiveKit still holds ports Caddy needs"
api "$B/api/proxy/caddy" | grep -q "proxy udp/honeycomb-livekit:17882" || fail "no layer4 block in the Caddyfile"
result=$(media_proxy false); [ "$(echo "$result" | tail -1)" = succeeded ] || fail "turning it off failed: $result"
docker port honeycomb-livekit | grep -q "17882/udp" || fail "the media port didn't open again"
result=$(proxy_address 127.0.0.1); [ "$(echo "$result" | tail -1)" = succeeded ] || fail "setting the address failed: $result"

curl -fsS "$B/.well-known/matrix/client" | grep -q '"org.matrix.msc4143.rtc_foci":\[{"livekit_service_url":"https://rtc.honeycomb.test/livekit/jwt","type":"livekit"}\]' || fail "rtc_foci missing from well-known"
grep -q "msc4512_enabled: true" "$DATA/synapse/homeserver.yaml" 2>/dev/null || sudo grep -q "msc4512_enabled: true" "$DATA/synapse/homeserver.yaml" || fail "Synapse has no MatrixRTC settings"
api "$B/api/proxy/caddy" | grep -q "handle_path /livekit/jwt/\*" || fail "no calls block in the Caddyfile"
step "Calls: a LiveKit config that doesn't start is rolled back"
LK=$(api "$B/api/config/livekit" | python3 -c 'import json,sys; print(json.load(sys.stdin)["yaml"])')
api -X POST "$B/api/config/livekit/validate" -d "$(payload "$(echo "$LK" | sed 's/^port: .*/port: 9999/')" x)" | grep -q '"ok":false' || fail "LiveKit port change passed validation"
BROKEN=$(echo "$LK" | sed 's/- 0.0.0.0/- 10.255.255.1/')
result=$(api -X POST "$B/api/config/livekit/apply" -d "$(payload "$BROKEN" 'break livekit')" | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = failed ] || fail "broken LiveKit config should fail"
echo "$result" | grep -q "Rolled back" || fail "LiveKit not rolled back"
result=$(api -X POST "$B/api/calls/disable" -d '{}' | job_wait)
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "turning calls off failed"
docker inspect honeycomb-livekit >/dev/null 2>&1 && fail "LiveKit still running"
curl -fsS "$B/.well-known/matrix/client" | grep -q rtc_foci && fail "rtc_foci still in well-known"

# HC_PAGES=1 needs Node with Playwright and a browser (see tests/pages.cjs).
if [ "${HC_PAGES:-0}" = 1 ]; then
  step "Every page of the web UI opens, on a desktop and on a phone"
  node "$(dirname "${BASH_SOURCE[0]}")/pages.cjs" "$B" integration-test-pw || fail "a page is broken"
fi

step "Backups: settings, back up now, the list"
api -X PUT "$B/api/backups/settings" -d '{"folder":"relative","schedule":"daily","hour":3,"keep":2,"media":true}' | grep -q "full path" || fail "relative backup folder accepted"
api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":4,"keep":2,"media":true}' | grep -q '"keep":2' || fail "backup settings not saved"
api -X POST "$B/api/restore" -d '{"folder":"/tmp","name":"x"}' | grep -q "already installed" || fail "restore allowed over an installed Honeycomb"
api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":4,"keep":2,"media":true,"newPassword":"short"}' | grep -q "at least" || fail "short backup password accepted"
for i in 1 2 3; do
  # The last one, which gets restored, is encrypted.
  [ $i = 3 ] && { api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":4,"keep":2,"media":true,"newPassword":"backup-password-1"}' | grep -q '"password":true' || fail "backup password not saved"; }
  result=$(api -X POST "$B/api/backups/run" -d '{}' | job_wait); echo "$result" | tail -4
  [ "$(echo "$result" | tail -1)" = succeeded ] || fail "backup failed"
  sleep 1
done
BK=$(api "$B/api/backups"); echo "$BK" | head -c 600; echo
echo "$BK" | python3 -c '
import json,sys
d=json.load(sys.stdin); b=d["backups"]
assert len(b)==2, "keep=2 should leave two backups, found %d" % len(b)
assert "synapse" in b[0]["databases"], b[0]
assert b[0]["encrypted"] and not b[1]["encrypted"] and d["password"], d
assert b[0]["media"] and b[0]["bytes"] > 0, b[0]
assert d["settings"]["lastRun"] and not d["settings"]["lastError"], d["settings"]' || fail "backup list wrong"
NAME=$(echo "$BK" | jq_py 'd["backups"][0]["name"]')
DBS=$(echo "$BK" | jq_py '" ".join(d["backups"][0]["databases"])')
USERS_BEFORE=$(api "$B/api/users" | jq_py 'sorted(u["id"] for u in d["users"])')
echo "$BK" | grep -q backup-password-1 && fail "the backup password is shown"
[ "$(sudo stat -c %a "$DATA/backups/$NAME" "$DATA/backups/$(echo "$BK" | jq_py 'd["backups"][1]["name"]')" | sort -u)" = 700 ] || fail "others can open the backups"
sudo ls "$DATA/backups/$NAME/data.tar.gz.age" "$DATA/backups/$NAME/media.tar.age" "$DATA/backups/$NAME/store.tar.age" "$DATA/backups/$NAME/postgres/synapse.dump.age" >/dev/null || fail "the backup isn't encrypted"
[ -z "$(sudo find "$DATA/backups/$NAME" -type f ! -name '*.age' ! -name manifest.json)" ] || fail "the encrypted backup has readable files"
KEY_BEFORE=$(sudo cat "$DATA/synapse/signing.key" 2>/dev/null || cat "$DATA/synapse/signing.key")
(sudo ls "$DATA/backups/$NAME" 2>/dev/null || ls "$DATA/backups/$NAME") | tr '\n' ' '; echo

step "Updates: everything is on the tested versions"
UP=$(api "$B/api/updates"); echo "$UP" | head -c 400; echo
echo "$UP" | python3 -c '
import json,sys
d=json.load(sys.stdin)
s={u["service"]:u["state"] for u in d["services"]}
assert s["synapse"]=="current", s
assert d["honeycomb"]["current"], d' || fail "updates list wrong"
result=$(api -X POST "$B/api/updates" -d '{"services":["synapse"]}' | job_wait)
echo "$result" | grep -q "no update for synapse" || fail "updating a current service should be refused"

step "Restore into a fresh Honeycomb (host folder found from its own mounts)"
docker rm -f honeycomb-it $(docker ps -aq --filter label=net.hive.honeycomb.managed) >/dev/null
DATA2=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-restore.XXXXXX")
docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" \
  -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -v "$DATA2:/data" "$IMAGE" >/dev/null
for _ in $(seq 1 60); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
docker logs honeycomb-it 2>&1 | grep -q "is $DATA2 on the host" || fail "host data folder not detected"
rm -f "$JAR"
TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"temporary-pw-123\"}" | grep -q '"ok":true' || fail "admin setup on the fresh Honeycomb failed"
api -X POST "$B/api/restore/list" -d "{\"folder\":\"$DATA/backups\"}" | grep -q -- "$NAME" || fail "backup not found from the setup page"
result=$(api -X POST "$B/api/restore" -d "{\"folder\":\"$DATA/backups\",\"name\":\"$NAME\",\"password\":\"not-the-password\"}" | job_wait)
echo "$result" | grep -q "backup password is wrong" || fail "a wrong backup password: $result"
RJOB=$(api -X POST "$B/api/restore" -d "{\"folder\":\"$DATA/backups\",\"name\":\"$NAME\",\"password\":\"backup-password-1\"}")
echo "$RJOB" | grep -q '"job"' || fail "restore didn't start: $RJOB"
# The backup's admin password takes over part-way, which ends this session.
RID=$(echo "$RJOB" | jq_py 'd["job"]["id"]')
for _ in $(seq 1 200); do
  api "$B/api/state" | grep -q '"authenticated":false' && break
  api "$B/api/jobs/$RID" | grep -q '"state":"failed"' && { echo "$RJOB" | job_wait; fail "restore failed early"; }
  sleep 3
done
api -X POST "$B/api/login" -d '{"password":"temporary-pw-123"}' | grep -q '"ok":true' && fail "the temporary admin password still works"
api -X POST "$B/api/login" -d '{"password":"integration-test-pw"}' | grep -q '"ok":true' || fail "the backup's admin password doesn't work"
result=$(echo "$RJOB" | job_wait); echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "restore failed"
api "$B/api/state" | grep -q '"setupComplete":true' || fail "not installed after the restore"
[ "$(api "$B/api/users" | jq_py 'sorted(u["id"] for u in d["users"])')" = "$USERS_BEFORE" ] || fail "users differ after the restore"
[ "$(sudo cat "$DATA2/synapse/signing.key" 2>/dev/null || cat "$DATA2/synapse/signing.key")" = "$KEY_BEFORE" ] || fail "signing key differs"
[ -z "$(sudo ls "$DATA/store" 2>/dev/null)" ] || sudo grep -rq sealed-bytes "$DATA2/store" || fail "app storage didn't come back"
curl -fsS "http://127.0.0.1:$SYNAPSE_PORT/_matrix/client/versions" >/dev/null || fail "Synapse isn't answering"
for db in $DBS; do
  docker exec honeycomb-postgres psql -U synapse -d "$db" -Atc "select count(*) from information_schema.tables where table_schema='public'" | grep -qv '^0$' || fail "$db is empty"
done
api "$B/api/services" | python3 -c '
import json,sys
d=json.load(sys.stdin); d=d["services"] if isinstance(d,dict) else d
bad=[s["name"] for s in d if s.get("exists") and s.get("state")!="running"]
sys.exit("not running: %s" % bad if bad else 0)' || fail "services not running after the restore"

echo
echo "All integration checks passed."
