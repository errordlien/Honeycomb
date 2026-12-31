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
          - url: "http://honeycomb-synapse:8008"
    honeycomb-wellknown:
      loadBalancer:
        servers:
          - url: "http://honeycomb:8080"
```

- Traefik can't return a fixed response body, so `.well-known/matrix/*` goes to Honeycomb on port 8080. Honeycomb serves those two files publicly; the router only matches that path, so the rest of the Honeycomb UI is not exposed.
- Rename `websecure` and `letsencrypt` to match your entrypoint and certificate resolver.
- Put the file in your Traefik dynamic config directory (the `providers.file.directory` setting). Traefik picks it up without a restart.
- With **AI access** on, the config sends its paths (such as `/ai/mcp`, `/ai/oauth/` and two `.well-known` ones) to Honeycomb on port 8080. They go in the block of your Matrix address, or in a block of their own if you gave AI access a separate host.
- Traefik 3.5 and newer use post-quantum key exchange (`X25519MLKEM768`) by default. `curvePreferences` in your TLS options replaces that default, so leave it out. The checks in Honeycomb show what each address uses.

## Put Traefik on Honeycomb's network

The config sends to the containers by name (`honeycomb-synapse:8008` and so on), so Traefik's container has to be on the Docker network `honeycomb`, which Honeycomb creates. The **Proxy & checks** page shows which containers are on it.

- **Unraid 7.4 and newer:** edit Traefik's container and add `honeycomb` to its networks, next to the one it has.
- **Unraid before 7.4:** choose **Custom: honeycomb** as Traefik's network type. If Traefik had an address of its own (`br0`), it now shares the server's, so publish its ports 80 and 443 and point your router at the server. Unraid's own page uses those ports too, so you may need others, forwarded from 80 and 443 on the router.
- On any Unraid, turn on **Preserve user defined networks** under Settings > Docker (advanced view, with Docker stopped). Without it Unraid drops the network when Docker restarts, and Traefik doesn't start.
- **Docker Compose:** add the network to Traefik's service:

  ```yaml
  services:
    traefik:
      networks: [default, honeycomb]
  networks:
    honeycomb:
      external: true
  ```

- `docker network connect honeycomb traefik` does it at once, to try it out, but only until the container is recreated.

Unraid's default `bridge` network doesn't look up container names, so Traefik can't stay on that alone.

Everything on this network can open the services' internal ports, so only add your proxy to it.

### Traefik on another machine, on the host network or not in Docker

Enter this server's LAN address (such as `192.168.1.10`) as **Server address for the proxy** in Honeycomb's Settings. Honeycomb then opens the services' ports on this machine (Synapse's port from Settings, and the ones on the Sign-in, Push and Calls pages) and the config uses them. A port of 0 is never opened, so that service can only be reached by name.

Without an address those ports stay closed and free for something else. Two kinds are always open: Honeycomb's own page (8080, which its container sets, not Honeycomb) and the media ports for calls, which don't go through a web proxy.

If you set Honeycomb up before it worked this way, your ports stay open after the update, so a proxy that uses them keeps working. Once it runs on the new config, press **Close the ports** on the **Proxy & checks** page. Also change **Your proxy's address** in Settings if you had entered one, because Honeycomb then sees another address.

## Honeycomb's own page

If the proxy also serves Honeycomb's page (port 8080), keep that address on your home network or VPN. Then enter the proxy's address under **Settings**, so failed sign-ins are counted per visitor. Settings shows the address your visit came from. The proxy has to send `X-Forwarded-For` and `X-Forwarded-Proto`, which it does by itself.
