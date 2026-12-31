#!/usr/bin/env bash
# End-to-end import test: build an "old" server the usual docker way
# (Synapse + PostgreSQL + mautrix-whatsapp, each in its own container on its
# own network), then let a fresh Honeycomb import it and check that users,
# rooms, messages, media, the signing key and the bridge came across.
#
#   tests/import.sh honeycomb:test
#
# HC_SQLITE=1 gives the old Synapse a SQLite database instead, to test the
# move to PostgreSQL.
set -euo pipefail

IMAGE=${1:-honeycomb:test}
PORT=${HC_PORT:-18080}
SYNAPSE_PORT=${HC_SYNAPSE_PORT:-18008}
OLD_PORT=${HC_OLD_PORT:-18009}
. "$(dirname "${BASH_SOURCE[0]}")/images.sh"
SYNAPSE_IMAGE=$(image synapse)
PG_IMAGE=$(image postgres)
WA_IMAGE=$(image bridge-whatsapp)
DATA=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-import.XXXXXX")
OLD=$(mktemp -d "${RUNNER_TEMP:-/tmp}/old-server.XXXXXX")
NET=honeycomb-it
OLDNET=old-matrix
B="http://127.0.0.1:$PORT"
JAR="$DATA.cookies"
SN=old.test

cleanup() {
  status=$?
  if [ "${HC_KEEP:-0}" = 1 ] && [ $status -eq 0 ]; then exit 0; fi
  if [ $status -ne 0 ]; then
    for c in honeycomb-it honeycomb-synapse honeycomb-bridge-whatsapp old-synapse old-whatsapp; do
      echo "::group::$c logs"; docker logs "$c" 2>&1 | tail -60 || true; echo "::endgroup::"
    done
  fi
  docker rm -f $(docker ps -aq --filter label=net.hive.honeycomb.managed) >/dev/null 2>&1 || true
  docker rm -f honeycomb-it honeycomb-it-proxy old-synapse old-db old-whatsapp >/dev/null 2>&1 || true
  docker network rm "$NET" "$OLDNET" honeycomb >/dev/null 2>&1 || true
  exit $status
}
trap cleanup EXIT

step() { echo; echo "== $*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
api() { curl -sS -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' "$@"; }
job_wait() {
  local id; id=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["job"]["id"])')
  for _ in $(seq 1 400); do
    out=$(api "$B/api/jobs/$id")
    state=$(echo "$out" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])')
    [ "$state" != running ] && break
    sleep 3
  done
  echo "$out" | python3 -c 'import json,sys; j=json.load(sys.stdin); print("\n".join("   " + l for l in (j["lines"] or []))); print("   error:", j.get("error", "")[:600])'
  echo "$state"
}
jq_py() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }
old_psql() { docker exec -i old-db psql -U synapse -At "$@"; }

step "Building the old server: PostgreSQL, Synapse and a WhatsApp bridge"
docker network create "$OLDNET" >/dev/null
mkdir -p "$OLD/synapse" "$OLD/whatsapp" "$OLD/db"
docker run -d --name old-db --network "$OLDNET" -e POSTGRES_USER=synapse -e POSTGRES_PASSWORD=oldpw \
  -e POSTGRES_INITDB_ARGS="--encoding=UTF8 --lc-collate=C --lc-ctype=C" -v "$OLD/db:/var/lib/postgresql/data" "$PG_IMAGE" >/dev/null
for _ in $(seq 1 30); do docker exec old-db pg_isready -U synapse >/dev/null 2>&1 && break; sleep 1; done
sleep 2
old_psql -c "CREATE DATABASE whatsapp" >/dev/null

# The images write their generated files as root or their own user; let
# this script edit them.
own() { sudo chown -R "$(id -u):$(id -g)" "$1" 2>/dev/null || true; chmod -R a+rwX "$1"; }
docker run --rm -v "$OLD/synapse:/data" -e SYNAPSE_SERVER_NAME=$SN -e SYNAPSE_REPORT_STATS=no -e UID=991 -e GID=991 "$SYNAPSE_IMAGE" generate >/dev/null
own "$OLD/synapse"

