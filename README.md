# Honeycomb

The Matrix server module of the Hive Network.

Honeycomb is a self-hosted Matrix server you run and configure entirely from a web UI: Synapse, its database, the mautrix bridges, login and push, all managed for you. [Nectar](https://github.com/errordlien/nectar) is the app that connects to it. Hive is the company behind both.

![Dashboard](docs/images/dashboard.png)

## Status

This is **milestone 7**: everything from M1 (the controller, a fresh install of Synapse and PostgreSQL, simple settings, the Advanced YAML editor with validation and automatic rollback, reverse proxy configs), M2 (the mautrix bridges) and M3 (sign-in through Matrix Authentication Service with any OpenID Connect provider, Sygnal push for Nectar, Matrix calls with screen sharing through LiveKit), M4 (users, usage and a page where each person connects their own bridges), importing an existing Synapse server and its bridges (M5), an Unraid template, daily backups with restore, and one-click updates (M6), plus bridge logins from inside Nectar (M7). See [the roadmap](#roadmap) for what comes next.

| Works now | Coming next |
|---|---|
| Fresh install wizard | |
| Import an existing Synapse and its bridges, with a dry run | |
| Unraid template, daily backups, restore into a fresh Honeycomb, one-click updates | |
| Connect bridges from inside Nectar (Android signs in to Messenger, Instagram and LinkedIn in the app) | |
| Synapse + PostgreSQL, pinned and health-checked | |
| Simple settings for the options that matter | |
| Advanced view: edit the real YAML, validate, apply, roll back | |
| Caddy, nginx and Traefik config, plus outside checks | |
| Post-quantum key exchange on every public address (your proxy does it; the checks show whether it does) | |
| Bridges: every mautrix bridge that runs in Docker (WhatsApp, Signal, Messenger, Instagram, LinkedIn, Google Messages, Telegram, Discord, Slack, X, Google Voice, Google Chat, Bluesky, Zulip, IRC), with logins in the browser | |
| A message, and a notification in Nectar, when a bridge signs you out or stops working | |
| Bridges follow the newest release by themselves, or stay on a version you pin | |
| Sign-in through MAS: passwords and any OIDC provider (Authentik, Google, GitHub), accounts moved over from Synapse | |
| Push for Nectar through Sygnal and Firebase, with a test button | |
| Users: create, invite, reset passwords, make admin, deactivate, with or without MAS | |
| Usage: CPU, memory, files and database per service; uploads and bridged accounts per person | |
| A page for everyone else: people sign in with their own Matrix account and connect their own bridges | |
| AI access: people connect ChatGPT, Claude, Lumo and others to their own chats with a personal API key (MCP) | |
| Swarm: an always-on assistant for everyone, in a chat in Nectar, with scheduled tasks that message you | |
| AI tools for Swarm: a closed-off sandbox to run code in, a browser for each person, and web search | |
| Voice and video calls and screen sharing in Matrix rooms (LiveKit + lk-jwt-service), for Nectar, Element and Element Call | |

## Install

Honeycomb runs as one container that starts the other services next to it, so it needs Docker access: the Docker socket, or a [socket proxy](https://github.com/linuxserver/docker-socket-proxy) that only allows container, image and network actions. Either way Honeycomb can start containers with any folder of the server mounted, so only give it to a machine you control; the proxy mostly stops it from running commands inside other containers.

### Unraid

1. In Unraid's **Docker** tab, open **Add Container** and paste this into **Template**:
   `https://raw.githubusercontent.com/errordlien/Honeycomb/main/deploy/unraid/honeycomb.xml`
   (or download [the template](deploy/unraid/honeycomb.xml) to `/boot/config/plugins/dockerMan/templates-user/my-Honeycomb.xml`).
2. Check the data folder (default `/mnt/user/appdata/honeycomb`) and the time zone, and press **Apply**.
3. Open the container's log (the icon in the Docker tab) for the one-time setup token, then open the Web UI.

Honeycomb's own services appear in the Docker tab as `honeycomb-synapse`, `honeycomb-postgres`, `honeycomb-bridge-whatsapp` and so on, with no template: manage them from Honeycomb, not from there. To use a socket proxy instead of the socket, remove the Docker socket path and set **Docker host** (advanced) to the proxy, such as `tcp://socket-proxy:2375`.

### Docker Compose (any Linux host, or Unraid with the Compose plugin)

```sh
curl -O https://raw.githubusercontent.com/errordlien/Honeycomb/main/deploy/docker-compose.yml
HONEYCOMB_DATA=/mnt/user/appdata/honeycomb docker compose up -d
docker compose logs honeycomb   # shows the one-time setup token
```

Open `http://<your server>:8080`, enter the setup token, choose an admin password and fill in the setup form.

`HONEYCOMB_DATA` must be an absolute path. Honeycomb's services are started by the host's Docker, which needs host paths for their volumes: Honeycomb asks Docker for the host path of its `/data` folder, and `HONEYCOMB_HOST_DATA_DIR` sets it by hand if that fails.

### Moving an existing server in

Choose **Import an existing server** in the setup form instead of filling it in. See [Importing](#importing) below. To bring back a Honeycomb from a backup, choose **Restore a backup** (see [Backups](#backups)).

### Then

1. Open **Proxy & checks**, copy the generated config into your reverse proxy ([Caddy](docs/proxy/caddy.md), [nginx](docs/proxy/nginx.md) or [Traefik](docs/proxy/traefik.md)) and reload it. It sends straight to Honeycomb's containers, so put the proxy's container on the `honeycomb` Docker network first; a proxy that can't join it uses the server's address instead, which you enter in Settings. Only then does Honeycomb open the services' ports on the host.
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

The **Bridges** page adds, turns on and off, and removes bridges. Each runs as its own container (`honeycomb-bridge-<name>`) on mautrix's own image, with its own PostgreSQL database.

![Bridges](docs/images/bridges.png)

- Set **your Matrix account** first. Bridge logins belong to it, and it's the bridges' admin.
- **Add** registers the bridge with Synapse (Synapse restarts), starts it and waits for it to report ready. If it doesn't, Synapse goes back to how it was.
- Bridges come set up the way Nectar expects: phone numbers on contacts so people merge across networks, encryption on, backfill on, and double puppeting so messages you send from the phone apps show as you.
- You can run two of the same kind, like the Messenger and Instagram pair, or a work and a personal WhatsApp. Name the second one (say `whatsappwork`) and its contacts get their own prefix (`@whatsappwork_…`).
- **Versions**: a bridge follows its newest release. Honeycomb looks for new ones every six hours and moves the bridges overnight, an hour after the scheduled backup hour (4 am unless you changed it). It backs up the databases first, and a release that doesn't start here is undone and not tried again by itself. **Version** on each bridge pins it to a release instead, or goes back to the newest. Images you set yourself are left alone, and `HONEYCOMB_UPDATE_CHECK=off` turns both the looking and the moving off. A release that starts but can't talk to its network any more isn't undone by itself, though an alert tells you when people's accounts lose their connection; pin the one before, or restore the backup.
- **Alerts**: when a bridge signs someone out, or stops working, Honeycomb sends them a message in a chat of their own, and Nectar on Android turns it into a notification with a sign-in button. It waits before saying anything (2 minutes for a lost login, 10 for a stopped bridge, 30 for a lost connection), so updates and brief drops stay quiet. The Bridges page has a test button and an off switch.
- **Monitor**: a live page with each bridge's health, CPU, memory, network and disk use. A bridge that hangs or keeps crashing is restarted after 2 minutes, and you get a message. If that doesn't help, or it took 3 restarts in 6 hours, Honeycomb leaves it alone and asks you. **Rebuild** then sets the bridge up again with the same version and settings. Its database stays, so nobody has to sign in again. Honeycomb never rebuilds a bridge by itself. To stop a bridge on purpose, turn it off on the Bridges page; one that's only stopped in Docker is started again after 10 minutes.
- **Telegram** needs your own API ID and hash, free from [my.telegram.org/apps](https://my.telegram.org/apps). **Discord** and **Google Chat** still run on mautrix's older frameworks: they log in and update like the rest, but Google Chat's chats aren't encrypted on your server, and Discord servers are added by sending the bridge bot `guilds`. **IRC** has no releases yet, so it runs mautrix's newest build. iMessage isn't here because its bridge only runs on a Mac.
- **Settings** on each bridge is a simple form for what people change: how much history to bring in, encryption for new chats, a space per account, contact name format, and each network's own options (WhatsApp history sync and status updates, Signal contact photos, and so on). It saves through the same checks and rollback as Advanced, as overrides.
- Bridge bots get Honeycomb's own avatars, uploaded to your server, instead of fetching mautrix's defaults from maunium.net.
- Each bridge has its own page in **Advanced** with the full `config.yaml`, history and automatic rollback. The keys that link it to Synapse and Honeycomb, and the contact prefix, are locked.
- **WeChat** can no longer be added. Our [bridge](https://github.com/errordlien/honeycomb-wechat) signs in through a project that has stopped, after reports of WeChat restricting accounts. A server that already has it keeps running it, with a warning to sign out and remove it.

## Sign-in

The **Sign-in** page moves sign-in from Synapse to [Matrix Authentication Service](https://element-hq.github.io/matrix-authentication-service/) (MAS). People then sign in with a password kept in MAS, with an outside OpenID Connect provider such as Authentik, Google or GitHub, or both. Nectar and Element X sign in through it, and everyone can see and sign out their devices at the sign-in address.

![Sign-in](docs/images/signin.png)

- Pick the **sign-in address**, its own hostname such as `https://auth.example.com/`. Point it at your server and add the lines from the **Proxy** page first: the sign-in host, plus the old-style login routes (`/_matrix/client/*/login`, `logout`, `refresh`) on your Matrix host.
- **Providers**: add one, copy the redirect address it shows into the provider (in Authentik, an OAuth2/OpenID provider and application), then paste the issuer, client ID and secret. **Test the issuer** checks the provider from your server and catches the usual mistakes, like a missing trailing slash or a provider that only signs with HS256.
- If Synapse already signs people in through a provider (after an import, for example), that provider is filled in for you. Add the redirect address it shows to the application you already have at the provider, then move.
- **Move sign-in to MAS** copies every account, password and signed-in device from Synapse, so nobody has to sign in again. Synapse stops for about a minute. If anything fails, Synapse starts again as it was. It's one-way: once accounts live in MAS, Synapse can't take them back.
- After that, provider and password changes restart MAS with the usual checks and rollback, and MAS has its own page in **Advanced**.
- Open sign-up and invite tokens on the **Settings** page apply to password accounts in MAS. People who sign in through a provider get an account the first time.
- **Signing in to Honeycomb**: set Honeycomb's own address on the Sign-in page and you can sign in to this admin UI with your Matrix account (the one set on the Bridges page) as well as with the admin password.
- **The root admin password is permanent.** It's a local login checked by Honeycomb itself, never through MAS, Synapse or a provider, so it keeps working when any of them is down. Signing in through MAS is an extra way in, not a replacement, and there's no setting that turns the password off.

## Push

The **Push** page runs [Sygnal](https://github.com/matrix-org/sygnal), which wakes Nectar through Firebase Cloud Messaging so notifications arrive when the app is closed. It wakes the Swarm app too, when the assistant here has an answer, a finished thread or a question. Google only learns that there's something, not what.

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
- **Appearance** picks a light or dark theme. It's kept in the person's Matrix account, so Nectar uses it too, and the other way round ([how](docs/SETTINGS-SYNC.md)). This works once the server has a bridge.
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
4. Forward the two media ports on your router to this server with the same numbers: **7881/TCP** and **7882/UDP** by default. All calls share these two ports. With Caddy's caddy-l4 plugin they can go [through Caddy](docs/proxy/caddy.md#calls-through-caddy-l4) instead.
5. **Test calls** checks LiveKit, the token service, what Synapse advertises and that it forwards token requests. **Proxy & checks** tests the addresses from outside.

What apps see:

- `GET /_matrix/client/v1/rtc/transports` returns `{"transports":[{"type":"m.livekit","url":"wss://rtc.example.com"},{"type":"livekit","url":"wss://rtc.example.com","livekit_service_url":"https://rtc.example.com/livekit/jwt"}]}`. The unstable `/_matrix/client/unstable/org.matrix.msc4143/rtc/transports` returns the same list as `rtc_transports`.
- `/.well-known/matrix/client` adds `"org.matrix.msc4143.rtc_foci":[{"type":"livekit","livekit_service_url":"https://rtc.example.com/livekit/jwt"}]` for older clients.
- Tokens come from Synapse's `/_matrix/client/v1/rtc/livekit/get_token` (forwarded to lk-jwt-service) or straight from `https://rtc.example.com/livekit/jwt/sfu/get` and `/get_token`.

By default people on other Matrix servers can join your calls but send their own media through their own server; tick the option to let them use yours.

## Nectar

Nectar finds Honeycomb by itself and adds **Settings > Bridges** (on Windows, **Bridges** in the menu). People connect WhatsApp, Signal, Messenger, Instagram, LinkedIn and the rest there, as themselves, without opening Honeycomb's page. On Android, cookie logins open the network's own sign-in page inside Nectar and hand the login to the bridge, so nobody copies cookies by hand.

This needs one extra line in your reverse proxy: `/_honeycomb/` on the Matrix address goes to Honeycomb's port 8080. The configs on the **Proxy** page include it. Only Honeycomb's app API answers there, never the admin pages, and every call needs the person's own Matrix access token. `/.well-known/matrix/client` says where it is (`net.hive.honeycomb`).

## Swarm

### The assistant

The **Swarm** page gives everyone on the server an assistant that's always on. People write to it in an ordinary chat, from Nectar or any Matrix app, and can link it to the [Swarm](https://github.com/errordlien/swarm) app. Ask it for something later or regularly, such as "every weekday at 7, tell me what's on", and it does that by itself and sends you a message.

1. Turn it on. Synapse restarts once. The page it needs is under `/_honeycomb/swarm/` on the Matrix address and uses the line your proxy already has for Nectar.
2. Each person opens **My account > Open my Swarm page** and adds a model: any OpenAI-compatible service with their own key, or one on your home network if you allow that on the Swarm page. Tool servers (MCP) are connected there too.
3. The assistant starts a chat. Write "settings" in it to get back to the page.

Good to know:

- The chat is end-to-end encrypted, so Synapse and its database only have scrambled messages. The assistant has to open them to answer, and it runs here, so it has the keys in memory while it runs. What people write also goes to the company behind the model they picked.
- Watches set up in the Swarm app's channels can run here instead of on a phone or PC. Link the app to the assistant, then pick it under **Runs on**. Reports go in the channel and in the person's chat with the assistant.
- **It does the work of the Swarm app.** Someone who signs in there with their Matrix account gets their chats, settings, sign-ins and password manager on this server, and the app only shows them. Models, folders and the home network of their phones and PCs are used through the app.
- **Only their account opens what it saves.** Once they've signed in with the app or on the assistant's page, what it keeps for them is encrypted with a key that only their Matrix account's own encryption opens. A copy of the drive, a backup or Honeycomb's settings can't open any of it. That's 256-bit symmetric encryption throughout, which a quantum computer doesn't break. Losing every signed-in device and the account's recovery key loses it.
- **Restarts and updates lock nobody out.** Honeycomb holds a key for each person in memory, and hands it back when Swarm restarts. For when the whole machine was off, it saves them locked to the machine's security chip (TPM 2.0), which opens them only on this machine and only if it started the same way. Without a chip, or after an update of the machine's firmware or boot loader, each person's apps open theirs when they next come by, by themselves. A phone in a pocket can take half an hour. That also locks their key to the chip again, so the next reboot is back to normal for them. The **Swarm** page shows which of the two it is. People can turn this off on their own page, and then only their apps open it.
- **What that doesn't protect from.** Somebody who takes the whole machine, and not only its drive, can start it, and the chip will open the keys as usual. Encrypt the drives as well if that matters, in Unraid by picking an encrypted file system for the array or pool. That also covers Synapse's database, with who writes to whom and when, which Honeycomb doesn't encrypt.
- Someone with full control of the server could still get at an assistant that's running and unlocked, so people have to trust whoever runs it that far.
- Chats from before the assistant could encrypt are encrypted from then on. What was already in them stays as it was.
- It sees its own chat with each person and no others.
- Once the Swarm app is linked, it can read the docs of the person's projects, and keeps them up to date as they talk. It doesn't ask first for that, but earlier versions are kept. Scheduled tasks and watches only read them.
- It follows the instruction files from the Swarm app: the four that come with it, as the person changed them, and their own. They're changed in the app, not on the assistant's page.
- Before it uses a tool, it shows what it wants to send and waits for a yes, unless the person has allowed that tool for good. Tasks stop for the day at 500,000 tokens per person, until they change that.
- It runs without a port, without Docker access and without most of a container's usual rights, and can't connect to this server's own containers directly. It reaches your home network only if you allow that, which includes whatever this server shows there.
- Scheduled backups, and ones made by hand, include it. The key is in Honeycomb's settings, so keep the whole backup together. What people signed in to the Swarm app have in it only opens with their account, so after a restore on another machine their apps open it when they come by. The keys to the encrypted chat are never saved, so a message sent while the assistant restarts has to be sent again. It asks for it.

### Storage for the app

[Swarm](https://github.com/errordlien/swarm) can keep a person's chats, projects and memory here, so they survive a reinstall and stay the same on all their devices. Swarm encrypts them first with a key only the person's devices have, so neither Honeycomb nor its admin can read them, and losing both the devices and the recovery key loses the chats. Each person can keep 2 GB, in `store/` in the data folder, where a file called `owner` says whose each folder is. `HONEYCOMB_APP_STORAGE_MB` changes the limit, and `0` turns this off. Nothing more is taken once the disk has less than 2 GB free. Scheduled backups, and ones made by hand, include it.

It uses the same `/_honeycomb/` line in your reverse proxy as Nectar. On nginx, copy that block again from the **Proxy** page: it now allows bigger uploads.

## AI access

The **AI access** page lets people connect ChatGPT, Claude, Lumo or any other assistant that speaks [MCP](https://modelcontextprotocol.io/) to their own chats, to list and search them, read messages and answer. It's off until the admin turns it on.

![AI access](docs/images/ai-access.png)

1. Pick the AI address and **turn AI access on**. It can be a path on your Matrix address, such as `https://matrix.example.com/ai/` (the default), or a subdomain of its own, which also needs a DNS record. Assistants like ChatGPT and Claude connect from their own servers, so this address has to be reachable from the internet. Honeycomb answers nothing but AI access there: its own pages stay where they are.
2. Update your proxy from the **Proxy** page and run the checks. On the Matrix address that's a few lines in the block you already have.
3. Each person makes API keys on **My account**, one per assistant, either read only or read and send. A key reaches the chats of the person who made it and nobody else's, is shown once, and stops working the moment it's deleted. Making one needs a sign-in to Honeycomb from the last 30 minutes.
4. Encrypted chats, which includes bridged WhatsApp, Signal and Messenger chats, stay closed until the person approves it on the same card, the way they would approve a new phone: by comparing emoji with a device they're signed in on, or with their recovery key, which is used once and not stored. It counts for the keys they have at that moment; a key made later needs approving too.

How each assistant takes the key (December 2026):

| Assistant | How it connects |
|---|---|
| ChatGPT | Has no field for an API key. Add an app with the address and OAuth; Honeycomb's sign-in page opens and you paste the key there. |
| Claude | Add a custom connector with the address, press Connect and paste the key on Honeycomb's page. |
| Lumo | Desktop app only. Add an MCP server with the address. Its docs don't say how it signs in. It runs actions without asking by default, so set `send_message` to ask first or use a read-only key. |
| Anything else, such as scripts and coding agents | `Authorization: Bearer hny_…` or `X-API-Key: hny_…` on `https://matrix.example.com/ai/mcp`. |

Before you turn it on, know that:

- Whatever an assistant reads goes to the company that runs it, including what other people wrote.
- What opens someone's encrypted chats is locked with their API keys, and Honeycomb doesn't keep those. A copy of the server's disk can't read the chats. While an assistant is connected, and for 15 minutes after, the server does have them open in memory, so people still have to trust whoever runs it.
- A message can try to talk an assistant into something. Honeycomb tells assistants to treat messages as text and not as instructions, and limits each person to 20 sent messages a minute, but keep your assistant asking before it sends.
- API keys and AI sessions aren't in backups. After a restore, people make new keys.

## AI tools

The **AI tools** page lends a few things to the AI models people chat with in Swarm, on their phones too. All are off until the admin turns them on, and then everyone with an account here can use them.

- **Code sandbox.** A model can run Python, JavaScript, PowerShell, Terraform and shell commands to work on data, draw charts and check its own code. It can also change and make Word, Excel, PowerPoint and PDF files the way Claude does, with LibreOffice to look at the finished pages and [the instructions and scripts Anthropic publishes](https://github.com/anthropics/skills). Each run gets a container of its own with no network, only the files sent with it, and limits on memory, processor and time. The code and files are sent to this server. They stay in memory for as long as the run takes, and a chat's working folder is encrypted on the disk, with a key that's only in memory, until two hours after it was last used. The sandbox is a big download, between 1 and 2 GB on disk. Containers share the server's Linux kernel, so if you give accounts to people you don't know, install [gVisor](https://gvisor.dev/docs/user_guide/install/) for Docker first; Honeycomb uses it when it's there.
- **Internet for the sandbox.** A separate switch, off until you turn it on. It lets code download PowerShell modules, Terraform providers and packages, and check commands against the real thing. Swarm asks the person first and names the sites, and a run reaches only those: not other sites, your home network or this server. Code with internet can also send out the files and text it was given, so only allow sites you trust. What you've opened to the whole internet at your own public address counts as a site like any other, once someone allows it by name. A run with internet can use 4 GB of memory for up to fifteen minutes; two can run at once, one for each person.
- **Browser.** A model can use websites for a person: open pages, click and fill in forms, while they watch in Swarm or step in. Each person gets a browser of their own in its own container, which starts when it's needed and stops ten minutes after its last use. It reaches the public internet, and not your home network or this server. What you've opened to the whole internet at your own public address counts as a site like any other. What it keeps, such as sign-ins, is in memory while it runs, 768 MB at most. Afterwards it's on the disk, encrypted with a key that only the person's Swarm on this server has. For someone who doesn't use that, it goes when Honeycomb restarts. It isn't in backups, and someone in control of the running server could still get at it. If the power goes while a browser is open, it's as it was the last time it closed. Each person can use a browser on their own PC instead. Looking something up never uses that browser: Swarm gets a new, empty one for each question, in a container of its own that's deleted afterwards, so a page finds no cookies, sign-ins or history there.
- **Workspaces.** When Swarm works on code, the chat can have a sandbox that stays: what was installed is still there for the next command, an app can keep running in it, and you can look at that app beside the chat if the browser is on too. It comes with the code sandbox, and uses the internet by the same rules. Each can use a sixth of the server's memory, between 3 and 8 GB, and stops an hour after it was last used.
- **Windows sandbox.** For PowerShell that only works on Windows, such as the ActiveDirectory, GroupPolicy, DNS, DHCP and Hyper-V modules. Honeycomb installs Windows Server 2025 once, in a virtual machine run by [dockur/windows](https://github.com/dockur/windows). Each run gets a fresh copy of it, which is deleted afterwards, and which can reach only the sites the person allowed, like the Linux sandbox. Unlike there, that copy and the files sent with a run are on the disk as they are until it ends, because Windows doesn't fit in memory.
  - It needs a 64-bit Intel or AMD server with virtualisation turned on in its BIOS, 45 GB of free disk while it installs (about 15 GB after that), and 7 GB of free memory or more. A run uses 4 to 8 GB, and a copy stays ready for 15 minutes after the last run.
  - Installing downloads about 9 GB and then takes around three quarters of an hour. It goes on by itself.
  - It comes with a throwaway test domain, `hive.test`, with a dozen made-up people, their groups and computers, and one policy. Code that needs a domain runs on that domain's own server, as its administrator, so it can try things like `Get-ADUser` and `New-GPO` for real. Each run starts with the same domain again. It isn't connected to any real domain, and there are no other servers in it.
  - It's Microsoft's free evaluation, which ends after 180 days and is for trying things out, not for production. Read Microsoft's terms. Honeycomb stops using it when it ends, and **Install it again** starts over. Honeycomb can't use a licence of your own yet.
- **Web search.** Runs [SearXNG](https://docs.searxng.org/), which asks several search engines and needs no account or key. They see your server's address and the search, not who asked. They sometimes turn a busy server away for a while. If you already have a SearXNG, pick **Use a SearXNG I already have** and enter its address, and Honeycomb doesn't run one. Yours needs `json` in its settings.yml, under `search: formats:`.

## Keeping it private

- Honeycomb's own page runs the whole server, so keep it on your home network or a VPN such as Tailscale or WireGuard. Nothing but the addresses on the Proxy page needs to be reachable from the internet.
- Open it over https through your reverse proxy. On plain http, others on the same network could read the passwords typed into it, and the page says so.
- Behind a reverse proxy, enter the proxy's address in Settings. Failed sign-ins then count against the visitor who made them, not against everyone.
- To open the admin side with your Matrix account, sign in with it and enter the admin password once. The admin password itself always works.
- **Sign out everywhere** ends every admin sign-in on every browser. A new admin password ends everyone's.

## Backups

The **Backups** page backs up every night at 3am by default (the `TZ` variable's time) and keeps the last seven. A backup is a folder named `honeycomb-YYYYMMDD-HHMMSS` that holds:

- a dump of each database (Synapse, MAS and every bridge), made while everything keeps running;
- the data folder without the database files and uploads: Honeycomb's settings and secrets, the admin password, the signing key, every config and override, and the bridges' own files;
- the uploads (`media.tar`), only if you tick **Include uploaded files**, since every backup holds a full copy;
- what the assistant keeps (`swarm.tar`), if you use it;
- `manifest.json`, which says when and by which Honeycomb version it was made.

The default folder is `backups` inside the data folder. Pick one on another disk, or copy it off the machine, so a dead disk doesn't take the backups too. On Unraid a share such as `/mnt/user/backups/honeycomb` works well.

A backup holds every secret of the server, so only its owner can open the folder, and you can set a **backup password** on the same page to encrypt new backups. Set one if the backups leave the machine or sit on a share others can open. Keep it somewhere else, such as a password manager: without it an encrypted backup can't be restored. The files are in the [age](https://age-encryption.org) format, so `age -d postgres/synapse.dump.age` opens them without Honeycomb. `manifest.json` stays readable; it holds the server's name, the time and the database names.

`audit.jsonl` in the data folder lists who changed what and when: sign-ins, admin changes, restores, and every message an AI assistant sent for someone. It's one line of JSON per entry, never holds passwords or message texts, and is part of the backup.

To restore, start a fresh Honeycomb with an empty data folder, create the temporary admin, choose **Restore a backup** and point it at the backup folder. It brings everything back as it was, including the admin password from the backup, and starts every service. Without `media.tar`, copy `synapse/media_store` back yourself. WeChat logins aren't in backups, so scan a new QR code for those.

## Updates

Each Honeycomb release is tested with particular versions of Synapse, MAS, Sygnal, LiveKit, Swarm and the bridges. After you update Honeycomb (on Unraid: **apply update** in the Docker tab), the **Updates** page lists the services with a newer tested version. **Back up and update** backs up the databases, then moves each service over, and a service that doesn't start on the new version goes back to the old one. Nothing moves to a new version until you click that, the bridges included. An image you set yourself in the Advanced view is left alone. PostgreSQL isn't updated here, since a new major version needs its data moved.

The page also tells you when a new Honeycomb release is out. It asks GitHub at most every six hours; set `HONEYCOMB_UPDATE_CHECK=off` to stop that.

## Releases

Honeycomb is pre-1.0: versions start at 0.0.1 and are marked as pre-releases. The `VERSION` file names the next release; when a commit on `main` carries a version that has no tag yet, CI publishes `ghcr.io/errordlien/honeycomb:v<version>` and creates the GitHub release and tag. Other `main` builds are published as `latest` and report themselves as `v<version>+<commit>`. The Unraid template follows `latest`; pin a version tag instead if you'd rather update only on releases.

## Development

```sh
cd web && npm ci && npm run build && cd ..   # build the UI into web/dist
go test ./...
HONEYCOMB_DATA_DIR=/tmp/hc HONEYCOMB_HOST_DATA_DIR=/tmp/hc go run ./cmd/honeycomb
```

For UI work, run `npm run dev` in `web/` (it proxies `/api` to `127.0.0.1:8080`).

`tests/integration.sh <image>` does a real install behind the socket proxy, then checks validation, apply and rollback, and adds, edits, rolls back and removes a WhatsApp bridge (`SKIP_BRIDGES=1` skips that part), then moves sign-in to MAS and checks that sessions and passwords survive (`SKIP_MAS=1` skips that), then sets up push with a made-up Firebase key, turns calls on, checks what Synapse advertises, rolls back a broken LiveKit config and turns calls off, and finally makes backups, checks the updates list, and restores the newest backup into a fresh Honeycomb that finds its own host folder. CI runs it on every pull request. It also turns AI access on and uses a key over MCP before and after the move to MAS. `tests/upgrade.sh <old image> <new image>` installs with one Honeycomb and updates every service with another. `HC_KEEP=1` leaves a passing run up on port 18080 (admin password `integration-test-pw`) to try the UI against.

`tests/import.sh <image>` builds an old server the usual Docker way (Synapse, PostgreSQL and a WhatsApp bridge, each in its own container on its own network), fills it with accounts, a room, a message and an upload, then imports it into a fresh Honeycomb and checks that passwords, old access tokens, messages, media, the signing key and the bridge's identity, settings and data all came across. CI runs it too.

`tests/swarm.sh <image>` turns the assistant on, opens somebody's page, checks what has to stay closed, and restores a backup of it. `HC_SWARM_IMAGE` tries another Swarm image.

`tests/ai.sh` starts a throwaway Synapse and tests AI access against it: API keys, the MCP tools, and encrypted chats opened with a recovery key and key backup. It needs only Docker and Go.

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how it fits together.

## Roadmap

1. **M1** Core and fresh install
2. **M2** Bridges, with Nectar's settings preset and browser logins
3. **M3** MAS login with any OIDC provider, Sygnal push, and Matrix calls
4. **M4** Users and usage: create users, CPU, memory and storage per service and per user, bridges per user, and a page for every user
5. **M5** Import and migrate an existing Synapse and its bridges
6. **M6** Ready for others: Unraid template, backups, updates, docs
7. **M7** Nectar integration: bridge logins from inside the app (this release)
8. Later: Synapse workers

## Licence

[AGPL-3.0](LICENSE). Synapse, PostgreSQL and the bridges keep their own licences and run as their upstream images.
