# Caddy

Honeycomb generates a Caddyfile block on **Proxy & checks**. For `tuparker.com` with Synapse at `matrix.tuparker.com` it looks like this:

```caddyfile
tuparker.com {
	header /.well-known/matrix/* Content-Type application/json
	header /.well-known/matrix/* Access-Control-Allow-Origin *
	respond /.well-known/matrix/server `{"m.server":"matrix.tuparker.com:443"}`
	respond /.well-known/matrix/client `{"m.homeserver":{"base_url":"https://matrix.tuparker.com"}}`
}

matrix.tuparker.com {
	reverse_proxy /_matrix/* honeycomb-synapse:8008
	reverse_proxy /_synapse/client/* honeycomb-synapse:8008
}
```

- If you already have a `tuparker.com` site block (for a website), add the four `.well-known` lines to it instead of creating a second block.
- Caddy gets TLS certificates on its own. Federation runs on 443 through the delegation, so you don't need to open port 8448.
- Reload with `caddy reload` (or restart the Caddy container), then run the checks in Honeycomb.
- With **AI access** on, the config sends its paths (such as `/ai/mcp`, `/ai/oauth/` and two `.well-known` ones) to Honeycomb on port 8080. They go in the block of your Matrix address, or in a block of their own if you gave AI access a separate host.
- Caddy 2.10 and newer use post-quantum key exchange (`X25519MLKEM768`) by default. A `curves` line in a `tls` block replaces that default, so leave it out. The checks in Honeycomb show what each address uses.

## Put Caddy on Honeycomb's network

The config sends to the containers by name (`honeycomb-synapse:8008` and so on), so Caddy's container has to be on the Docker network `honeycomb`, which Honeycomb creates. The **Proxy & checks** page shows which containers are on it.

- **Unraid 7.4 and newer:** edit Caddy's container and add `honeycomb` to its networks, next to the one it has.
- **Unraid before 7.4:** choose **Custom: honeycomb** as Caddy's network type. If Caddy had an address of its own (`br0`), it now shares the server's, so publish its ports 80 and 443 and point your router at the server. Unraid's own page uses those ports too, so you may need others, forwarded from 80 and 443 on the router.
- On any Unraid, turn on **Preserve user defined networks** under Settings > Docker (advanced view, with Docker stopped). Without it Unraid drops the network when Docker restarts, and Caddy doesn't start.
- **Docker Compose:** add the network to Caddy's service:

  ```yaml
  services:
    caddy:
      networks: [default, honeycomb]
  networks:
    honeycomb:
      external: true
  ```

- `docker network connect honeycomb caddy` does it at once, to try it out, but only until the container is recreated.

Unraid's default `bridge` network doesn't look up container names, so Caddy can't stay on that alone.

Everything on this network can open the services' internal ports, so only add your proxy to it.

### Caddy on another machine, on the host network or not in Docker

Enter this server's LAN address (such as `192.168.1.10`) as **Server address for the proxy** in Honeycomb's Settings. Honeycomb then opens the services' ports on this machine (Synapse's port from Settings, and the ones on the Sign-in, Push and Calls pages) and the config uses them. A port of 0 is never opened, so that service can only be reached by name.

Without an address those ports stay closed and free for something else. Two kinds are always open: Honeycomb's own page (8080, which its container sets, not Honeycomb) and the media ports for calls, unless you send those through Caddy as below.

If you set Honeycomb up before it worked this way, your ports stay open after the update, so a proxy that uses them keeps working. Once it runs on the new config, press **Close the ports** on the **Proxy & checks** page. Also change **Your proxy's address** in Settings if you had entered one, because Honeycomb then sees another address.

## Calls through caddy-l4

Audio and video for calls are raw TCP and UDP, so they normally go straight to LiveKit. With the [caddy-l4](https://github.com/mholt/caddy-l4) plugin Caddy can carry them:

1. Check that your Caddy has the plugin: `caddy list-modules` shows `layer4`. A Caddy without it refuses a Caddyfile with a `layer4` block, and with it every site in the file.
2. Turn on **Send audio and video through Caddy** on the **Calls** page. LiveKit gives up its media ports.
3. Publish the same ports on Caddy's container, 7881/TCP and 7882/UDP by default. On your router, forward them to Caddy.
4. Paste the new config. The `layer4` block belongs in the global options, the `{ }` block at the very top of the Caddyfile. There can be only one, so merge it into yours if you have one.

What to know first:

- It doesn't free the ports, it moves them from LiveKit to Caddy. The gain is that everything comes in through one place.
- The port numbers have to be the same on the router, Caddy and LiveKit, because LiveKit tells apps which address and port to use.
- Calls then depend on Caddy. In our tests a call survived a reload with a short gap and a restart with a longer one. caddy-l4 says itself that it's still in development and to expect breaking changes, so pin its version.
- To go back, take the ports off Caddy's container before you turn the option off, or LiveKit can't open them.

## Honeycomb's own page

If the proxy also serves Honeycomb's page (port 8080), keep that address on your home network or VPN. Then enter the proxy's address under **Settings**, so failed sign-ins are counted per visitor. Settings shows the address your visit came from. The proxy has to send `X-Forwarded-For` and `X-Forwarded-Proto`, which it does by itself.
