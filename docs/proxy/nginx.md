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
        proxy_pass http://192.168.1.10:8008;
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
- `client_max_body_size` follows the upload limit in Settings. Raise both together.
- Certificates: use certbot, acme.sh or Nginx Proxy Manager. If you use Nginx Proxy Manager, add a proxy host for `matrix.tuparker.com` pointing at the Synapse port, and paste the `.well-known` locations into the Advanced tab of the `tuparker.com` host.
- Test with `nginx -t`, reload with `nginx -s reload`, then run the checks in Honeycomb.
- With **AI access** on, the config sends its paths (such as `/ai/mcp`, `/ai/oauth/` and two `.well-known` ones) to Honeycomb on port 8080. They go in the block of your Matrix address, or in a block of their own if you gave AI access a separate host. Keep its `proxy_set_header Host` line: Honeycomb needs that name to tell AI access from its own pages.
- nginx uses post-quantum key exchange (`X25519MLKEM768`) by itself when it runs with OpenSSL 3.5 or newer and TLS 1.3 is on. `nginx -V` shows the version; the current official Docker images have it, Ubuntu 24.04 and Debian 12 packages don't. Don't add an `ssl_ecdh_curve` line for it: older OpenSSL doesn't know the name and nginx won't start. The checks in Honeycomb show what each address uses.

## Honeycomb's own page

If the proxy also serves Honeycomb's page (port 8080), keep that address on your home network or VPN. Then enter the proxy's address under **Settings**, so failed sign-ins are counted per visitor. Settings shows the address your visit came from. The proxy has to send `X-Forwarded-For` and `X-Forwarded-Proto`, so its `location` needs `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;` and `proxy_set_header X-Forwarded-Proto $scheme;`.
