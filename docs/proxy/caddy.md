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
	reverse_proxy /_matrix/* 192.168.1.10:8008
	reverse_proxy /_synapse/client/* 192.168.1.10:8008
}
```

- If you already have a `tuparker.com` site block (for a website), add the four `.well-known` lines to it instead of creating a second block.
- Caddy gets TLS certificates on its own. Federation runs on 443 through the delegation, so you don't need to open port 8448.
- `192.168.1.10:8008` is the machine running Honeycomb and the Synapse port from Settings. If Caddy runs in Docker on the same host, you can instead put it on the `honeycomb` network and use `honeycomb-synapse:8008`, then set the Synapse port to 0.
- Reload with `caddy reload` (or restart the Caddy container), then run the checks in Honeycomb.
- With **AI access** on, the config sends its paths (such as `/ai/mcp`, `/ai/oauth/` and two `.well-known` ones) to Honeycomb on port 8080. They go in the block of your Matrix address, or in a block of their own if you gave AI access a separate host.
- Caddy 2.10 and newer use post-quantum key exchange (`X25519MLKEM768`) by default. A `curves` line in a `tls` block replaces that default, so leave it out. The checks in Honeycomb show what each address uses.

## Honeycomb's own page

If the proxy also serves Honeycomb's page (port 8080), keep that address on your home network or VPN. Then enter the proxy's address under **Settings**, so failed sign-ins are counted per visitor. Settings shows the address your visit came from. The proxy has to send `X-Forwarded-For` and `X-Forwarded-Proto`, which it does by itself.