# The bridge: its full example config, wired to the old Synapse.
docker run --rm -v "$OLD/whatsapp:/data" --entrypoint /usr/bin/mautrix-whatsapp "$WA_IMAGE" -e -c /data/config.yaml >/dev/null
own "$OLD/whatsapp"
python3 - "$OLD" "${HC_SQLITE:-0}" <<'EOF'
import sys, yaml
old = sys.argv[1]
sqlite = sys.argv[2] == "1"
p = old + "/whatsapp/config.yaml"
c = yaml.safe_load(open(p))
c["homeserver"]["address"] = "http://old-synapse:8008"
c["homeserver"]["domain"] = "old.test"
c["appservice"]["address"] = "http://old-whatsapp:29318"
c["appservice"]["hostname"] = "0.0.0.0"
c["appservice"]["username_template"] = "wa_{{.}}"
c["appservice"]["bot"]["username"] = "wabot"
c["appservice"]["bot"]["displayname"] = "Old WhatsApp bot"
c["database"] = {"type": "postgres", "uri": "postgres://synapse:oldpw@old-db/whatsapp?sslmode=disable"}
c["bridge"]["permissions"] = {"*": "relay", "old.test": "user", "@alice:old.test": "admin"}
c["encryption"]["allow"] = True
c["encryption"]["pickle_key"] = "old-pickle-key"
c["network"]["os_name"] = "Old import test"
yaml.safe_dump(c, open(p, "w"))
p = old + "/synapse/homeserver.yaml"
h = yaml.safe_load(open(p))
if not sqlite: h["database"] = {"name": "psycopg2", "args": {"user": "synapse", "password": "oldpw", "dbname": "synapse", "host": "old-db", "cp_min": 1, "cp_max": 5}}
h["enable_registration"] = False
for l in h["listeners"]:
    l["bind_addresses"] = ["0.0.0.0"]  # CI runners may have no IPv6
h["max_upload_size"] = "77M"
h["app_service_config_files"] = ["/data/whatsapp-registration.yaml"]
h["retention"] = {"enabled": True, "default_policy": {"max_lifetime": "1y"}}
h["redis"] = {"enabled": False}
yaml.safe_dump(h, open(p, "w"))
EOF
docker run --rm -v "$OLD/whatsapp:/data" --entrypoint /usr/bin/mautrix-whatsapp "$WA_IMAGE" -g -c /data/config.yaml -r /data/registration.yaml >/dev/null
own "$OLD/whatsapp"
cp "$OLD/whatsapp/registration.yaml" "$OLD/synapse/whatsapp-registration.yaml"
sudo chown -R 991:991 "$OLD/synapse" 2>/dev/null || chown -R 991:991 "$OLD/synapse" 2>/dev/null || chmod -R a+rwX "$OLD/synapse"

docker run -d --name old-synapse --network "$OLDNET" -p "127.0.0.1:$OLD_PORT:8008" -v "$OLD/synapse:/data" "$SYNAPSE_IMAGE" >/dev/null
for _ in $(seq 1 60); do curl -fs "http://127.0.0.1:$OLD_PORT/health" >/dev/null && break; sleep 2; done
curl -fs "http://127.0.0.1:$OLD_PORT/health" >/dev/null || fail "old Synapse didn't start"
docker run -d --name old-whatsapp --network "$OLDNET" -v "$OLD/whatsapp:/data" --entrypoint /usr/bin/mautrix-whatsapp "$WA_IMAGE" -c /data/config.yaml -n >/dev/null
for _ in $(seq 1 30); do docker exec old-whatsapp wget -q -O /dev/null http://127.0.0.1:29318/_matrix/mau/ready 2>/dev/null && break; sleep 2; done

step "Filling the old server: users, a room, a message and a picture"
docker exec old-synapse register_new_matrix_user -c /data/homeserver.yaml -u alice -p alice-password -a http://localhost:8008 >/dev/null
docker exec old-synapse register_new_matrix_user -c /data/homeserver.yaml -u bob -p bob-password --no-admin http://localhost:8008 >/dev/null
O="http://127.0.0.1:$OLD_PORT"
TOK=$(curl -fsS -X POST "$O/_matrix/client/v3/login" -d '{"type":"m.login.password","identifier":{"type":"m.id.user","user":"alice"},"password":"alice-password"}' | jq_py 'd["access_token"]')
ROOM=$(curl -fsS -X POST -H "Authorization: Bearer $TOK" "$O/_matrix/client/v3/createRoom" -d '{"name":"Old room","invite":["@bob:old.test"]}' | jq_py 'd["room_id"]')
curl -fsS -X PUT -H "Authorization: Bearer $TOK" "$O/_matrix/client/v3/rooms/$ROOM/send/m.room.message/t1" -d '{"msgtype":"m.text","body":"hello from the old server"}' >/dev/null
printf 'old picture bytes' > "$OLD/pic.txt"
MXC=$(curl -fsS -X POST -H "Authorization: Bearer $TOK" -H 'Content-Type: text/plain' --data-binary @"$OLD/pic.txt" "$O/_matrix/media/v3/upload?filename=pic.txt" | jq_py 'd["content_uri"]')
KEYID=$(curl -fsS "$O/_matrix/key/v2/server" | jq_py 'list(d["verify_keys"])[0]')
echo "   room $ROOM, media $MXC, key $KEYID"
# A bridge login row, as if alice had linked WhatsApp.
WA_TABLES=$(old_psql -d whatsapp -c "SELECT count(*) FROM information_schema.tables WHERE table_schema='public'")
echo "   bridge database has $WA_TABLES tables"
[ "$WA_TABLES" -gt 5 ] || fail "the old bridge didn't set up its database"

