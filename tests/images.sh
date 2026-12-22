# image <service>: the image Honeycomb pins, from internal/images.
image() {
  awk -v want="  $1:" '$0 == want {found = 1; next} found && $1 == "image:" {print $2; ok = 1; exit} END {exit !ok}' \
    "$(dirname "${BASH_SOURCE[0]}")/../internal/images/docker-compose.yml" || { echo "no image for $1" >&2; return 1; }
}

# proxy_image: the socket proxy the compose file in deploy/ uses.
proxy_image() { grep -o 'linuxserver/socket-proxy:[^ ]*' "$(dirname "${BASH_SOURCE[0]}")/../deploy/docker-compose.yml"; }
