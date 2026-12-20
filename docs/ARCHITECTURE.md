# Architecture

Honeycomb is a single Go binary with the web UI built in. It runs in its own container and manages the Matrix services as sibling containers through the Docker Engine API.

```
 browser ──► honeycomb (Go, :8080) ──► socket proxy ──► Docker
                 │ writes config                       │ runs
                 ▼                                     ▼
          /data (host: HONEYCOMB_HOST_DATA_DIR)   honeycomb-postgres
            honeycomb.yaml   settings + secrets   honeycomb-synapse  ◄── your reverse proxy
            overrides/       Advanced edits
            history/         previous versions
            synapse/         homeserver.yaml, signing.key, media_store
            postgres/        database files
```

## Packages

| Package | Job |
|---|---|
| `cmd/honeycomb` | Reads env, wires everything up, reconciles services at start. |
| `internal/settings` | `honeycomb.yaml`: the simple settings the forms edit, plus generated secrets. Atomic writes. |
| `internal/render` | Turns settings into each service's config (`homeserver.yaml`, log config, signing key). |
| `internal/yamlx` | Layers Advanced-view overrides on generated config, and diffs an edited file back into overrides. |
| `internal/docker` | A small Engine API client over the socket or `DOCKER_HOST=tcp://…`. |
| `internal/stack` | Owns the services: install, reconcile, validate, apply with health check and rollback, history. |
| `internal/proxy` | Generates Caddy, nginx and Traefik config, and the `.well-known` bodies. |
| `internal/checks` | DNS, client API, `.well-known` and federation checks from outside. |
| `internal/auth` | Setup token, admin password (bcrypt), signed session cookie, login throttling. |
| `internal/api` | JSON API and the embedded UI. Also serves `/.well-known/matrix/*` publicly. |
| `web/` | Svelte 5 + Vite single-page app, embedded at build time. |

## How a config change works

1. The UI sends either new simple settings or an edited `homeserver.yaml`.
2. `stack` checks it: YAML syntax, guard rails (`server_name`, signing key, database, port 8008 listener), then Synapse's own parser in a throwaway container (`python -m synapse.config -c …`).
3. The current config, overrides and settings are copied to `history/synapse/<time>/`.
4. The edit is diffed against the generated config. The difference is saved as overrides (`set` keys and `unset` paths), so later settings changes keep it.
5. The container is recreated when its spec or config hash changed, and Honeycomb waits for Docker's health check to say healthy.
6. If it doesn't, the saved config, overrides and settings are restored and Synapse is recreated again.

Only one change runs at a time. Long operations run as background jobs that the UI polls.

## Labels

Everything Honeycomb creates carries `net.hive.honeycomb.managed=true`. It refuses to replace a container with the same name that lacks this label, so it can't clobber something you set up by hand.

## Security notes

- The socket proxy limits Docker API sections, not individual containers. Honeycomb itself only touches containers it labelled, but anything that can reach the proxy can manage any container on the host. Keep the proxy on a network only Honeycomb joins (the compose file does).
- The admin password protects the UI until Matrix login through MAS replaces it in M3. Put the UI behind your LAN or VPN, not on the open internet.
- API writes require `Content-Type: application/json` and a `SameSite=Strict` session cookie, which blocks cross-site requests.
