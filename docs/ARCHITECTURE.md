# Architecture

Honeycomb is a single Go binary with the web UI built in. It runs in its own container and manages the Matrix services as sibling containers through the Docker Engine API.

```
 browser ──► honeycomb (Go, :8080) ──► socket proxy ──► Docker
                 │ writes config                       │ runs
                 ▼                                     ▼
          /data (host: HONEYCOMB_HOST_DATA_DIR)   honeycomb-postgres
            honeycomb.yaml   settings + secrets   honeycomb-synapse  ◄── your reverse proxy
            overrides/       Advanced edits       honeycomb-bridge-<id> (one per bridge)
            history/         previous versions
            synapse/         homeserver.yaml, signing.key, media_store,
                             appservices/ (bridge registrations)
            bridges/<id>/    each bridge's config.yaml
            alerts.json      what people were told about their bridges
            recovery.json    which bridges were restarted, and the Monitor page's log
            sessions.json    who is signed in to Honeycomb (token hashes)
            swarm/           what the assistant keeps, encrypted
            swarm-keys.json  what opens that after a reboot, locked to the machine's TPM
            ai/              API key hashes and AI sessions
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
| `internal/stack` | Owns the services: install, reconcile, validate, apply with health check and rollback, history. Adds, turns on and off, and removes bridges. |
| `internal/registry` | Reads image versions from a container registry, for the bridges' updates. |
| `internal/bridges` | The bridge catalogue (images and how each is versioned), each bridge's generated config and Synapse registration, and the guard rails for bridge edits. |
| `internal/proxy` | Generates Caddy, nginx and Traefik config, and the `.well-known` bodies. Upstreams are container names on the `honeycomb` network (Honeycomb joins it as `honeycomb`), or published ports when `proxy.upstream` gives the server's address. The same setting decides whether the web ports are published at all (`Proxy.Publish`); `proxy.keep_ports` keeps them open on installs from before that. |
| `internal/checks` | DNS, client API, `.well-known`, federation and post-quantum key exchange checks from outside. |
| `internal/browser` | A web browser for each person whose app asks for one. |
| `internal/gate` | The proxy that is the only way out for browsers and workspaces. |
| `internal/pipe` | Many conversations over a container's input and output, for one without a network. |
| `internal/sandbox` | Runs code from chats in containers of their own, and the image they use. |
| `internal/ai` | AI access: API keys, the OAuth sign-in page, the MCP tools, and the Matrix sessions (with encryption) they use. |
| `internal/watch` | Live numbers for every bridge, and restarts for ones that stop working. |
| `internal/alerts` | Notices when a bridge signs someone out or stops, and tells them in a chat. |
| `internal/hive` | The settings a person's Hive apps share: the format, and joining two copies. |
| `internal/auth` | Setup token, admin password (bcrypt), sessions, login throttling. |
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

## Bridges

Every bridge is an instance with its own ID (`whatsapp`, `meta`, `instagram`, or a second one like `whatsappwork`). Its service name is `bridge-<id>`, so it gets the same Advanced view, history and rollback as Synapse.

Adding a bridge:

1. Pull the upstream image (`dock.mau.dev/mautrix/...`, or `ghcr.io/errordlien/honeycomb-wechat`, which behaves the same: a bridgev2 binary, `su-exec` and `curl`), the newest release or the one that was picked.
2. Run the bridge binary once with `-e` to get its full example config, cached per image in `bridges/.examples/`. This is the base, so every option the version supports shows up in Advanced.
3. Create a PostgreSQL role and database `bridge_<id>` (a throwaway `psql` container on the `honeycomb` network).
4. Layer Honeycomb's wiring on the example (homeserver address, appservice tokens, database, provisioning secret, double puppeting) and Nectar's preset (`ghost_extra_profile_info` and phone numbers on, so contacts merge across networks; encryption allowed by default; backfill on).
5. Write the registration to `synapse/appservices/<id>.yaml`, add it to `app_service_config_files`, and re-apply Synapse with the usual validation and rollback.
6. Start `honeycomb-bridge-<id>` and wait for `/_matrix/mau/ready`, which only answers once the bridge has checked its registration with Synapse. If it doesn't come up, Synapse goes back to the previous config.

The instance named after its type keeps the bridge's default user prefix (`whatsapp_`); other instances use their ID (`whatsappwork_`). The prefix, bot name, tokens, port and provisioning secret are locked in Advanced, because changing them breaks existing chats or Honeycomb's link to the bridge.

Double puppeting uses one shared appservice (`doublepuppet.yaml`, no URL) whose token every bridge gets as `as_token:<token>`, so messages you send from the phone apps show as you.

Discord and Google Chat are on mautrix's older frameworks (`Type.Framework`). `internal/bridges/frameworks.go` knows where those keep the same settings, and copies the example config out of the image because they can't print it. `internal/api/oldlogin.go` answers the current login API on their behalf, so the UI, the portal and Nectar don't need to know. When mautrix rewrites one, its versions change from `v0.7.7` to the dated kind; `Type.Releases` keeps Honeycomb from moving to those until the catalogue entry is changed. Encryption is only turned on where the bridge has `msc4190`, since the other way of making its device stops working under MAS.

Versions are in `internal/stack/versions.go`. `CheckVersions` lists release tags from the registry (IRC has none, so it takes the digest of `latest`) and keeps them in memory; `internal/images` is the floor, so there's something to run offline. `settings.Bridge.Image` is always the exact image that runs, `Pinned` holds it there, and `FailedImage` remembers a release that didn't start. `cmd/honeycomb` checks `AutoUpdateDue` every minute, after `BackupDue`, and starts `AutoUpdate` as a normal job.

Bridge logins go through Honeycomb: `/api/bridges/<id>/provision/v3/...` forwards only the login routes of the bridge's provisioning API, adds the shared secret and `user_id=<admin Matrix ID>`, and never sends the secret to the browser. Honeycomb joins the `honeycomb` network at start (`HONEYCOMB_CONTAINER`, or its hostname) to reach the bridges by name.

## Bridge alerts

`internal/alerts` asks every bridge each minute how each person's logins are doing (`whoami` on the provisioning API, or the older frameworks' equivalents). Who to ask about comes from the bridges' databases, once an hour because that takes a container, and from logins made through Honeycomb.

- A problem has to last before anyone hears of it: 2 minutes for a lost login, 10 for a stopped bridge, 30 for a lost connection, so updates, restarts and reconnects stay quiet. A connection that comes and goes raises at most one alert in 6 hours. When every bridge is cut off at once it's the server's own connection, and that's held back for up to 3 hours.
- A bridge that doesn't answer only counts as stopped if Docker agrees.
- Alerts are messages from `@honeycomb-service` in a chat of its own, so they reach phones through normal push and show in any Matrix app. The chat is open for the moment it takes to add the person with Synapse's admin API, which would send an invitation otherwise. If they leave it, the next alert makes a new one; to stop them, mute it, or turn alerts off for everyone on the Bridges page.
- The message carries `net.hive.honeycomb.bridge_alert`: `version`, `bridge`, `title`, `login`, `account`, `problem` (`signed_out`, `needs_action`, `stopped`, `disconnected`, `connected` when it's over, or `test`) and maybe `reason`. Nectar makes its notification from that.
- mautrix's bots can report lost logins too (`bridge.bridge_status_notices`). Honeycomb turns that off while its own alerts are on. Bridges that already run pick that up the next time their config is written, such as at their next update.
- Discord and Google Chat forget an account that the network signed out, so there a login that disappears counts as signed out unless it was disconnected through Honeycomb. The bridge's database has the last word, because the bridge can also leave out an account it couldn't connect. Logging out with the bridge's bot raises an alert too.

## Monitor and automatic restarts

`internal/watch` looks at every enabled bridge's container, Synapse's and PostgreSQL's: every 5 seconds while someone has the Monitor page open, every 30 otherwise. It reads Docker's running totals (`stats?one-shot=true`, which answers at once) and works out the rates itself. The last 30 minutes stay in memory for the graphs; `GET /api/monitor?since=` only sends the points a page doesn't have.

It goes by the container alone: running, and ready on `/_matrix/mau/ready`. Signed-out accounts don't change that, so they never cause a restart.

1. **Restart.** After 2 minutes out of order (10 when it was stopped, because Docker starts crashed ones by itself, so somebody did that), the bridge is restarted as a normal job.
2. **Leave it for a person.** If it isn't healthy after that one restart, it's marked failed and not touched again until it has worked for 10 minutes, a person restarts it, or it gets a new container. So is a bridge that needs more than 3 restarts in 6 hours, and one whose container is gone. What was done is saved before each restart, so restarting Honeycomb doesn't start the count again.

The clock doesn't run while another job does (updates and backups stop things on purpose), while Synapse or PostgreSQL is down (a bridge can't start without them), or while Docker doesn't answer.

`Stack.RebuildBridge` is the second step, and only ever starts from the button on the Monitor page. It downloads the same image again, writes the config anew from settings and overrides, sets the database role and password again, repairs the registration if Synapse has the wrong one, and then replaces the container. The database, the bridge's folder and its settings stay, so nobody has to sign in again.

The admin hears about restarts, crashes and failures in the same chat as the bridge alerts. Failures carry `net.hive.honeycomb.bridge_alert` with the problem `stopped`, and `connected` once it's over; the rest are plain messages. `internal/alerts` leaves stopped bridges out for the admin, who would hear twice otherwise.

## Sign-in (MAS)

MAS is the service `mas` (container `honeycomb-mas`, image `ghcr.io/element-hq/matrix-authentication-service`), with its config at `mas/config.yaml`. Its base config comes from `render.MASBase`: listeners on 8080 (web: discovery, human, oauth, compat, graphql, assets) and 8081 (health), the `mas` database, the keys and secrets Honeycomb generated (`settings.auth.secrets`), the link to Synapse (`matrix:`), and the providers from settings.

Turning it on (`Stack.EnableAuth`):

1. Generate the encryption key, an RSA and a P-256 signing key, the secret shared with Synapse, a database password and Honeycomb's own OAuth client.
2. Check the config with `mas-cli config check`, and the config Synapse will have after the move with Synapse's own checker. Then recreate the `mas` database empty and run `mas-cli database migrate`.
3. `mas-cli syn2mas check` (exit code 10 is errors, 11 only warnings; `readSyn2mas` logs warnings such as a phone number on an account and carries on), stop Synapse, `mas-cli syn2mas migrate`. This copies users, bcrypt password hashes (MAS keeps them as scheme version 1 and hashes new ones with argon2id), devices and access tokens.
4. Start MAS and wait for `honeycomb-mas:8081/health`. The image is distroless, so Docker can't health-check it; Honeycomb polls the endpoint itself (`probeURL`).
5. Re-apply Synapse with `matrix_authentication_service: {enabled, endpoint, secret}` and without its own registration settings, through the normal apply with rollback.

An imported Synapse can bring its own sign-in settings along as overrides:

- `render.SynapseProviders` turns its `oidc_providers` into providers on the Sign-in page (`SignInForm`), with an ID that's always the same because it's part of the redirect address, and with `synapse_idp_id` so linked accounts stay linked. They're saved with the rest of the form.
- syn2mas reads `mas/.syn2mas.yaml`, made by `render.Syn2masConfig` for the move and deleted after it: the live config, without settings that stop syn2mas but go away anyway, plus any provider that only the Sign-in page still knows.
- Under MAS, `Effective` drops every setting Synapse refuses to start with (`render.StripForMAS`).
- A password pepper goes into `auth.secrets.password_pepper` and MAS's bcrypt scheme.
- `user_external_ids` rows with `oauth-delegated`, left by an earlier MAS, are deleted while Synapse is stopped. Synapse no longer reads them.

Any failure before step 5 starts Synapse again unchanged and removes the MAS container; step 5 rolls back like any other apply.

Later changes go through `apply` for `mas`. After writing the config, `mas-cli config sync --prune` removes providers that were deleted, because MAS only adds them on start. Bridges always set `encryption.msc4190`, which MAS needs for their encryption devices.

## Push (Sygnal)

Sygnal is the service `sygnal` (container `honeycomb-sygnal`, `matrixdotorg/sygnal`), config `sygnal/sygnal.yaml` from `render.SygnalBase`: one `gcm` app (`app.nectar.android.fcm` by default) on FCM's v1 API, with `service_account_file` pointing at the uploaded key. The config always carries a `log.setup` dictConfig, without which Sygnal crashes at start.

- The key is checked (a `service_account` with project, email and private key), written to `sygnal/service_account.json` (`0600`), and only its project ID and email are kept in settings. The key file's hash is part of the container spec, so a new key restarts Sygnal; if it then fails, the old key comes back.
- The image's own health check calls `curl`, which the 0.17.0 image doesn't have, so Honeycomb replaces it with a Python one.
- Swarm gets Sygnal's address (`SWARM_PUSH_URL`) while push is on, and is restarted when that changes. Its app registers with Nectar's Firebase project, so its pushes use Nectar's app ID. They carry a made-up room, as Sygnal drops a push without a room, event or count, and nothing about what happened.
- The test button posts a notification for a made-up pushkey straight to Sygnal. Sygnal must get a Google token and call FCM, which rejects the device: a `200` with the pushkey in `rejected` proves the key, project and API. `502` means FCM refused the key; other errors mean Sygnal couldn't get a token.
- The outside check posts `{"notification":{"devices":[]}}` through the proxy. Only Sygnal answers that with `400 No devices in notification`, without calling Google.

## Users and usage

- Honeycomb keeps its own Synapse admin account, `@honeycomb-service` (`settings.ServiceLocalpart`), with a random password and a token in `honeycomb.yaml`. `adminToken` checks the token with `GET /_synapse/admin/v2/users/<it>` and replaces it when it stops working: without MAS by shared-secret registration (or a password login if the account exists), with MAS by `mas-cli manage register-user` and `issue-compatibility-token --yes-i-want-to-grant-synapse-admin-privileges`. The account is hidden from the Users page, as are users matching any bridge's exclusive namespace and the bridge bots.
- Without MAS, users change through Synapse's admin API (`PUT /_synapse/admin/v2/users`, `reset_password` with `logout_devices`, `deactivate` without erasing, registration tokens). With MAS, Synapse turns those endpoints off, so Honeycomb runs `mas-cli manage register-user`, `set-password` plus `kill-sessions`, `promote-admin`/`demote-admin`, `lock-user --deactivate`, `unlock-user --reactivate` and `issue-user-registration-token` in throwaway MAS containers. mas-cli can't list registration tokens, so MAS invites can be made but not listed.
- Uploads per person come from `/_synapse/admin/v1/statistics/users/media`. Bridged accounts come from each enabled bridge's `user_login` table (bridgev2), read with one `psql -At` run that switches between databases.
- Usage reads Docker's one-shot container stats (CPU as the docker CLI computes it, memory without the inactive page cache), walks each service's folder, and asks PostgreSQL for `pg_database_size`. Database sizes are inside PostgreSQL's own folder, so they aren't added to the total.

## Importing an existing server

- `internal/importer` is pure: it maps a parsed `homeserver.yaml` onto settings, secrets and Advanced overrides (with a reason for every key it replaces or drops), parses appservice registrations (bot and ghost prefix from the namespace regexes), tells bridge types apart (image name, then `network.mode`, then names), and diffs an old bridge config against the new version's generated example config so only settings the user changed, and the new version still has, are carried. Maps keyed by user names (like `bridge.permissions`) are carried whole.
- `internal/stack/importer.go` does the work through throwaway containers, because only the host's Docker can see the old folders and the old network: the old container is inspected for its mounts and network; files are copied into `<data>/import` from read-only bind mounts; databases are read with `psql`/`pg_dump` from a container on the old network, and restored with `pg_restore --no-owner --no-acl` (`--role=bridge_<id>` for bridges, so tables belong to the bridge's role) from one on Honeycomb's network. The import folder is deleted afterwards.
- `settings.Bridge` gained `AppserviceID`, `UsernameTemplate` and `BotUsername`. They're empty for bridges Honeycomb created, and keep an imported bridge's names in its config and its registration, so Synapse's existing ghosts, rooms and appservice state still match.
- Import is only allowed before setup is complete, and it reruns the dry run before copying, so the run always matches what was shown. It refuses to copy while anything is connected to the old Synapse database.

## The user portal

- A second cookie, `honeycomb_user` (`SameSite=Strict`), marks someone signed in to their own page. `authed` only accepts the admin session, so the portal cookie reaches nothing but `/api/me/*`. `userAuthed` accepts either, acting as the admin's own Matrix ID for the admin.
- Before MAS, `POST /api/me/login` logs in to Synapse with the password (throttled like the admin password, but counted separately, so nobody using the portal can lock the admin out), takes the `user_id`, and logs that access token out again. With MAS, the existing OAuth flow is open to everyone: the callback gives the linked admin account (see Security) the admin session and anyone else the portal one.
- `/api/me/bridges/{id}/provision/*` is the same allow-listed login proxy as the admin's, with `user_id` set to the signed-in person, so bridges keep each person's logins apart. In the browser, `BridgeLogin` with bridge `me/<id>` uses it.
- `GET /api/me` combines Synapse's admin API (profile, devices, media statistics) with the bridges' `user_login` tables. Devices can be signed out from the portal only before MAS; with MAS that's on MAS's own account page.

## Settings that follow a person

[SETTINGS-SYNC.md](SETTINGS-SYNC.md) is the format every Hive app uses to keep a person's settings in their Matrix account data. Honeycomb reads and writes the theme (`GET /api/me/settings`, `POST /api/me/settings/theme`). It gets into the account data as the person through the `doublepuppet` appservice (`?user_id=`), so there's no extra device, but it needs that appservice: without a bridge or AI access the theme stays in the browser. The browser also remembers the theme in `localStorage`, to have it at once and on the sign-in page. Nothing of the admin's settings goes into account data.

## Calls (MatrixRTC)

Two services: `livekit` (container `honeycomb-livekit`, `livekit/livekit-server`, config `calls/livekit.yaml` from `render.LiveKitBase`, editable in Advanced) and `lk-jwt` (container `honeycomb-lk-jwt`, `ghcr.io/element-hq/lk-jwt-service`, configured through environment variables only).

- lk-jwt-service 0.11 only runs as an application service. Its registration (`synapse/appservices/lk-jwt-service.yaml`) claims no users (`exclusive: false`, `url: null`) and uses two Synapse extensions: MSC4512 forwards `/_matrix/{client,federation}/…/rtc/livekit/*` to `http://honeycomb-lk-jwt:8080`, and MSC4502 lets it check room membership. It reaches Synapse over the Docker network (`LIVEKIT_CS_API_URL_OVERRIDES`).
- `LIVEKIT_URL` (`wss://<calls host>`) must be byte-for-byte the `url` of the transport in Synapse's `matrix_rtc`; both come from `settings.Calls.LiveKitURL`. lk-jwt-service also calls LiveKit's API at the `https://` form of that address, so the server must reach its own calls domain. Without NAT loopback, the proxy's LAN address on the Calls page becomes an `/etc/hosts` entry (`ExtraHosts`) for the calls host in the lk-jwt container.
- LiveKit uses one TCP port and one UDP port (UDP mux), published with the same number inside and out because LiveKit tells clients which port to use. `use_external_ip` finds the public IP over STUN unless a public IP is set. `room.auto_create` is off so only lk-jwt-service makes rooms, and LiveKit's webhook goes to lk-jwt-service so a participant whose app dies gets their delayed leave event sent.
- Synapse gets `experimental_features` msc3266, msc4143, msc4222, msc4354, msc4502 and msc4512, `max_event_delay_duration` (24h, or the longer send-later limit), call-friendly `rc_message` and `rc_delayed_event_mgmt`, `matrix_rtc.transports` with both the `m.livekit` and the older `livekit` form, and `advertise_msc4195_stable`. `/.well-known/matrix/client` adds `org.matrix.msc4143.rtc_foci` for clients that don't ask `/rtc/transports`.
- The Advanced guard keeps `port`, `keys`, the webhook and the media ports as the Calls page sets them. LiveKit has no offline checker, so a bad config shows up as a failed health check and rolls back.
- The self-test uses the appservice token (a valid access token for `@_lk_jwt_service`) to read `/rtc/transports` and to post a token request for a room nobody's in: any answer other than `M_UNRECOGNIZED` or a 502 proves Synapse forwards to lk-jwt-service.

## Backups, restore and updates

`internal/stack/backup.go`. A backup runs in a throwaway PostgreSQL-image container on the `honeycomb` network with the data folder mounted read-only and the backup folder read-write: `pg_dump -Fc` per database, then `tar` of the data folder minus `postgres/`, `synapse/media_store`, `import/`, `bridges/.examples`, the WeChat bridge's session (`bridges/<id>/wechat`) and `backups/`, an optional `media.tar`, `swarm.tar` if the assistant has been on, and `manifest.json`. It writes to `<name>.partial` and renames at the end, so a half-made backup never shows in the list; files are made with `umask 077` and end up owned by the service user, and older backups lose access for others too. Pruning (also in a helper container) deletes the oldest beyond the number to keep and any leftover `.partial`. `cmd/honeycomb` checks `BackupDue` every minute and starts the scheduled backup as a normal job; it only starts within four hours of the chosen hour, so a missed one doesn't land in the middle of the day.

With a backup password (`backup.password` in the settings), every file but the manifest is encrypted in the age format, with a key derived from the password by scrypt. The PostgreSQL image has no tool for that, so Honeycomb copies its own static binary to `tools/honeycomb` in the data folder, and the script runs `honeycomb seal <file> <command…>` around `pg_dump` and `tar`; `honeycomb open` does the reverse for a restore. Both fail if either side fails, and opening notices a file that was cut short or changed. The password reaches the container as an environment variable, like the database password.

Restore only runs before setup is complete. For an encrypted backup it first reads the data archive through, so a wrong password or a damaged file changes nothing. It removes the half-made PostgreSQL, unpacks the data folder (the settings file included, which `Store.Reload` reads back), starts PostgreSQL with the backup's password, recreates each database and its role, `pg_restore`s it with `--role`, regenerates the bridges' example configs and reconciles.

`internal/stack/updates.go` compares each service's image in the settings with the one this release pins, or for bridges the newest release known. Only a same-repository, numerically older tag counts as an update; anything else is "custom" and left alone. An update makes a database-only backup, then goes through the usual apply path for that service (ApplySettings, ApplyAuth, ApplyPush, ApplyCalls, ApplySwarm, or a bridge refresh), so the old image comes back if the new one doesn't start.

### New versions of what Honeycomb runs

Every pinned image is in `internal/images/docker-compose.yml`, which the code embeds and the tests read. Nothing else names a version.

1. Dependabot (`.github/dependabot.yml`) looks for new versions every weekday at 5 am Brisbane time and opens a pull request once one is three days old. It also covers the Go and web packages, the Dockerfile and the GitHub actions.
2. CI runs everything it runs for any pull request. When a pinned image changes, `tests/upgrade.sh` also installs every service and every bridge with `main`'s Honeycomb, puts data in, swaps in the new Honeycomb, updates everything from the Updates page, and checks that the data, sign-ins and bridges still work. Most of these services convert their database when they start and can't go back, so a fresh install alone wouldn't show a problem.
3. `.github/workflows/merge-updates.yml` merges the pull request if CI passed (and the Windows sandbox's own tests, when those ran), and starts CI on `main`, which publishes the image. If CI failed twice (failed jobs get one more go), it leaves a comment and the old version stays. If it fails on `main`, nothing is published and it opens an issue.

A person merges these, and a comment on the pull request says so: a new major version (the bridges are numbered by date, so theirs don't count), and changes to `.github/workflows`, which GitHub doesn't let a workflow merge. A new PostgreSQL major version isn't offered at all, because it can't read the old one's data; that needs a dump and restore built into Honeycomb first.

Merging an update never touches a running server. It reaches people with the next Honeycomb image, and then waits on their Updates page, which backs up the databases before it changes anything. Bridges are the exception: they follow mautrix's releases directly (see [Bridges](#bridges)), usually before CI here has tested them, because networks break old bridges faster than Honeycomb is released. The tests can't sign in to WhatsApp, Signal and the rest, so a bridge that starts but no longer talks to its network would get through; the backup is the way back.

Honeycomb finds its own host data path by inspecting its own container (hostname, or `HONEYCOMB_CONTAINER`) and reading the source of the `/data` mount.

## The client API (for Nectar)

`internal/api/client.go`, under `/_honeycomb/client/v1` on the Matrix address. The generated proxy configs forward only `/_honeycomb/` to Honeycomb, so the admin pages stay on the LAN port. `GET info` is open (apps use it to find Honeycomb); the rest needs `Authorization: Bearer <Matrix access token>`. Honeycomb asks Synapse's `whoami` whose token it is (this works for MAS tokens too) and keeps the answer for 15 seconds, keyed by a SHA-256 of the token, so a token that was signed out can work here for that long. Guests, other servers' users and the service account are refused. `GET bridges` lists the enabled bridges; `bridges/{id}/provision/{path}` goes through the same `provisionAs` and route allow-list as the portal, with `user_id` set to the token's owner. Errors use the Matrix shape (`errcode`, `error`). `/.well-known/matrix/client` carries `"net.hive.honeycomb": {"api": ".../_honeycomb/client/v1"}`.

### Storage for apps

`internal/vault`, for apps that `info` answers `"store": 1`. Files are opaque: apps encrypt them and pick names that say nothing (`a-z0-9_-`, up to 100). `{app}` is one of a fixed list, now only `swarm`.

| Call | What it does |
| --- | --- |
| `GET store/{app}?after=<at>&wait=<seconds>` | `{"at", "items": {name: {"tag", "size"}}, "used", "limit"}`. With `after` still current, it waits for a change first, up to 50 seconds. |
| `GET store/{app}/{name}` | The file. Its version is in `ETag`. |
| `PUT store/{app}/{name}` | Needs `If-Match: "<tag>"`, or `If-None-Match: *` for a new one. Answers `{"tag"}`. |
| `DELETE store/{app}/{name}` | Needs `If-Match`. |

A version that has moved on gives 412 (`NET_HIVE_CHANGED`): the app reads, joins and tries again. Files can be 32 MB, and a person's total 2 GB unless `HONEYCOMB_APP_STORAGE_MB` says otherwise (507, `NET_HIVE_FULL`). Tags are random, so a restored backup can't pass for something newer. `index.json` in each folder is the truth; the files beside it are named `<name>.<tag>`. Backups pack `store.tar` from hard links made while writing is held up, so it's one moment in time. Changes aren't in the activity log. Deactivating an account keeps its files.

### Tools for AI models

For apps where people chat with AI models, now Swarm. All are off until the admin turns them on (**AI tools**), and `info` answers `"sandbox": 1` and `"search": 1` when they're on. `"office": 1` says the sandbox can work on documents and has `session` and `look` below. After an update, `sandbox` and `office` are 0 until the new image is here, so apps use what they have themselves. `"powershell": 1` says it has PowerShell and Terraform, and `"internet": 1` that the admin lets runs have `sites`. `"windows": 1` says runs can have `"system": "windows"`, and `"windowsDomain": 1` that they can have `"system": "windows-domain"`.

| Call | What it does |
| --- | --- |
| `POST sandbox/run` | `{"language": "python"\|"javascript"\|"bash"\|"powershell", "code", "seconds", "files": [{"name", "data"}], "session", "look": [], "sites": [], "system": "linux"\|"windows"\|"windows-domain"}`, files as base64. Answers `{"exitCode", "timedOut", "seconds", "output", "files", "leftOut", "looks", "notShown", "fresh", "kept", "already", "refused"}`, where `files` are the ones the code made or changed. `session` is 16 to 64 letters and digits that the app makes up: runs with the same one go on in the same folder, `files` are then only those in `outputs/`, and `fresh` says the folder was empty. A file sent again isn't put back over one that has been worked on, and `already` names those. `look` names pictures (or patterns like `page-*.jpg`) that come back in `looks`, for the model to see. `sites` are names on the internet that the person allowed this run to reach, and `refused` the ones it tried besides those. |
| `GET search?q=&page=&since=day\|month\|year&news=true` | `{"results": [{"title", "url", "text", "date"}], "answers", "silent"}`. `silent` names the search engines that didn't answer. 30 a minute for each person. |

A run can take longer than a proxy waits, so once it starts the answer begins: 200, then a space every ten seconds, then the JSON. A run that fails after that point says so with `errcode` and `error` in the body.

**The sandbox** (`internal/sandbox`). Every run is a new container that is removed afterwards. Without a `session` nothing is kept between runs, and the app sends the files again. With one, the container packs its folder into the answer (24 MB at most) and Honeycomb keeps it below `sandbox/kept` for the next run, until two hours after the last, encrypted with a key that's only in memory (`internal/box`). That goes by person and session, eight for each person, and it's gone when Honeycomb restarts or the sandbox is turned off. Honeycomb never unpacks it: the next container does. Code gets in through the container's standard input, as a tar file with its length in front, and results come out through its output (`docker.Converse`). Docker keeps no log of it, and `/in` and `/work` are memory, so nothing of a run touches the disk. The socket proxy allows attaching to a new container, but not running commands in one, and shouldn't. It has:

- no network at all, not even a private one, unless it was allowed some sites
- uid 10001, no capabilities, `no-new-privileges`, no setuid programs, Docker's own seccomp filter
- a read-only root, and one `tmpfs` of 512 MB for its files, so it can't fill the disk
- 2 GB of memory, two CPUs, 128 processes, 60 seconds unless asked for more, five minutes at most
- gVisor (`runsc`) when Docker has it. Without it the code shares the host's kernel, which is Docker's usual isolation and not a virtual machine's; the page says so.

**Internet for a run** (`internal/sandbox/internet.go`). A run with `sites` gets a Docker network of its own with one other container on it, the gate, which runs `internet.py` from the same image. The network is internal, and the server has no address on it either (`inhibit_ipv4`): an internal network alone would leave the server's own ports open to the code. So the gate is the only way out, whether or not a program respects the proxy settings it's given. The gate:

- passes on connections to the names in `sites`, exactly those, on ports 80 and 443
- looks each name up itself, refuses any that leads to a private, shared or reserved address, and connects to the address it checked, so a name can't change in between
- uses IPv4 only, as devices at home often have public IPv6 addresses
- stops after 3 GB, and prints what it turned away, which becomes `refused`

It doesn't look inside https, so it can't tell what is sent to an allowed site, or whether a site passes things on. That's why the person is asked, by the app. Turning it on needs a test on that very server: a run that reaches an allowed site, and fails to reach another one, the internet directly and the server. These runs get 4 GB of memory, 3 GB of it for files, and fifteen minutes at most; two run at once.

Three run at once, two for one person, and others wait up to a minute. The code can write whatever it likes as its answer, so nothing in an answer is trusted beyond its size: names are only names. The activity log notes who ran what language, never the code. The image is built from `internal/sandbox/image`. Its tag is a hash of those files, compiled into Honeycomb, so CI publishes it only when it changes and each Honeycomb finds the one that belongs to it.

**Workspaces** (`internal/sandbox/workspace.go`, `internal/sandbox/image/workspace.py`, `internal/pipe`). A sandbox that stays between commands, for a chat that works on code. `info` answers `"workspace": 1`, and `"preview": 1` if the browser is on too.

| Call | What it does |
| --- | --- |
| `POST workspace/<session>` | Starts it if it isn't there. `{"fresh": true}` says that it did, and it's empty. |
| `PUT` and `GET workspace/<session>/file?path=` | One file, as it is, up to 128 MB. Paths are below `/work`. |
| `POST workspace/<session>/run` | `{"command", "folder", "env": {}, "seconds", "sites": []}`. Runs it in bash. The answer is a line of JSON for each thing it says, `{"text"}`, an empty line now and then, and at the end `{"exit", "late", "folder", "refused"}`, where `folder` is where it was when it ended. Hanging up stops it. Without `seconds` it goes on until then. |
| `POST workspace/<session>/browser` | A throwaway browser that only reaches the workspace's own programs, as `localhost`, and the sites those may reach at that moment. It works as `POST search/browser` does, but everyone who asks for the same workspace's gets the same browser, and it goes a minute after the last of them left. |
| `DELETE workspace/<session>` | Ends it, with everything in it. |

It's closed in as a run is, but never has a network. Everything goes over its standard input and output, as many streams at once, each with room of its own so that one nobody reads doesn't hold up the rest. Programs get to the internet through a proxy on port 3128 in the container, which passes each connection to Honeycomb over that line. There it ends at `internal/gate`, which lets through the sites that a command running at that moment was allowed, on ports 80 and 443, and only to public IPv4 addresses. Nothing the container says is trusted: one that doesn't keep to the protocol is hung up on.

Each may use a sixth of the server's memory, at least 3 GB and at most 8, two thirds of it for files, and four CPUs. There are six at once, three for one person. One that nobody used for an hour ends, or earlier when someone else needs the room. Its files are only in memory, so Swarm takes out what has to last.

**The browser** (`internal/browser`). `info` answers `"browser": 1` and `"searchBrowser": 1` when it's on and its image is there.

| Call | What it does |
|---|---|
| `POST browser` | Starts the person's browser if it isn't running, and opens a line to it. The answer doesn't end: its first line is `{"line": "<name>"}`, each one after that is a message from Chromium (the DevTools Protocol, for the whole browser), and empty ones say it's still there. |
| `POST browser/<name>` | Messages for the browser, one to a line. |
| `POST search/browser` | Starts a new, empty browser for one question and opens a line to it, as `POST browser` does. What's said to it goes to `POST browser/<name>` too. When the line ends, its container and network are removed. |
| `DELETE browser` | Stops it and deletes everything it kept, sign-ins included. |

It's two one-way halves rather than a WebSocket because many reverse proxies only pass those on when they're told to. A line belongs to the person who opened it.

- *Apart.* Each person's browser has its own container, its own Docker network and its own file, named after a hash of their Matrix ID. Nothing is shared but the image.
- *What it keeps* (`shelf.go`). `/profile` is memory. The container fetches it from Honeycomb as a tar file over the browser's own network before Chromium starts, and hands it back once Chromium has ended, which Honeycomb waits for when it stops too. On the disk it's `browsers/<hash>.box`, encrypted with the key in `X-Honeycomb-Key`. Swarm here makes one for each person, keeps it with the rest that's theirs, and sends it each time a browser is opened. Honeycomb has it in memory only. Without a key it's a `.brief` file, encrypted with a key that goes when Honeycomb stops. A folder from before this is packed the first time, and deleted once the encrypted file is there.
- *For a question, a throwaway.* A page that's read to answer something may be out to steer the model that reads it. `Runner.Search` gives each question a container and network of its own, with a random name. Nothing of the person's goes in, nothing is asked of or handed to `shelf.go`, and it's removed with everything in it when the line ends, or after 20 minutes. Four run at once, two for one person, and others wait up to a minute. It's closed in the same way as the rest.
- *Closed in.* The network is internal and the server has no address on it, as with the sandbox's. Honeycomb joins it, and is the only way out: a proxy (`internal/gate`) that connects to public IPv4 addresses on the usual web ports, going by the address that's really connected to. Honeycomb's own pages don't answer on those networks (`Guard`).
- *Chromium's own sandbox* stays on, which needs a few system calls Docker doesn't allow by itself (`seccomp.json`, Docker's list, plus those). Where the server's kernel doesn't allow it, the browser runs without, and Test says so.
- *Up to date.* The image is pinned in `internal/images` like the others, so Dependabot raises it with Chromium's security fixes.

`tests/browser.sh` runs two people's browsers in real Docker and tries to get from one to the other, to Honeycomb and to the server.

**Windows** (`internal/sandbox/windows.go` and `internal/sandbox/windows`). A run with `"system": "windows"` takes PowerShell only and answers like any other. dockur's image installs Windows Server 2025 Core once, and after that only its QEMU is used.

- *Installing* (`build.py`, in a container that goes on without Honeycomb). Windows comes from Microsoft and is checked against a checksum, because dockur tries other people's copies when Microsoft's doesn't answer. `oem/setup.ps1` adds PowerShell 7, the admin modules and `agent.ps1`, which starts with Windows. Then the disk is started once the way runs do it. `base/about.json` is written last, so a base without it is never used.
- *The test domain*. Installing goes on with a second disk on top of the first. `domain.ps1` makes that copy the server of a new forest, `hive.test` (a name that's reserved for tests), and `people.ps1` fills it. A run with `"system": "windows-domain"` starts from this disk instead, on the domain's server and as a domain administrator. One machine is the whole domain, so nothing has to go over a network. Windows starts before its domain does, so there `start.ps1` waits for that and then starts `agent.ps1`.
- *A run* (`vm.py`). A new disk holds only what's different from the base, and goes with the container. The container has no capabilities beyond the two it gives up after opening `/dev/kvm`, a read-only root, a closed network of its own, and no ports. Code, files and answers go through a virtual serial port. Windows' network card leads to one address, which is the same gate as above for a run with `sites` and nobody for one without.
- *What goes over the port*: `agent.ps1` takes one script and runs it, which is `job.ps1` of the Honeycomb that runs now. So only changes to `oem/` need Windows installed again.
- `run.py` is the Linux sandbox's. It handles files and folders in the container; only the code itself runs in Windows. Here the job comes in through a folder and the answer goes out through the container's log, as the container has started long before, so both are on the disk until the run ends.
- A start takes a while, so after a run the next copy of the same kind is started and waits for 15 minutes.

Nothing in Windows is trusted: it's the code's own machine, and the code is an administrator there. `.github/workflows/windows.yml` installs it for real when something it depends on changes, and `TestRealWindows` tries to get out.

**Documents.** The image has what Claude uses for Word, Excel, PowerPoint and PDF files: LibreOffice, pandoc, Poppler, qpdf, Tesseract, docx and pptxgenjs for Node, fonts as wide as Office's, and in `/skills` [Anthropic's own instructions and scripts](https://github.com/anthropics/skills) for the four. Those are under the Apache License 2.0, unchanged, with the licence in each folder. The Dockerfile names the commit; nothing updates it by itself, so move it on by hand now and then. `TestReal/documents` goes through the whole way of working on the real image.

**Search** (`internal/stack/tools.go`) is SearXNG on Honeycomb's Docker network with no port on the host, a read-only root and no capabilities. Honeycomb asks it and passes on titles, addresses and excerpts. With `tools.search_url` set, Honeycomb asks the admin's own SearXNG instead and runs none. Any address goes, as only the admin sets it, but redirects aren't followed. What people's apps hear when it fails doesn't say where it is.

## AI access (MCP)

`internal/ai` serves an MCP endpoint (Streamable HTTP, stateless, the official Go SDK) at `<AI address>/mcp`.

- **Address.** The AI address is a path on the Matrix address (default `/ai`) or a host of its own, and shares port 8080 with the UI. `api.splitAI` looks at the `Host` header and path before anything else. On a host of its own, every request goes to the AI handler; on the Matrix address, only AI access's own paths do. Both get 404 while AI access is off. With a path, the OAuth and resource descriptions sit at `/.well-known/<name>/<path>`, where RFC 8414 and RFC 9728 put them, and also under the path itself. The generated proxy configs forward only `ai.PathPattern`. The settings refuse a host another service uses and paths Matrix uses, and the API refuses the host the admin is using at that moment.
- **Keys.** `hny_…`, 256 random bits, stored as SHA-256 hashes in `ai/keys.json`. A key carries its owner's Matrix ID and whether it may send; `send_message` isn't offered to read-only keys.
- **OAuth.** ChatGPT and Claude can't present an API key, so Honeycomb is also a small authorization server: dynamic client registration with signed, stateless client IDs, PKCE S256 only, `iss` in the response, and a consent page where the person pastes their API key. The access token (1 hour) and rotating refresh token belong to that key and end with it.
- **Sessions.** The first key signs in as its owner on a device of its own, "Honeycomb AI access": before MAS through the double puppeting appservice, with MAS through `mas-cli manage issue-compatibility-token` without admin rights. Every Matrix request uses that person's token, so Synapse enforces what they can see. Deleting the last key signs it out and deletes `ai/users/<hash>/`.
- **Encryption.** Opening encrypted chats always starts a fresh device. Either the recovery key opens secret storage, and Honeycomb checks that the cross-signing keys there match the published ones and signs the device itself; or another device verifies it by emoji (`approve.go`), signs it, and hands over the key backup's key through secret sharing. The recovery key and cross-signing keys aren't kept. The new device replaces the old one only once everything worked. mautrix-go does the cryptography (goolm, no cgo).
- **Locks.** What opens the message keys (the pickle key of `crypto-<device>.db` and the key backup's private key) is stored only sealed to each API key (`lock.go`). An API key's seed is HKDF of its secret and gives an HPKE key pair (ML-KEM-768 with X25519, AES-256-GCM); the public half is stored, so chats can be opened for keys that were made earlier. OAuth tokens each carry the seed, encrypted with the token. A request unlocks the chats in memory, and they close 15 minutes after the last one. The Matrix access token isn't locked: it reads nothing encrypted, and Synapse's data is on the same server anyway.
- **Message keys.** While chats are open, a sync that asks for no rooms receives message keys. While they're locked, Synapse queues them, and the first request waits up to 5 seconds for the queue. A fallback key keeps the device reachable when its one-time keys run out in the meantime. Missing keys come from the backup, and each send uses a fresh megolm session shared with the room's current devices.
- **Reading.** Chats come from Synapse's sliding sync, messages from `/messages`. Search looks through recent messages itself, since Synapse can't search encrypted text.

## The assistant (Swarm)

Service `swarm`, container `honeycomb-swarm`, image `ghcr.io/errordlien/swarm`, built from `server/` in the swarm repository. It's configured with environment variables only (`render.SwarmEnv`); its README lists them.

- **In Matrix** it's an application service with one account (`swarm.yaml`, `render.SwarmRegistration`). Its namespace is that account alone, so its token can't act as anyone else, and Synapse only sends it events from rooms it's in. The name is chosen once, and refused if somebody has it. It stays reserved, and hidden from the Users page, while Swarm is off.
- **Encryption.** The assistant's account has one device, made with MSC4190, and signs it with its own cross-signing keys. Synapse has no `/sync` for the account a registration names as its sender, so that's another one nobody uses, as with the bridges. Swarm gets message keys from a `/sync` that asks for no rooms, and events from transactions. New chats are encrypted from the start, and it turns encryption on in older ones, or starts a new one where it isn't allowed to. Message keys are only in memory, and the device is a new one at each start. `swarm/identity`, the cross-signing keys, vouches for it, so people's apps don't warn about it.
- **Its page** is at `/_honeycomb/swarm/` on the Matrix address. `api.splitSwarm` passes it through to the container before Honeycomb's own routes, and only when the request is for the Matrix host: on any other address the page would share an origin with the admin pages. Honeycomb's cookies and `Authorization` aren't passed on. The page has its own session, which starts with a one-time link.
- **Between the two**, Honeycomb calls `/internal/ticket` (a link for My account), `/internal/signout` (signing out everywhere, a new password) and `/internal/end` (a deactivated account), with a token only they have. That path is outside the page's, so it can't be reached through the proxy.
- **Containment.** What it does is up to a model and what the model reads. The container has no published port, `no-new-privileges`, only the four capabilities it needs to hand its folder to the service user, and 1 GB of memory. Swarm itself refuses connections to its own network and the host, and to private addresses unless `swarm.home_network` is on. With that on, ports published on the server's LAN address can be reached, as from any device at home. The Docker socket proxy is on another network.
- **What it keeps** is in `swarm/`, encrypted with a random key per person that's only in memory. `door.json` in their folder has copies of it, locked with a secret from their Matrix account's settings key (which their app hands over), with one Honeycomb holds, and with their browsers' and recovery code's. Until they've signed in once, it's made from or locked with `swarm.secrets.key` in `honeycomb.yaml`, which helps against a copy of the folder alone. None of it helps against someone with full control of the running server. Backups pack `swarm.tar` from a copy, since Swarm goes on writing.
- **Opening it after a restart** is `stack.Keys`. Swarm leaves those secrets at `PUT /api/swarm/keys` and gets them at `GET`, with its admin token. They name people by a hash, and open nothing without `door.json`. They're in memory, which covers a restart of either container, and Honeycomb waits up to 30 seconds for them before it replaces a running Swarm. For a reboot they're also in `swarm-keys.json`, encrypted with a random key that `internal/tpm` seals to the machine's TPM 2.0 with PCRs 0, 2, 4 and 7. Backups leave that file out. The TPM's storage is AES under a seed that never leaves it, so nothing on the disk rests on public-key cryptography.
- **The chip** is only given to `honeycomb-tpm`, a container from Honeycomb's own image that runs `honeycomb tpm`, answers one question over Honeycomb's network and is removed. Secrets travel there and not in its environment or output, which Docker writes to the disk. If sealing fails, nothing is written, and it's tried again five times over the next hours, then whenever Swarm next changes the keys. If unsealing fails, because the PCRs changed or it's another machine, people's apps open their assistants and the chip gets a new key, for how the machine starts now. Each person is added to it as they come by.
- **The app** knocks at `POST /_honeycomb/client/v1/swarm` with its Matrix token, which Honeycomb checks before it passes the question on to Swarm's `/internal/link`. It hears whether the assistant is locked, can open it, and gets what it takes to link with it. Swarm uses the sandbox, search and browser for people with its admin token and `X-Honeycomb-User`.

People's settings on that page are kept there, not in the synced settings, unless they sign in to Matrix on it.

## The web pages

`web/src/lib/pages.ts` lists every admin page once, in five groups (Overview, Messaging, People, AI, System). The side menu and the routing both come from it, so a new page is one line there, plus its id in `tests/pages.cjs`. The address is `#id`, or `#id/argument` (`#advanced/bridge-whatsapp`). Below 800 pixels the menu is behind a button. Someone signed in to their own page only gets no menu.

## Decisions to keep

- The local admin password stays, whatever sign-in is set up, and no setting turns it off. It's the way in when MAS, Synapse or the provider is down.
- Bridges are never public. Their provisioning APIs are only reached through Honeycomb's login proxies, and there's no `.well-known` for mautrix-manager.
- One instance of a bridge serves everyone; each person signs in to it with their own account. A second instance is only for keeping two sets apart.
- Bridge code stays upstream mautrix. Our own is only for what has no working bridge (WeChat, in `honeycomb-wechat`, which is no longer offered to new servers).
- Rebuilding a bridge is a button a person presses, never something that happens by itself.
- Settings have simple forms, and an Advanced view that's validated, applied with a health check and rolled back.

## Testing

`go test ./...` covers the logic. The scripts in `tests/` run the built image against real containers, and CI runs them all:

| Script | What it covers |
|---|---|
| `integration.sh` | Install, rollback, users, the portal, AI access, a bridge (including a message to its bot and the answer), push, calls, backup and restore. With `HC_PAGES=1` it also runs `pages.cjs`. |
| `pages.cjs` | Opens every admin page in a browser, on a desktop and a phone-sized window. |
| `bridges.sh` | Every other bridge, and pinning. |
| `import.sh`, `upgrade.sh` | Taking over an existing server, and updating from the Honeycomb before this one. |
| `swarm.sh`, `browser.sh`, `ai.sh` | The assistant, people's browsers, AI access against Synapse. |

No test signs a bridge in to a real network account or sends a message from a phone app.

`upgrade.sh` installs the version on `main` first, so a change to a default can pass in its own pull request and break the next one.

## Labels

Everything Honeycomb creates carries `net.hive.honeycomb.managed=true`. It refuses to replace a container with the same name that lacks this label, so it can't clobber something you set up by hand.

## Security notes

- The socket proxy limits Docker API sections, not individual containers. Honeycomb itself only touches containers it labelled, but anything that can reach the proxy can manage any container on the host. Keep the proxy on a network only Honeycomb joins (the compose file does).
- The local root admin password protects the UI. It's permanent and checked by Honeycomb alone (bcrypt in `honeycomb.yaml`), so it works when MAS, Synapse or the provider is down. Once sign-in goes through MAS and Honeycomb's address is set, the admin can also sign in with their Matrix account: Honeycomb is a confidential OAuth client in MAS (authorization code with PKCE, state in a signed 10-minute cookie), swaps the code with MAS over the Docker network, and only lets in the account linked as the admin. Linking happens once: whoever signs in with the Matrix ID set as the admin gets their portal, which asks for the admin password, and Honeycomb then remembers MAS's permanent ID (`sub`) for that account. The name alone never opens the admin side. Put the UI behind your LAN or VPN, not on the open internet.
- The LiveKit API secret and the call appservice tokens stay in `honeycomb.yaml`, `calls/livekit.yaml` and the registration file, and are never sent to the browser. The token service is public (apps need it) but only hands out tokens to people Synapse says are in the room.
- Provider client secrets and MAS's keys stay in `honeycomb.yaml` and `mas/config.yaml` (both `0600`) and are never sent to the browser.
- AI access is the one part of Honeycomb meant for the open internet. It's limited to its own paths, and to one person's chats per key. The keys to encrypted chats in `ai/users/` are locked with that person's API keys, so the files alone don't open them. Someone with root on the running server can still read them from memory while an assistant is connected, or catch an API key as it comes in. The folder is left out of backups.
- Sessions live on the server in `sessions.json` (mode 0600, only hashes of the tokens): 7 days for the admin side, 24 hours for the portal. Signing out, "Sign out everywhere", a new password, deactivating an account and a new admin password all end them at once, copies of the cookie included. An account deactivated or locked elsewhere loses its portal session within a minute. Backups leave the file out.
- Failed sign-ins are counted per address, and separately for a browser that signed in to that account before: it keeps a signed cookie for 180 days ([OWASP's device cookies](https://owasp.org/www-community/Slow_Down_Online_Guessing_Attacks_with_Device_Cookies)) that lets nobody in but gives it a count of its own. Strangers can't lock you out of a browser you use. Behind a reverse proxy everyone shares the proxy's address, unless `proxy.trusted` names it; only then is `X-Forwarded-For` believed, and only its last hop that isn't trusted itself. Private address ranges aren't trusted by default on purpose: anyone on the LAN, or any container, could then send a made-up address with every try and never be stopped. The Dashboard asks for the proxy's address when it sees one, unless it's a Docker gateway, which other visitors can arrive from too.
- `audit.jsonl` in the data folder (0600) records who changed what, one JSON object per line: sign-ins and failed ones, every admin change, sign-ins to My account, changes there and bridge logins that worked (up to 100 of each kind an hour per person, so nobody can fill the disk), how each job ended, assistants being connected and every message one sent (`internal/audit`). It names people, services and chats, never message texts, passwords, keys or phone numbers. Entries are only ever added, and backups include the file. Restoring one brings back that server's history and then adds the restore.
- API writes require `Content-Type: application/json` and a `SameSite=Strict` session cookie, which blocks cross-site requests.
- Honeycomb never terminates public TLS, so whether a connection uses post-quantum key exchange (`X25519MLKEM768`) is up to the reverse proxy. `internal/checks/pq.go` connects to each public address with Go's defaults and reports what the proxy picked; anything else is a warning, not a failure. This covers connections only: Matrix's end-to-end encryption isn't post-quantum until the spec is ([matrix-spec#2491](https://github.com/matrix-org/matrix-spec/issues/2491)).
