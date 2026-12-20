# Honeycomb

The Matrix server module of the Hive Network.

Honeycomb is a self-hosted Matrix server you run and configure entirely from a web UI: Synapse, its database, the mautrix bridges, login and push, all managed for you. [Nectar](https://github.com/errordlien/nectar) is the app that connects to it. Hive is the company behind both.

![Dashboard](docs/images/dashboard.png)

## Status

This is **milestone 1**: the controller, a fresh install of Synapse and PostgreSQL, simple settings, the Advanced YAML editor with validation and automatic rollback, and reverse proxy configs. See [the roadmap](#roadmap) for what comes next.

| Works now | Coming next |
|---|---|
| Fresh install wizard | Bridges: WhatsApp, Signal, Messenger, Instagram, LinkedIn, Google Messages (M2) |
| Synapse + PostgreSQL, pinned and health-checked | Login through MAS with any OIDC provider, Sygnal push for Nectar (M3) |
| Simple settings for the options that matter | Import an existing Synapse and its bridges (M4) |
| Advanced view: edit the real YAML, validate, apply, roll back | Unraid template, backups, one-click updates (M5) |
| Caddy, nginx and Traefik config, plus outside checks | Add bridge accounts from inside Nectar (M6) |

## Install

Honeycomb runs as one container that starts the other services next to it. It needs Docker access, which it gets through a [socket proxy](https://github.com/linuxserver/docker-socket-proxy) that only allows container, image and network actions.

### Docker Compose (any Linux host, or Unraid with the Compose plugin)

```sh
curl -O https://raw.githubusercontent.com/errordlien/Honeycomb/main/deploy/docker-compose.yml
HONEYCOMB_DATA=/mnt/user/appdata/honeycomb docker compose up -d
docker compose logs honeycomb   # shows the one-time setup token
```

Open `http://<your server>:8080`, enter the setup token, choose an admin password and fill in the setup form.

`HONEYCOMB_DATA` must be an absolute path, and it must be the same path inside and outside the container (the compose file handles this). Honeycomb's services are started by the host's Docker, which needs host paths for their volumes.

### Then

1. Open **Proxy & checks**, copy the generated config into your reverse proxy ([Caddy](docs/proxy/caddy.md), [nginx](docs/proxy/nginx.md) or [Traefik](docs/proxy/traefik.md)) and reload it.
2. Press **Run checks** to confirm DNS, `.well-known`, the client API and federation all work.
3. Sign in from Nectar with just your server name.

## Settings and the Advanced view

The **Settings** page covers what most people change: sign-up, federation, scheduled messages for Nectar's send-later, link previews, online status and upload size.

Everything else is in **Advanced**, which shows the real `homeserver.yaml`:

![Advanced editor](docs/images/advanced.png)

- **Validate** runs Honeycomb's guard rails (it won't let you change `server_name` or lose the signing key), then loads the file with Synapse's own config parser.
- **Apply and restart** saves a copy of the current config to history, applies yours, restarts Synapse and waits for it to report healthy. If it doesn't, Honeycomb puts the previous config back and restarts again, then shows you Synapse's error.
- Your edits are stored as overrides on top of what Honeycomb generates, so they survive settings changes and upgrades. The sidebar lists every key you've overridden.
- **History** keeps the last 50 versions, and any of them can be restored.

## Development

```sh
cd web && npm ci && npm run build && cd ..   # build the UI into web/dist
go test ./...
HONEYCOMB_DATA_DIR=/tmp/hc HONEYCOMB_HOST_DATA_DIR=/tmp/hc go run ./cmd/honeycomb
```

For UI work, run `npm run dev` in `web/` (it proxies `/api` to `127.0.0.1:8080`).

`tests/integration.sh <image>` does a real install behind the socket proxy, then checks validation, apply and rollback. CI runs it on every pull request.

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how it fits together.

## Roadmap

1. **M1** Core and fresh install (this release)
2. **M2** Bridges, with Nectar's settings preset and browser logins
3. **M3** MAS login with any OIDC provider, and Sygnal push
4. **M4** Import and migrate an existing Synapse and its bridges
5. **M5** Ready for others: Unraid template, backups, updates, docs
6. **M6** Nectar integration
7. Later: IRC, WeChat, LiveKit calls, Synapse workers

## Licence

[AGPL-3.0](LICENSE). Synapse, PostgreSQL and the bridges keep their own licences and run as their upstream images.
