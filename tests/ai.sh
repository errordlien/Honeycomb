#!/usr/bin/env bash
# Runs the AI access tests against a real Synapse: keys, OAuth, MCP tools and
# end-to-end encrypted chats. Needs Docker and Go.
set -euo pipefail
cd "$(dirname "$0")/.."
. tests/images.sh
IMAGE=${SYNAPSE_IMAGE:-$(image synapse)}
PORT=${HC_AI_PORT:-18448}
NAME=honeycomb-ai-test
DIR=$(mktemp -d "${RUNNER_TEMP:-/tmp}/honeycomb-ai.XXXXXX")
cleanup() {
  status=$?
  [ $status -eq 0 ] || docker logs "$NAME" 2>&1 | tail -40 || true
  docker rm -f "$NAME" >/dev/null 2>&1 || true
  rm -rf "$DIR"
  exit $status
}
trap cleanup EXIT

AS_TOKEN=$(openssl rand -hex 24)
cat > "$DIR/puppet.yaml" <<YAML
id: doublepuppet
url: null
as_token: $AS_TOKEN
hs_token: $(openssl rand -hex 24)
sender_localpart: puppetmaster
rate_limited: false
namespaces: {users: [{regex: '@.*:ai\.test', exclusive: false}]}
YAML
cat > "$DIR/log.yaml" <<YAML
version: 1
handlers: {console: {class: logging.StreamHandler}}
root: {level: WARNING, handlers: [console]}
YAML
cat > "$DIR/homeserver.yaml" <<YAML
server_name: ai.test
report_stats: false
signing_key_path: /data/signing.key
log_config: /data/log.yaml
media_store_path: /tmp/media
trusted_key_servers: []
macaroon_secret_key: test
form_secret: test
registration_shared_secret: test-shared-secret
database: {name: sqlite3, args: {database: /tmp/homeserver.db}}
listeners: [{port: 8008, type: http, bind_addresses: ['0.0.0.0'], resources: [{names: [client]}]}]
app_service_config_files: [/data/puppet.yaml]
rc_message: {per_second: 100, burst_count: 100}
rc_login: {address: {per_second: 100, burst_count: 100}, account: {per_second: 100, burst_count: 100}}
YAML
chmod -R a+rwX "$DIR"
docker rm -f "$NAME" >/dev/null 2>&1 || true
docker run -d --name "$NAME" -p "127.0.0.1:$PORT:8008" -v "$DIR:/data" --entrypoint sh "$IMAGE" -c \
  'python -m synapse.app.homeserver -c /data/homeserver.yaml --generate-keys && exec python -m synapse.app.homeserver -c /data/homeserver.yaml' >/dev/null
for _ in $(seq 1 60); do curl -fs "http://127.0.0.1:$PORT/health" >/dev/null && break; sleep 1; done
curl -fsS "http://127.0.0.1:$PORT/health" >/dev/null

HC_AI_SYNAPSE="http://127.0.0.1:$PORT" HC_AI_AS_TOKEN="$AS_TOKEN" go test -count=1 -run Live -v ./internal/ai
