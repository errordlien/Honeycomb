"""The only way out for a run that may use the internet.

It runs in a container of its own beside the run, which has no other route: not
to this server, not to the home network and not to other sites. SITES names the
ones it lets through, and an address only counts if it's on the public internet,
so a name that leads home gets nowhere. IPv4 only, because home networks often
use public IPv6 addresses. It prints each site it turned away.
"""

import asyncio
import ipaddress
import json
import os
import re
import socket
import time

SITES = set(json.loads(os.environ["SITES"]))
PORTS = {80, 443}
PORT = 3128
MOST = 3 << 30  # bytes, both ways together
AT_ONCE = 100
IDLE = 300
PIECE = 65536

turned_away = set()
moved = 0
visitors = 0


class No(Exception):
    def __init__(self, status, why):
        self.status, self.why = status, why


def site(host):
    return host.lower().removesuffix(".")


async def way(host, port):
    """Connects to a site, if this run may."""
    host = site(host)
    if host not in SITES or port not in PORTS:
        shown = host if port in PORTS else f"{host}:{port}"
        if shown not in turned_away and len(turned_away) < 50 and len(shown) < 260:
            turned_away.add(shown)
            print(json.dumps(shown), flush=True)
        raise No("403 Forbidden", f"This run may not reach {shown}.")
    try:
        found = await asyncio.get_running_loop().getaddrinfo(host, port, family=socket.AF_INET, type=socket.SOCK_STREAM)
    except OSError:
        raise No("502 Bad Gateway", f"{host} wasn't found.")
    addresses = [a[4][0] for a in found]
    for address in addresses:
        ip = ipaddress.ip_address(address)
        if not ip.is_global or ip.is_multicast or ip.is_reserved:
            raise No("403 Forbidden", f"{host} is on a private network.")
    for address in addresses[:4]:
        try:
            # The address that was checked, not the name again.
            return await asyncio.wait_for(asyncio.open_connection(address, port), 15)
        except (OSError, asyncio.TimeoutError):
            pass
    raise No("504 Gateway Timeout", f"{host} didn't answer.")


async def pour(source, into, last):
    """One direction. last holds when either of the two last moved something."""
    global moved
    while True:
        try:
            part = await asyncio.wait_for(source.read(PIECE), IDLE)
        except asyncio.TimeoutError:
            if time.monotonic() - last[0] < IDLE:
                continue  # a download, where only the other side talks
            raise
        if not part:
            break
        last[0] = time.monotonic()
        moved += len(part)
        if moved > MOST:
            os._exit(3)
        into.write(part)
        await into.drain()
    if into.can_write_eof():
        into.write_eof()


def outer():
    """This container's address on Docker's usual network, which others are on too."""
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        try:
            s.connect(("1.1.1.1", 443))  # sends nothing
            return s.getsockname()[0]
        except OSError:
            return None


async def meet(reader, writer):
    global visitors
    if writer.get_extra_info("sockname")[0] == outer():
        writer.close()  # not the run
        return
    visitors += 1
    out = None
    try:
        if visitors > AT_ONCE:
            raise No("503 Service Unavailable", "Too many connections at once.")
        head = await asyncio.wait_for(reader.readuntil(b"\r\n\r\n"), 30)
        lines = head.decode("latin-1").split("\r\n")
        method, target, version = lines[0].split(" ")
        if method == "CONNECT":
            host, _, port = target.rpartition(":")
            source, out = await way(host, int(port))
            writer.write(b"HTTP/1.1 200 OK\r\n\r\n")
        else:
            # Plain http. One request to a connection, so each one is checked.
            parts = re.fullmatch(r"http://([^/?#:@\[\]\s]+)(?::(\d{1,5}))?([/?][^\s#]*)?", target, re.IGNORECASE)
            if not parts:
                raise No("400 Bad Request", "That isn't an address this can open.")
            host, port, path = parts[1], int(parts[2] or 80), parts[3] or "/"
            source, out = await way(host, port)
            skip = ("proxy-", "connection:", "keep-alive:", "host:")
            kept = [line for line in lines[1:-2] if not line.lower().startswith(skip)]
            path = path if path.startswith("/") else "/" + path
            name = site(host) + (f":{port}" if port != 80 else "")
            out.write("\r\n".join([f"{method} {path} {version}", f"Host: {name}", *kept, "Connection: close", "", ""]).encode("latin-1"))
        last = [time.monotonic()]
        both = [asyncio.ensure_future(pour(reader, out, last)), asyncio.ensure_future(pour(source, writer, last))]
        try:
            await asyncio.gather(*both)
        finally:
            for one in both:
                one.cancel()
    except No as no:
        body = no.why.encode()
        writer.write(f"HTTP/1.1 {no.status}\r\nContent-Type: text/plain\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n".encode() + body)
    except (OSError, ValueError, asyncio.TimeoutError, asyncio.IncompleteReadError, asyncio.LimitOverrunError):
        pass
    finally:
        visitors -= 1
        for one in (writer, out):
            if one:
                one.close()


async def main():
    server = await asyncio.start_server(meet, "0.0.0.0", PORT)
    async with server:
        await server.serve_forever()


if __name__ == "__main__":
    asyncio.run(main())