if [ "${HC_SQLITE:-0}" = 1 ]; then
  # synapse_port_db needs Synapse's background updates to be finished.
  for _ in $(seq 1 60); do
    left=$(docker exec old-synapse python -c 'import sqlite3; print(sqlite3.connect("/data/homeserver.db").execute("SELECT count(*) FROM background_updates").fetchone()[0])')
    [ "$left" = 0 ] && break; sleep 3
  done
  echo "   background updates left: $left"
fi

step "Starting a fresh Honeycomb"
docker network create "$NET" >/dev/null
docker run -d --name honeycomb-it-proxy --network "$NET" \
  -e CONTAINERS=1 -e IMAGES=1 -e NETWORKS=1 -e POST=1 -e ALLOW_START=1 -e ALLOW_STOP=1 -e ALLOW_RESTARTS=1 -e ALLOW_LOGS=1 -e DISABLE_IPV6=1 \
  -v /var/run/docker.sock:/var/run/docker.sock:ro --read-only --tmpfs /run \
  "$(proxy_image)" >/dev/null
docker run -d --name honeycomb-it --network "$NET" -p "127.0.0.1:$PORT:8080" \
  -e DOCKER_HOST=tcp://honeycomb-it-proxy:2375 -e HONEYCOMB_HOST_DATA_DIR="$DATA" \
  -v "$DATA:/data" "$IMAGE" >/dev/null
for _ in $(seq 1 30); do curl -fs "$B/api/state" >/dev/null && break; sleep 1; done
TOKEN=$(docker logs honeycomb-it 2>&1 | sed -n 's/.*Setup token: //p' | head -1)
api -X POST "$B/api/setup/admin" -d "{\"token\":\"$TOKEN\",\"password\":\"integration-test-pw\"}" | grep -q '"ok":true' || fail "admin setup failed"

step "The wizard lists the old containers"
api "$B/api/import/containers" | tee /dev/stderr | grep -q '"old-synapse"' || fail "old-synapse not listed"
echo

