#!/usr/bin/env bash
# The assistant on real Docker: turning Swarm on, a person's page and chat,
# what must stay closed, a backup and restore, and turning it off. What the
# assistant itself does is tested in the swarm repository.
#
#   tests/swarm.sh honeycomb:test
#
# HC_SWARM_IMAGE runs another Swarm image, such as one built from a change.
set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/images.sh"

IMAGE=${1:-honeycomb:test}
PORT=${HC_PORT:-18080}
SYNAPSE_PORT=${HC_SYNAPSE_PORT:-18008}
DATA=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-swarm.XXXXXX")
DATA2=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-swarm2.XXXXXX")
NET=honeycomb-it
B="http://127.0.0.1:$PORT"
S="http://127.0.0.1:$SYNAPSE_PORT"
MATRIX="Host: matrix.honeycomb.test"
PAGE="$B/_honeycomb/swarm"
PW=integration-test-pw
root() { if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi; }

cleanup() {
  status=$?
  if [ "${HC_KEEP:-0}" = 1 ] && [ $status -eq 0 ]; then exit 0; fi
  if [ $status -ne 0 ]; then
    for c in honeycomb-it honeycomb-synapse honeycomb-swarm; do
      echo "::group::$c logs"; docker logs "$c" 2>&1 | tail -60 || true; echo "::endgroup::"
    done
  fi
  docker rm -f $(docker ps -aq --filter label=net.hive.honeycomb.managed) honeycomb-it honeycomb-it-proxy >/dev/null 2>&1 || true
  docker network rm "$NET" honeycomb >/dev/null 2>&1 || true
  root rm -rf "$DATA" "$DATA2" "$DATA".* || true
  exit $status
}
trap cleanup EXIT

