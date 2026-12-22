# Traefik

Honeycomb generates a file-provider config (`honeycomb.yml`) on **Proxy & checks**:

```yaml
http:
  routers:
    honeycomb-matrix:
      rule: "Host(`matrix.tuparker.com`) && (PathPrefix(`/_matrix`) || PathPrefix(`/_synapse/client`))"
      entryPoints: [websecure]
      service: honeycomb-synapse
      tls:
        certResolver: letsencrypt
    honeycomb-wellknown:
      rule: "Host(`tuparker.com`) && PathPrefix(`/.well-known/matrix`)"
      entryPoints: [websecure]
      service: honeycomb-wellknown
      tls:
        certResolver: letsencrypt
  services:
    honeycomb-synapse:
      loadBalancer:
        servers:
          - url: "http://192.168.1.10:8008"
    honeycomb-wellknown:
      loadBalancer:
        servers:
          - url: "http://192.168.1.10:8080"
```

- Traefik can't return a fixed response body, so `.well-known/matrix/*` goes to Honeycomb on port 8080. Honeycomb serves those two files publicly; the router only matches that path, so the rest of the Honeycomb UI is not exposed.
- Rename `websecure` and `letsencrypt` to match your entrypoint and certificate resolver.
- Put the file in your Traefik dynamic config directory (the `providers.file.directory` setting). Traefik picks it up without a restart.
- If you prefer Docker labels and Traefik runs on the same host, put Traefik on the `honeycomb` network and point the service at `honeycomb-synapse:8008`.
- With **AI access** on, the config sends its paths (such as `/ai/mcp`, `/ai/oauth/` and two `.well-known` ones) to Honeycomb on port 8080. They go in the block of your Matrix address, or in a block of their own if you gave AI access a separate host.
- Traefik 3.5 and newer use post-quantum key exchange (`X25519MLKEM768`) by default. `curvePreferences` in your TLS options replaces that default, so leave it out. The checks in Honeycomb show what each address uses.

## Honeycomb's own page

If the proxy also serves Honeycomb's page (port 8080), keep that address on your home network or VPN. Then enter the proxy's address under **Settings**, so failed sign-ins are counted per visitor. Settings shows the address your visit came from. The proxy has to send `X-Forwarded-For` and `X-Forwarded-Proto`, which it does by itself.
