# Honeycomb

The Matrix server module of the Hive Network.

Honeycomb is a self-hosted Matrix server you run and configure entirely from a web UI: Synapse, its database, the mautrix bridges, login and push, all managed for you. [Nectar](https://github.com/errordlien/nectar) is the app that connects to it. Hive is the company behind both.

![Dashboard](docs/images/dashboard.png)

## Status

This is **milestone 5**: everything from M1 (the controller, a fresh install of Synapse and PostgreSQL, simple settings, the Advanced YAML editor with validation and automatic rollback, reverse proxy configs), M2 (the mautrix bridges) and M3 (sign-in through Matrix Authentication Service with any OpenID Connect provider, Sygnal push for Nectar, Matrix calls with screen sharing through LiveKit), M4 (users, usage and a page where each person connects their own bridges), plus importing an existing Synapse server and its bridges. See [the roadmap](#roadmap) for what comes next.

| Works now | Coming next |
|---|---|
| Fresh install wizard | Unraid template, backups, one-click updates (M6) |
| Import an existing Synapse and its bridges, with a dry run | Add bridge accounts from inside Nectar (M7) |
| Synapse + PostgreSQL, pinned and health-checked | |
| Simple settings for the options that matter | |
| Advanced view: edit the real YAML, validate, apply, roll back | |
| Caddy, nginx and Traefik config, plus outside checks | |
| Bridges: WhatsApp, Signal, Messenger, Instagram, LinkedIn, Google Messages, with logins in the browser | |
| Sign-in through MAS: passwords and any OIDC provider (Authentik, Google, GitHub), accounts moved over from Synapse | |
| Push for Nectar through Sygnal and Firebase, with a test button | |
| Users: create, invite, reset passwords, make admin, deactivate, with or without MAS | |
| Usage: CPU, memory, files and database per service; uploads and bridged accounts per person | |
| A page for everyone else: people sign in with their own Matrix account and connect their own bridges | |
| Voice and video calls and screen sharing in Matrix rooms (LiveKit + lk-jwt-service), for Nectar, Element and Element Call | |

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

### Moving an existing server in

Choose **Import an existing server** in the setup form instead of filling it in. See [Importing](#importing) below.

### Then

1. Open **Proxy & checks**, copy the generated config into your reverse proxy ([Caddy](docs/proxy/caddy.md), [nginx](docs/proxy/nginx.md) or [Traefik](docs/proxy/traefik.md)) and reload it.
2. Press **Run checks** to confirm DNS, `.well-known`, the client API and federation all work.
3. Sign in from Nectar with just your server name.

## Importing

Honeycomb can take over a Synapse server you already run, with its bridges. Pick the old Synapse container (or, if it doesn't run in Docker on this machine, the folder that holds its `homeserver.yaml`) and run the **dry run**. It reads everything and changes nothing, then shows what will come across:

- **The server itself:** server name and signing key exactly as they were (so federation and every room keep working), secrets (so existing sessions and access tokens keep working), the sign-up, upload, presence and preview settings, and every other `homeserver.yaml` setting Honeycomb has no form for, such as `oidc_providers`, `email` or `retention`, which land in the Advanced view as they were. Settings that only make sense on the old machine (TLS files, workers, Python modules, metrics) are listed as left out, with the reason.
- **The data:** Synapse's PostgreSQL database (dumped and restored into Honeycomb's), or a SQLite database moved to PostgreSQL with Synapse's own `synapse_port_db`, and the media folder.
- **The bridges:** found from Synapse's appservice registrations, whose address names the bridge's container. Each keeps its appservice ID and tokens, its bot and ghost user IDs, its encryption key, its database (PostgreSQL is copied in; SQLite is copied and stays SQLite) and every setting you changed from the defaults. An old mautrix-meta bridge in Instagram mode becomes the new mautrix-instagram bridge, which takes the same database. Anything Honeycomb can't find shows here, with a box to choose its container or folder, or to leave it behind.

The import itself stops the old containers (if you let it), checks nothing is still connected to the old database, copies everything, starts Synapse on the imported data and then each bridge. The old install is never changed: the old folders are only ever mounted read-only, and the old containers are stopped, not removed. To go back, stop Honeycomb's and start the old ones again. Turn off the old containers' autostart afterwards, then point your reverse proxy at Honeycomb.

What it doesn't take yet: a server that already signs in through MAS, and media kept in S3 or another storage provider. Import into a fresh Honeycomb (an empty data folder); importing over a running Honeycomb isn't supported.

![Import](docs/images/import.png)

## Settings and the Advanced view

The **Settings** page covers what most people change: sign-up, federation, scheduled messages for Nectar's send-later, link previews, online status and upload size.

Everything else is in **Advanced**, which shows the real `homeserver.yaml`:

![Advanced editor](docs/images/advanced.png)

- **Validate** runs Honeycomb's guard rails (it won't let you change `server_name` or lose the signing key), then loads the file with Synapse's own config parser.
- **Apply and restart** saves a copy of the current config to history, applies yours, restarts Synapse and waits for it to report healthy. If it doesn't, Honeycomb puts the previous config back and restarts again, then shows you Synapse's error.
- Your edits are stored as overrides on top of what Honeycomb generates, so they survive settings changes and upgrades. The sidebar lists every key you've overridden.
- **History** keeps the last 50 versions, and any of them can be restored.

## Bridges

The **Bridges** page adds, turns on and off, and removes bridges. Each runs as its own container (`honeycomb-bridge-<name>`) on a pinned upstream mautrix image, with its own PostgreSQL database.

![Bridges](docs/images/bridges.png)

- Set **your Matrix account** first. Bridge logins belong to it, and it's the bridges' admin.
- **Add** registers the bridge with Synapse (Synapse restarts), starts it and waits for it to report ready. If it doesn't, Synapse goes back to how it was.
- Bridges come set up the way Nectar expects: phone numbers on contacts so people merge across networks, encryption on, backfill on, and double puppeting so messages you send from the phone apps show as you.
- You can run two of the same kind, like the Messenger and Instagram pair, or a work and a personal WhatsApp. Name the second one (say `whatsappwork`) and its contacts get their own prefix (`@whatsappwork_…`).
- **Settings** on each bridge is a simple form for what people change: how much history to bring in, encryption for new chats, a space per account, contact name format, and each network's own options (WhatsApp history sync and status updates, Signal contact photos, and so on). It saves through the same checks and rollback as Advanced, as overrides.
- Bridge bots get Honeycomb's own avatars, uploaded to your server, instead of fetching mautrix's defaults from maunium.net.
- Each bridge has its own page in **Advanced** with the full `config.yaml`, history and automatic rollback. The keys that link it to Synapse and Honeycomb, and the contact prefix, are locked.

## Sign-in

The **Sign-in** page moves sign-in from Synapse to [Matrix Authentication Service](https://element-hq.github.io/matrix-authentication-service/) (MAS). People then sign in with a password kept in MAS, with an outside OpenID Connect provider such as Authentik, Google or GitHub, or both. Nectar and Element X sign in through it, and everyone can see and sign out their devices at the sign-in address.

![Sign-in](docs/images/signin.png)

- Pick the **sign-in address**, its own hostname such as `https://auth.example.com/`. Point it at your server and add the lines from the **Proxy** page first: the sign-in host, plus the old-style login routes (`/_matrix/client/*/login`, `logout`, `refresh`) on your Matrix host.
- **Providers**: add one, copy the redirect address it shows into the provider (in Authentik, an OAuth2/OpenID provider and application), then paste the issuer, client ID and secret. **Test the issuer** checks the provider from your server and catches the usual mistakes, like a missing trailing slash or a provider that only signs with HS256.
- **Move sign-in to MAS** copies every account, password and signed-in device from Synapse, so nobody has to sign in again. Synapse stops for about a minute. If anything fails, Synapse starts again as it was. It's one-way: once accounts live in MAS, Synapse can't take them back.
- After that, provider and password changes restart MAS with the usual checks and rollback, and MAS has its own page in **Advanced**.
- Open sign-up and invite tokens on the **Settings** page apply to password accounts in MAS. People who sign in through a provider get an account the first time.
- **Signing in to Honeycomb**: set Honeycomb's own address on the Sign-in page and you can sign in to this admin UI with your Matrix account (the one set on the Bridges page) as well as with the admin password.
- **The root admin password is permanent.** It's a local login checked by Honeycomb itself, never through MAS, Synapse or a provider, so it keeps working when any of them is down. Signing in through MAS is an extra way in, not a replacement, and there's no setting that turns the password off.

## Push

The **Push** page runs [Sygnal](https://github.com/matrix-org/sygnal), which wakes Nectar through Firebase Cloud Messaging so notifications arrive when the app is closed.

![Push](docs/images/push.png)

1. In the Firebase console, open the project Nectar was built with, then **Project settings → Service accounts → Generate new private key**, and upload that JSON file. It's saved next to Sygnal's config (`sygnal/service_account.json`, `0600`) and never shown or sent anywhere again.
2. **Turn push on**, then add the `/_matrix/push/` route from the **Proxy** page. Nectar sends pushes to `/_matrix/push/v1/notify` on your Matrix address.
3. **Send a test push** sends one for a made-up device. Google has to accept the key and Firebase has to answer, so it proves everything short of a real phone. The **Proxy & checks** page also checks the route from outside.

## Users

The **Users** page lists everyone with an account (bridge bots and ghosts are left out) with their uploads and the accounts they've connected through bridges, and lets you create accounts, set a new password (which signs them out everywhere), make or remove admins, deactivate and reactivate. **Invites** are one-use sign-up codes for when sign-up is on with invites required.

![Users](docs/images/users.png)

Honeycomb uses its own hidden admin account, `@honeycomb-service`, for Synapse's admin API. Before sign-in moves to MAS, changes go through Synapse; afterwards accounts live in MAS, so creating, passwords, admin rights, locking and invites go through `mas-cli`, and Synapse still provides the list and storage figures.

## Everyone's own page

Anyone with an account can sign in to Honeycomb with it and get **My account**, and nothing of the admin side: their uploads, their signed-in devices, and every bridge the admin turned on, where they connect and disconnect their own WhatsApp, Signal, Messenger and other accounts, with the same QR code, code and cookie steps as the admin. Their bridged chats are theirs alone.

![My account](docs/images/my-account.png)

- Before MAS they sign in with their Matrix username and password. Honeycomb checks it with Synapse and signs that check straight out, so it leaves no device behind.
- With MAS (and Honeycomb's address set on the Sign-in page) everyone uses **Sign in with your Matrix account**. The admin's Matrix account gets the admin side; everyone else gets their own page. Password changes and signing devices out happen on MAS's account page, which their page links to.
- The admin finds their own page under **My account** too.

Put Honeycomb's address somewhere your users can reach if you want them to use this; it's the same UI, so keep the admin password strong.

## Usage

The **Usage** page shows each service's CPU and memory (from Docker), its folder in the data directory and its database size, plus the disk's free space. Storage per person is on the Users page.

![Usage](docs/images/usage.png)

## Calls

The **Calls** page runs [LiveKit](https://github.com/livekit/livekit) (the media server) and [lk-jwt-service](https://github.com/element-hq/lk-jwt-service) (which gives people in a room a ticket to its call), and sets up Synapse to offer them to apps. This is MatrixRTC, the standard Matrix calls use in Element Call, Element X and Nectar. It only works in Matrix rooms: bridged chats can't carry calls.

![Calls](docs/images/calls.png)

1. Pick the calls address, its own subdomain such as `https://rtc.example.com/`, and add a DNS record for it.
2. **Turn calls on.** Synapse restarts once with the call settings.
3. Add the calls block from the **Proxy** page: `/livekit/jwt/` goes to lk-jwt-service with the prefix removed, everything else to LiveKit (WebSockets).
4. Forward the two media ports on your router to this server with the same numbers: **7881/TCP** and **7882/UDP** by default. All calls share these two ports.
5. **Test calls** checks LiveKit, the token service, what Synapse advertises and that it forwards token requests. **Proxy & checks** tests the addresses from outside.

What apps see:

- `GET /_matrix/client/v1/rtc/transports` returns `{"transports":[{"type":"m.livekit","url":"wss://rtc.example.com"},{"type":"livekit","url":"wss://rtc.example.com","livekit_service_url":"https://rtc.example.com/livekit/jwt"}]}`. The unstable `/_matrix/client/unstable/org.matrix.msc4143/rtc/transports` returns the same list as `rtc_transports`.
- `/.well-known/matrix/client` adds `"org.matrix.msc4143.rtc_foci":[{"type":"livekit","livekit_service_url":"https://rtc.example.com/livekit/jwt"}]` for older clients.
- Tokens come from Synapse's `/_matrix/client/v1/rtc/livekit/get_token` (forwarded to lk-jwt-service) or straight from `https://rtc.example.com/livekit/jwt/sfu/get` and `/get_token`.

By default people on other Matrix servers can join your calls but send their own media through their own server; tick the option to let them use yours.

## Development

```sh
cd web && npm ci && npm run build && cd ..   # build the UI into web/dist
go test ./...
HONEYCOMB_DATA_DIR=/tmp/hc HONEYCOMB_HOST_DATA_DIR=/tmp/hc go run ./cmd/honeycomb
```

For UI work, run `npm run dev` in `web/` (it proxies `/api` to `127.0.0.1:8080`).

`tests/integration.sh <image>` does a real install behind the socket proxy, then checks validation, apply and rollback, and adds, edits, rolls back and removes a WhatsApp bridge (`SKIP_BRIDGES=1` skips that part), then moves sign-in to MAS and checks that sessions and passwords survive (`SKIP_MAS=1` skips that), then sets up push with a made-up Firebase key, and finally turns calls on, checks what Synapse advertises, rolls back a broken LiveKit config and turns calls off. CI runs it on every pull request. `HC_KEEP=1` leaves a passing run up on port 18080 (admin password `integration-test-pw`) to try the UI against.

`tests/import.sh <image>` builds an old server the usual Docker way (Synapse, PostgreSQL and a WhatsApp bridge, each in its own container on its own network), fills it with accounts, a room, a message and an upload, then imports it into a fresh Honeycomb and checks that passwords, old access tokens, messages, media, the signing key and the bridge's identity, settings and data all came across. CI runs it too.

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how it fits together.

## Roadmap

1. **M1** Core and fresh install
2. **M2** Bridges, with Nectar's settings preset and browser logins
3. **M3** MAS login with any OIDC provider, Sygnal push, and Matrix calls
4. **M4** Users and usage: create users, CPU, memory and storage per service and per user, bridges per user, and a page for every user
5. **M5** Import and migrate an existing Synapse and its bridges (this release)
6. **M6** Ready for others: Unraid template, backups, updates, docs
7. **M7** Nectar integration
8. Later: IRC, WeChat, Synapse workers

## Licence

[AGPL-3.0](LICENSE). Synapse, PostgreSQL and the bridges keep their own licences and run as their upstream images.