step() { echo; echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
api() { curl -sS -b "$DATA.admin" -c "$DATA.admin" -H 'Content-Type: application/json' "$@"; }
bob() { curl -sS -b "$DATA.bob" -c "$DATA.bob" -H 'Content-Type: application/json' "$@"; }
jq_py() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
# job <want> <curl args…>: runs a job, prints its log and checks how it ended.
job() {
  local want=$1 id out; shift
  out=$(api "$@")
  id=$(echo "$out" | jq_py 'd["job"]["id"]') || fail "no job: $out"
  for _ in $(seq 1 300); do
    out=$(api "$B/api/jobs/$id")
    [ "$(echo "$out" | jq_py 'd["state"]')" != running ] && break
    sleep 1
  done
  echo "$out" | jq_py '"\n".join("   " + l for l in (d["lines"] or []) + [d.get("error", "")[:600]])'
  [ "$(echo "$out" | jq_py 'd["state"]')" = "$want" ] || fail "expected the job to have $want"
}
run_honeycomb() { # <data folder>
  docker rm -f honeycomb-it >/dev/null 2>&1 || true
  docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" \
    -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -v "$1:/data" "$IMAGE" >/dev/null
  for _ in $(seq 1 60); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
  TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
  api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"$PW\"}" | grep -q '"ok":true' || fail "admin setup failed"
}
# page <path> [curl args…]: asks Swarm's page as a browser signed in to it would.
page() { local path=$1; shift; curl -sS -H "$MATRIX" -H "Cookie: swarm=${SESSION:-}; honeycomb=not-for-swarm" "$@" "$PAGE/$path"; }
page_code() { page "$1" -o /dev/null -w '%{http_code}'; }
open_page() {
  local link
  link=$(bob -X POST "$B/api/me/swarm/open" -d '{}' | jq_py 'd["url"]') || fail "no link to the page"
  [[ $link == https://matrix.honeycomb.test/_honeycomb/swarm/#t=* ]] || fail "wrong link: $link"
  SESSION=$(curl -sS -D - -o /dev/null -H "$MATRIX" -H 'Origin: https://matrix.honeycomb.test' -H 'Content-Type: application/json' \
    -d "{\"ticket\":\"${link#*#t=}\"}" "$PAGE/api/enter" | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: swarm=\([^;]*\);.*Secure.*/\1/p')
  [ -n "$SESSION" ] || fail "the link didn't open the page"
}

step "Installing"
docker network create "$NET" >/dev/null
docker run -d --name honeycomb-it-proxy --network "$NET" \
  -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e POST=1 -e ALLOW_START=1 -e ALLOW_STOP=1 -e ALLOW_RESTARTS=1 -e ALLOW_LOGS=1 -e DISABLE_IPV6=1 \
  -v /var/run/docker.sock:/var/run/docker.sock:ro --read-only --tmpfs /run \
  "$(proxy_image)" >/dev/null
if [ -n "${HC_SWARM_IMAGE:-}" ]; then
  printf 'swarm:\n  image: %s\n' "$HC_SWARM_IMAGE" | root tee "$DATA/honeycomb.yaml" >/dev/null
fi
run_honeycomb "$DATA"
api -X PUT "$B/api/backups/settings" -d '{"folder":"","schedule":"off","hour":3,"keep":7,"media":false}' >/dev/null
SYN=$(api "$B/api/settings" | jq_py 'json.dumps({**d["synapse"], "hostPort": '"$SYNAPSE_PORT"'})')
api -X PUT "$B/api/settings" -d "{\"serverName\":\"honeycomb.test\",\"publicBaseUrl\":\"https://matrix.honeycomb.test/\",\"synapse\":$SYN,\"proxy\":{\"kind\":\"caddy\",\"upstream\":\"127.0.0.1\"},\"host\":{\"uid\":991,\"gid\":991}}" >/dev/null
job succeeded -X POST "$B/api/install" -d '{}'
job succeeded -X POST "$B/api/users" -d '{"username":"bob","password":"bob-password-1"}'
job succeeded -X POST "$B/api/users" -d '{"username":"swarm","password":"beekeeper-1"}'
bob -X POST "$B/api/me/login" -d '{"username":"bob","password":"bob-password-1"}' | grep -q '"user"' || fail "bob can't sign in"
bob "$B/api/me/swarm" | grep -q '"enabled":false' || fail "the assistant is offered before it's on"
[ "$(page_code '')" = 404 ] || fail "the page answers while it's off"

step "It doesn't take somebody's account"
out=$(job failed -X PUT "$B/api/swarm" -d '{"enabled":true,"bot":"swarm"}'); echo "$out"
grep -q "somebody's account" <<<"$out" || fail "wrong error"
docker inspect honeycomb-swarm >/dev/null 2>&1 && fail "a container was left behind"

step "Turning it on"
job succeeded -X PUT "$B/api/swarm" -d '{"enabled":true,"bot":"helper"}'
api "$B/api/swarm" | grep -q '"health":"healthy"' || fail "Swarm isn't healthy"
api "$B/api/swarm" | grep -qi 'token\|secret\|"key"' && fail "secrets sent to the browser"
[ "$(docker inspect -f '{{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.Memory}}' honeycomb-swarm)" = "[ALL] [no-new-privileges] 1073741824" ] || fail "Swarm has more rights than it should"
docker port honeycomb-swarm | grep -q . && fail "Swarm has a port on the host"
api "$B/api/users" | jq_py 'sorted(u["id"] for u in d["users"])' | grep -q helper && fail "the assistant is listed as a person"
api "$B/api/services" | grep -q '"name":"swarm"' || fail "Swarm isn't on the Dashboard"

step "Bob's page, and the chat it starts"
SESSION=guess
[ "$(page_code 'api/state?since=')" = 401 ] || fail "the page opens for anyone"
page '' | grep -q '<title>Swarm</title>' || fail "no page"
open_page
page 'api/state?since=' | jq_py 'd["user"]' | grep -qx '@bob:honeycomb.test' || fail "not bob's page"
TOK=$(curl -sS -X POST "$S/_matrix/client/v3/login" -d '{"type":"m.login.password","identifier":{"type":"m.id.user","user":"bob"},"password":"bob-password-1"}' | jq_py 'd["access_token"]')
# Synapse gives the same first sync again for two minutes, unless something about it differs.
invited() { curl -sS -H "Authorization: Bearer $TOK" "$S/_matrix/client/v3/sync?timeout=$RANDOM" | jq_py '" ".join(d.get("rooms", {}).get("invite", {}))'; }
for _ in $(seq 1 30); do ROOM=$(invited); [ -n "$ROOM" ] && break; sleep 1; done
[ -n "$ROOM" ] || fail "the assistant didn't start a chat"
curl -sS -H "Authorization: Bearer $TOK" -X POST "$S/_matrix/client/v3/join/$ROOM" -d '{}' | grep -q room_id || fail "bob can't join"
# How many messages of a kind the assistant sent. What's in them, Swarm's own tests check with an app that can open them.
sent() { curl -sS -H "Authorization: Bearer $TOK" "$S/_matrix/client/v3/rooms/$ROOM/messages?dir=b&limit=50" | jq_py 'sum(e["sender"] == "@helper:honeycomb.test" and e["type"] == "'"$1"'" for e in d["chunk"])'; }
for _ in $(seq 1 30); do [ "$(sent m.room.encrypted)" -ge 1 ] && break; sleep 1; done
[ "$(sent m.room.encrypted)" = 1 ] || fail "the assistant doesn't say hello"
curl -sS -H "Authorization: Bearer $TOK" -X PUT "$S/_matrix/client/v3/rooms/$ROOM/send/m.room.message/1" -d '{"msgtype":"m.text","body":"What can you do?"}' | grep -q event_id || fail "bob can't write"
for _ in $(seq 1 30); do [ "$(sent m.room.encrypted)" -ge 2 ] && break; sleep 1; done
[ "$(sent m.room.encrypted)" = 2 ] || fail "no answer in the chat"
[ "$(sent m.room.message)" = 0 ] || fail "the assistant wrote without encryption"
docker logs honeycomb-swarm 2>&1 | grep -q "Ready for encrypted chats" || fail "no encryption keys"

step "What stays closed"
for h in "127.0.0.1:$PORT" honeycomb.honeycomb.test; do
  [ "$(curl -sS -o /dev/null -w '%{http_code}' -H "Host: $h" "$PAGE/")" = 404 ] || fail "the page answers at $h"
done
for p in "../../internal/ticket" "%2e%2e/%2e%2e/internal/ticket" "../internal/ticket"; do
  [ "$(curl -sS --path-as-is -o /dev/null -w '%{http_code}' -H "$MATRIX" -d '{"user":"@bob:honeycomb.test"}' "$PAGE/$p")" = 404 ] || fail "$p got through"
done
curl -sS -X POST "$B/api/me/swarm/open" -H 'Content-Type: application/json' -d '{}' | grep -q "sign in first" || fail "a link without signing in"
root test -e "$DATA/swarm/matrix" && fail "the chat's keys are on the disk"
root grep -rq "bob-password-1\|What can you do" "$DATA/swarm" && fail "readable chats on the disk"
out=$(job failed -X PUT "$B/api/swarm" -d '{"enabled":true,"bot":"other"}'); grep -q "stays helper" <<<"$out" || fail "the name could change: $out"

step "Signing out everywhere closes the page too"
bob -X POST "$B/api/logout-everywhere" -d '{}' >/dev/null
[ "$(page_code 'api/state?since=')" = 401 ] || fail "the page is still open"
bob -X POST "$B/api/me/login" -d '{"username":"bob","password":"bob-password-1"}' | grep -q '"user"' || fail "bob can't sign in again"

step "Updates and restarts don't lock anyone out"
out=$(curl -sS -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' -d '{}' "$B/_honeycomb/client/v1/swarm")
grep -q '"locked":false' <<<"$out" && grep -q '"theirs":true' <<<"$out" || fail "bob's app can't ask for the assistant: $out"
curl -sS "$B/_honeycomb/client/v1/info" | grep -q '"swarm":1' || fail "apps aren't told of it"
[ "$(curl -sS -o /dev/null -w '%{http_code}' "$B/api/swarm/keys")" = 403 ] || fail "anyone gets the keys"
open_page
ours() { page "api/$1" -H 'Origin: https://matrix.honeycomb.test' -H 'Content-Type: application/json' -d "$2"; }
# Nothing while Swarm is still starting: an error isn't an open assistant.
locked() { page 'api/state?since=' | jq_py 'd.get("locked", False) if "user" in d else ""'; }
opens() { for _ in $(seq 1 40); do [ "$(locked 2>/dev/null)" = False ] && return; sleep 1; done; fail "$1"; }
SECRET=a-secret-in-bobs-browser-0123456789
ID=$(ours lock/mine "{\"name\":\"Browser\",\"secret\":\"$SECRET\",\"code\":\"recovery-code-0123456789-abcdef\"}" | jq_py 'd["id"]') || fail "bob can't lock it to the browser"
opens "it's locked right away"
keys() { local admin; admin=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' honeycomb-swarm | sed -n 's/^SWARM_ADMIN_TOKEN=//p'); curl -sS -H "Authorization: Bearer $admin" "$B/api/swarm/keys" | jq_py 'len(d["keys"])'; }
held() { for _ in $(seq 1 60); do [ "$(keys 2>/dev/null)" = 1 ] && return; sleep 1; done; fail "$1"; }
held "Honeycomb doesn't hold the key"
root grep -rq "$SECRET" "$DATA/swarm" "$DATA/honeycomb.json" && fail "the key is on the disk"
docker restart honeycomb-swarm >/dev/null
opens "it's locked after Swarm restarted"
# A new Honeycomb gets it from the Swarm that's running, and gives it to the next one.
docker rm -f honeycomb-it >/dev/null
docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -v "$DATA:/data" "$IMAGE" >/dev/null
for _ in $(seq 1 60); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
held "a new Honeycomb wasn't given the key"
docker restart honeycomb-swarm >/dev/null
opens "it's locked after both restarted in turn"
# As after the machine was off. Without a chip it stays locked, until something of bob's opens it.
if [ ! -e /dev/tpmrm0 ]; then
  docker stop honeycomb-swarm >/dev/null
  docker restart honeycomb-it >/dev/null
  for _ in $(seq 1 60); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
  docker start honeycomb-swarm >/dev/null
  for _ in $(seq 1 60); do [ -n "$(locked 2>/dev/null)" ] && break; sleep 1; done
  sleep 5
  [ "$(locked)" = True ] || fail "it opened with nothing but the disk"
  ours lock/open "{\"id\":\"$ID\",\"secret\":\"$SECRET\"}" >/dev/null
  opens "bob's browser doesn't open it"
  held "Honeycomb doesn't hold the key again"
fi
api -X POST "$B/api/login" -d "{\"password\":\"$PW\"}" >/dev/null
bob -X POST "$B/api/me/login" -d '{"username":"bob","password":"bob-password-1"}' | grep -q '"user"' || fail "bob can't sign in to the new Honeycomb"

step "The home network, on and off"
job succeeded -X PUT "$B/api/swarm" -d '{"enabled":true,"homeNetwork":true}'
docker inspect -f '{{.Config.Env}}' honeycomb-swarm | grep -q SWARM_HOME_NETWORK=1 || fail "it isn't allowed"
job succeeded -X PUT "$B/api/swarm" -d '{"enabled":true,"homeNetwork":false}'
docker inspect -f '{{.Config.Env}}' honeycomb-swarm | grep -q SWARM_HOME_NETWORK && fail "it's still allowed"

step "Backup, and restore into a fresh Honeycomb"
job succeeded -X POST "$B/api/backups/run" -d '{}'
NAME=$(api "$B/api/backups" | jq_py 'd["backups"][0]["name"]')
root test -s "$DATA/backups/$NAME/swarm.tar" || fail "the backup leaves Swarm out"
root tar -tf "$DATA/backups/$NAME/swarm.tar" | grep -qx './identity' || fail "the backup leaves out who the assistant is"
root tar -tzf "$DATA/backups/$NAME/data.tar.gz" | grep -q '^\./swarm' && fail "Swarm's folder is packed twice"
root test -e "$DATA/swarm-copy" && fail "the copy was left behind"
docker rm -f $(docker ps -aq --filter label=net.hive.honeycomb.managed) >/dev/null
rm -f "$DATA.admin" "$DATA.bob"
run_honeycomb "$DATA2"
RID=$(api -X POST "$B/api/restore" -d "{\"folder\":\"$DATA/backups\",\"name\":\"$NAME\"}" | jq_py 'd["job"]["id"]')
# The backup's admin password takes over part-way, which ends this session.
for _ in $(seq 1 200); do
  api "$B/api/state" | grep -q '"authenticated":false' && api -X POST "$B/api/login" -d "{\"password\":\"$PW\"}" >/dev/null
  STATE=$(api "$B/api/jobs/$RID" | jq_py 'd.get("state", "")')
  [ "$STATE" = succeeded ] || [ "$STATE" = failed ] && break
  sleep 2
done
[ "$STATE" = succeeded ] || { api "$B/api/jobs/$RID"; fail "restore failed"; }
for _ in $(seq 1 60); do api "$B/api/swarm" | grep -q '"health":"healthy"' && break; sleep 2; done
bob -X POST "$B/api/me/login" -d '{"username":"bob","password":"bob-password-1"}' | grep -q '"user"' || fail "bob can't sign in after the restore"
open_page
ours lock/open "{\"id\":\"$ID\",\"secret\":\"$SECRET\"}" >/dev/null
page 'api/state?since=' | grep -qF "$ROOM" || fail "bob's assistant forgot its chat"
for _ in $(seq 1 30); do docker logs honeycomb-swarm 2>&1 | grep -q "Ready for encrypted chats" && break; sleep 1; done
docker logs honeycomb-swarm 2>&1 | grep -q "gets a new one" && fail "the assistant lost its identity"
docker logs honeycomb-swarm 2>&1 | grep -q "Ready for encrypted chats" || fail "no new keys after the restore"

step "A closed account"
job succeeded -X POST "$B/api/users/@bob:honeycomb.test/change" -d '{"action":"deactivate"}'
[ "$(page_code 'api/state?since=')" = 401 ] || fail "a closed account's page is still open"

step "Turning it off"
job succeeded -X PUT "$B/api/swarm" -d '{"enabled":false}'
docker inspect honeycomb-swarm >/dev/null 2>&1 && fail "Swarm still runs"
[ "$(page_code '')" = 404 ] || fail "the page still answers"
root test -e "$DATA2/synapse/appservices/swarm.yaml" && fail "Synapse still knows it"
out=$(job failed -X POST "$B/api/users" -d '{"username":"helper","password":"not-a-helper-1"}'); grep -q reserved <<<"$out" || fail "somebody can take the assistant's name: $out"
job succeeded -X PUT "$B/api/swarm" -d '{"enabled":true}'

echo
echo "Swarm checks passed."
