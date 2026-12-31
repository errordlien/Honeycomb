# nginx

Honeycomb generates the config on **Proxy & checks** with your names and upstream filled in. The important parts:

```nginx
server {
    listen 443 ssl;
    http2 on;
    server_name matrix.tuparker.com;
    ssl_certificate     /etc/ssl/matrix.tuparker.com/fullchain.pem;
    ssl_certificate_key /etc/ssl/matrix.tuparker.com/privkey.pem;

    location ~ ^(/_matrix|/_synapse/client) {
        resolver 127.0.0.11 valid=10s;
        set $honeycomb_upstream honeycomb-synapse:8008;
        proxy_pass http://$honeycomb_upstream;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
        client_max_body_size 100M;
    }
}
```

The `tuparker.com` server block gets two `location =` blocks that return the `.well-known` JSON.

- **Don't** add a trailing slash or path to `proxy_pass`. nginx would then decode and rewrite request paths, which breaks Matrix event IDs and room aliases.
- `resolver` and `set` make nginx ask Docker's DNS again as it runs. With a plain name it would keep the old address after Honeycomb replaces a container, and wouldn't start while one is missing.
- `client_max_body_size` follows the upload limit in Settings. Raise both together.
- Certificates: use certbot, acme.sh or Nginx Proxy Manager. If you use Nginx Proxy Manager, add a proxy host for `matrix.tuparker.com` pointing at `honeycomb-synapse` and port 8008, and paste the `.well-known` locations into the Advanced tab of the `tuparker.com` host.
- Test with `nginx -t`, reload with `nginx -s reload`, then run the checks in Honeycomb.
- With **AI access** on, the config sends its paths (such as `/ai/mcp`, `/ai/oauth/` and two `.well-known` ones) to Honeycomb on port 8080. They go in the block of your Matrix address, or in a block of their own if you gave AI access a separate host. Keep its `proxy_set_header Host` line: Honeycomb needs that name to tell AI access from its own pages.
- nginx uses post-quantum key exchange (`X25519MLKEM768`) by itself when it runs with OpenSSL 3.5 or newer and TLS 1.3 is on. `nginx -V` shows the version; the current official Docker images have it, Ubuntu 24.04 and Debian 12 packages don't. Don't add an `ssl_ecdh_curve` line for it: older OpenSSL doesn't know the name and nginx won't start. The checks in Honeycomb show what each address uses.

## Put nginx on Honeycomb's network

The config sends to the containers by name (`honeycomb-synapse:8008` and so on), so nginx's container has to be on the Docker network `honeycomb`, which Honeycomb creates. The **Proxy & checks** page shows which containers are on it.

- **Unraid 7.4 and newer:** edit nginx's container and add `honeycomb` to its networks, next to the one it has.
- **Unraid before 7.4:** choose **Custom: honeycomb** as nginx's network type. If nginx had an address of its own (`br0`), it now shares the server's, so publish its ports 80 and 443 and point your router at the server. Unraid's own page uses those ports too, so you may need others, forwarded from 80 and 443 on the router.
- On any Unraid, turn on **Preserve user defined networks** under Settings > Docker (advanced view, with Docker stopped). Without it Unraid drops the network when Docker restarts, and nginx doesn't start.
- **Docker Compose:** add the network to nginx's service:

  ```yaml
  services:
    nginx:
      networks: [default, honeycomb]
  networks:
    honeycomb:
      external: true
  ```

- `docker network connect honeycomb nginx` does it at once, to try it out, but only until the container is recreated.

Unraid's default `bridge` network doesn't look up container names, so nginx can't stay on that alone.

Everything on this network can open the services' internal ports, so only add your proxy to it.

### nginx on another machine, on the host network or not in Docker

Enter this server's LAN address (such as `192.168.1.10`) as **Server address for the proxy** in Honeycomb's Settings. Honeycomb then opens the services' ports on this machine (Synapse's port from Settings, and the ones on the Sign-in, Push and Calls pages) and the config uses them. A port of 0 is never opened, so that service can only be reached by name.

Without an address those ports stay closed and free for something else. Two kinds are always open: Honeycomb's own page (8080, which its container sets, not Honeycomb) and the media ports for calls, which don't go through a web proxy.

If you set Honeycomb up before it worked this way, your ports stay open after the update, so a proxy that uses them keeps working. Once it runs on the new config, press **Close the ports** on the **Proxy & checks** page. Also change **Your proxy's address** in Settings if you had entered one, because Honeycomb then sees another address.

## Honeycomb's own page

If the proxy also serves Honeycomb's page (port 8080), keep that address on your home network or VPN. Then enter the proxy's address under **Settings**, so failed sign-ins are counted per visitor. Settings shows the address your visit came from. The proxy has to send `X-Forwarded-For` and `X-Forwarded-Proto`, so its `location` needs `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;` and `proxy_set_header X-Forwarded-Proto $scheme;`.