step "Dry run"
result=$(api -X POST "$B/api/import/inspect" -d '{"container":"old-synapse"}' | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "dry run failed"
PLAN=$(api "$B/api/import/plan")
echo "$PLAN" | python3 -c '
import json, sys
p = json.load(sys.stdin)["plan"]
print("   ok:", p["ok"], "users:", p["users"], "rooms:", p["rooms"], "admins:", p["admins"], "key:", p["signingKey"])
print("   blockers:", p["blockers"]); print("   warnings:", p["warnings"])
print("   carried:", p["synapse"]["carried"])
for b in p["bridges"]:
    print("   bridge", b["id"], b["title"], "running:", b["running"], "carried:", b["bridge"]["carried"], "blockers:", b["bridge"]["blockers"], "dropped:", b["bridge"]["dropped"])
print("   appservices:", p["appservices"])
assert p["ok"], "plan not ok"
assert p["users"] == 2, p["users"]
assert p["admins"] == ["@alice:old.test"], p["admins"]
assert "retention" in p["synapse"]["carried"]
assert "redis" not in p["synapse"]["carried"]
assert len(p["bridges"]) == 1 and p["bridges"][0]["id"] == "whatsapp", p["bridges"]
b = p["bridges"][0]["bridge"]
assert b["usernameTemplate"] == "wa_{{.}}" and b["botUsername"] == "wabot", b
assert "bridge.permissions" in b["carried"] and "network.os_name" in b["carried"], b["carried"]
' || fail "dry run plan wrong"
docker ps --format '{{.Names}}' | grep -q '^old-synapse$' || fail "dry run stopped the old Synapse"

# HC_DRY_ONLY=1 HC_KEEP=1 leaves the stack at the wizard, for screenshots.
if [ "${HC_DRY_ONLY:-0}" = 1 ]; then echo "Stopping after the dry run"; exit 0; fi

step "Import without stopping the old server is refused"
result=$(api -X POST "$B/api/import/run" -d '{"source":{"container":"old-synapse"},"options":{}}' | job_wait)
echo "$result" | grep -q "stop the old containers first" || fail "import ran with the old server running"

step "Import"
result=$(api -X POST "$B/api/import/run" -d "{\"source\":{\"container\":\"old-synapse\"},\"options\":{\"adminUser\":\"@alice:old.test\",\"stopOld\":true,\"synapseHostPort\":$SYNAPSE_PORT,\"proxyAddress\":\"127.0.0.1\",\"uid\":991,\"gid\":991}}" | job_wait)
echo "$result"
[ "$(echo "$result" | tail -1)" = succeeded ] || fail "import failed"

step "The old containers were stopped, not removed"
[ "$(docker inspect -f '{{.State.Running}}' old-synapse)" = false ] || fail "old Synapse still running"
[ "$(docker inspect -f '{{.State.Running}}' old-whatsapp)" = false ] || fail "old bridge still running"

step "Everything came across"
N="http://127.0.0.1:$SYNAPSE_PORT"
NEWKEY=$(curl -fsS "$N/_matrix/key/v2/server" | jq_py 'list(d["verify_keys"])[0]')
[ "$NEWKEY" = "$KEYID" ] || fail "signing key changed: $NEWKEY vs $KEYID"
curl -fsS "$N/_matrix/key/v2/server" | jq_py 'd["server_name"]' | grep -qx $SN || fail "server name changed"
NTOK=$(curl -fsS -X POST "$N/_matrix/client/v3/login" -d '{"type":"m.login.password","identifier":{"type":"m.id.user","user":"alice"},"password":"alice-password"}' | jq_py 'd["access_token"]')
[ -n "$NTOK" ] || fail "alice can't log in with her old password"
curl -fsS -H "Authorization: Bearer $TOK" "$N/_matrix/client/v3/account/whoami" | grep -q '@alice:old.test' || fail "alice's old access token doesn't work"
curl -fsS -H "Authorization: Bearer $NTOK" "$N/_matrix/client/v3/rooms/$ROOM/messages?dir=b&limit=10" | grep -q "hello from the old server" || fail "old message missing"
curl -fsS -H "Authorization: Bearer $NTOK" "$N/_matrix/client/v1/media/download/${MXC#mxc://}" | grep -q "old picture bytes" || fail "old media missing"
api "$B/api/settings" | python3 -c '
import json, sys
s = json.load(sys.stdin)
assert s["serverName"] == "old.test", s["serverName"]
assert s["adminUser"] == "@alice:old.test", s["adminUser"]
assert s["synapse"]["maxUploadMb"] == 77, s["synapse"]
' || fail "settings not imported"
api "$B/api/config/synapse" | python3 -c '
import json, sys
y = json.load(sys.stdin)["yaml"]
assert "retention" in y and "max_lifetime: 1y" in y, "retention not carried"
assert "redis" not in y
' || fail "Synapse settings not carried"

step "The bridge runs with its old identity, settings and data"
for _ in $(seq 1 30); do
  h=$(docker inspect -f '{{.State.Health.Status}}' honeycomb-bridge-whatsapp 2>/dev/null || true)
  [ "$h" = healthy ] && break; sleep 2
done
[ "$h" = healthy ] || fail "imported bridge isn't healthy ($h)"
BCFG=$(api "$B/api/config/bridge-whatsapp" | python3 -c 'import json,sys; print(json.load(sys.stdin)["yaml"])')
echo "$BCFG" | grep -q 'username_template: wa_{{.}}' || fail "ghost prefix not kept"
echo "$BCFG" | grep -q 'username: wabot' || fail "bot name not kept"
echo "$BCFG" | grep -q 'pickle_key: old-pickle-key' || fail "pickle key not kept"
echo "$BCFG" | grep -q 'os_name: Old import test' || fail "bridge setting not carried"
echo "$BCFG" | grep -q "'@alice:old.test': admin" || fail "permissions not carried"
TABLES=$(docker exec honeycomb-postgres psql -U synapse -d bridge_whatsapp -At -c "SELECT count(*) FROM information_schema.tables WHERE table_schema='public'")
[ "$TABLES" -ge "$WA_TABLES" ] || fail "bridge tables missing ($TABLES < $WA_TABLES)"
OWNER=$(docker exec honeycomb-postgres psql -U synapse -d bridge_whatsapp -At -c "SELECT tableowner FROM pg_tables WHERE schemaname='public' LIMIT 1")
[ "$OWNER" = bridge_whatsapp ] || fail "bridge tables owned by $OWNER"
curl -fsS -H "Authorization: Bearer $NTOK" "$N/_matrix/client/v3/profile/@wabot:old.test" | grep -q displayname || fail "bot profile missing"

step "A second import is refused"
api -X POST "$B/api/import/inspect" -d '{"container":"old-synapse"}' | grep -q "already installed" || fail "second import allowed"

echo
echo "All import checks passed."
