"""Keeps a chat's workspace: a container that stays, for work on code.

It has no network. Everything goes over its standard input and output, as many
conversations at once: internal/pipe has how. Honeycomb opens one to run a
command, to put or get a file, or to reach a program in here by its port. This
opens one for each connection to the proxy on port 3128, which is the only way
out: Honeycomb decides what it may reach.

/work is memory, so nothing in here touches the server's disk, and all of it is
gone when the workspace ends.
"""

import asyncio
import ctypes
import json
import os
import signal
import struct
import sys
import time

OPEN, DATA, END, ROOM, RESET, BEAT = 1, 2, 3, 4, 5, 6
PIECE = 32 << 10
MOST = 256 << 10  # on its way in one stream
MAX_JSON = 64 << 10
HEAD = struct.Struct(">BII")
WORK = os.environ.get("WORKSPACE", "/work")
PROXY = int(os.environ.get("WORKSPACE_PROXY", "3128"))


class Over(Exception):
    """A stream ended before its time, or can't go on. Its text is for the other end."""


class Stream:
    def __init__(self, pipe, name):
        self.pipe, self.name = pipe, name
        self.came = bytearray()
        self.theirs = self.mine = self.dead = False
        self.left, self.owed = MOST, 0
        self.changed = asyncio.Event()

    def stir(self):
        self.changed.set()

    async def wait(self):
        self.changed.clear()
        await self.changed.wait()

    async def read(self):
        """Some of what came, or nothing at the end."""
        while not self.came:
            if self.dead:
                raise Over("")
            if self.theirs:
                return b""
            await self.wait()
        part = bytes(self.came[:PIECE])
        del self.came[:PIECE]
        self.owed += len(part)
        if self.owed >= MOST // 4 and not self.theirs:
            await self.pipe.send(ROOM, self.name, struct.pack(">I", self.owed))
            self.owed = 0
        return part

    async def write(self, whole):
        at = 0
        while at < len(whole):
            while not self.left and not self.dead:
                await self.wait()
            if self.dead:
                raise Over("")
            part = whole[at : at + min(PIECE, self.left)]
            self.left -= len(part)
            at += len(part)
            await self.pipe.send(DATA, self.name, part)

    async def end(self, about=None):
        if not self.mine and not self.dead:
            self.mine = True
            await self.pipe.send(END, self.name, b"" if about is None else json.dumps(about).encode())
            if self.theirs:
                self.pipe.all.pop(self.name, None)

    async def refuse(self, why=""):
        if not self.dead and not (self.mine and self.theirs):
            self.dead = True
            self.pipe.all.pop(self.name, None)
            self.stir()
            await self.pipe.send(RESET, self.name, why.encode(errors="replace")[:2000])


class Pipe:
    def __init__(self, reader, writer):
        self.reader, self.writer = reader, writer
        self.all = {}
        self.next = 1
        self.tasks = set()

    def begin(self, work):
        task = asyncio.ensure_future(work)
        self.tasks.add(task)
        task.add_done_callback(self.tasks.discard)

    async def send(self, kind, name, body=b""):
        # Written at once, so two messages never mix.
        self.writer.write(HEAD.pack(kind, name, len(body)) + body)
        await self.writer.drain()

    async def open(self, about):
        stream = Stream(self, self.next)
        self.next += 2
        self.all[stream.name] = stream
        await self.send(OPEN, stream.name, json.dumps(about).encode())
        return stream

    async def beat(self):
        while True:
            await asyncio.sleep(30)
            await self.send(BEAT, 0)

    async def listen(self, answer):
        while True:
            try:
                kind, name, size = HEAD.unpack(await self.reader.readexactly(HEAD.size))
                body = await self.reader.readexactly(size)
            except asyncio.IncompleteReadError:
                return  # Honeycomb hung up
            if kind == BEAT:
                continue
            if kind == OPEN:
                stream = self.all[name] = Stream(self, name)
                self.begin(answer(json.loads(body), stream))
                continue
            stream = self.all.get(name)
            if not stream:
                continue
            if kind == DATA:
                stream.came += body
            elif kind == END:
                stream.theirs = True
                if stream.mine:
                    self.all.pop(name, None)
            elif kind == ROOM:
                stream.left += struct.unpack(">I", body)[0]
            elif kind == RESET:
                stream.dead = True
                self.all.pop(name, None)
            stream.stir()


def surroundings():
    """What every program in here is told."""
    home = f"{WORK}/.home"
    way = f"http://127.0.0.1:{PROXY}"
    proxies = {"HTTP_PROXY": way, "HTTPS_PROXY": way, "ALL_PROXY": way, "NO_PROXY": "localhost,127.0.0.1,::1"}
    java = " ".join(f"-D{kind}.proxyHost=127.0.0.1 -D{kind}.proxyPort={PROXY}" for kind in ("http", "https"))
    return {
        **os.environ, **proxies, **{k.lower(): v for k, v in proxies.items()},
        "NODE_USE_ENV_PROXY": "1", "JAVA_TOOL_OPTIONS": java + " -Dhttp.nonProxyHosts=localhost|127.0.0.1",
        "HOME": home, "TMPDIR": f"{WORK}/.tmp", "MPLCONFIGDIR": f"{home}/matplotlib", "MPLBACKEND": "agg", "TERM": "dumb", "PAGER": "cat", "GIT_PAGER": "cat", "GIT_TERMINAL_PROMPT": "0",
        "SWARM_ENV": f"{home}/env.sh", "TOOLS": f"{WORK}/.tools",
        "PATH": f"{WORK}/.tools/bin:{home}/.local/bin:" + os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
    }


def inside(path):
    """A path in the folder everything is in. What's typed is relative to that."""
    at = os.path.normpath(os.path.join(WORK, path))
    if at != WORK and not at.startswith(WORK + "/"):
        raise Over("that's outside the workspace")
    return at


def first():
    """When memory runs out, what was started here goes before this does."""
    try:
        with open("/proc/self/oom_score_adj", "w") as f:
            f.write("1000")
    except OSError:
        pass


def signal_all(group, what):
    try:
        os.killpg(group, what)
    except (ProcessLookupError, PermissionError):
        pass


runs = 0


async def run(about, stream):
    """One command. What it leaves running in the background stays."""
    global runs
    runs += 1
    note = f"{WORK}/.tmp/.at-{runs}"
    folder = inside(about.get("folder") or ".")
    if not os.path.isdir(folder):
        raise Over("that folder isn't there any more")
    script = f"trap 'pwd -P > {note}' EXIT\n[ -f \"$SWARM_ENV\" ] && . \"$SWARM_ENV\"\n{about['command']}\n"
    out, into = os.pipe()
    try:
        program = await asyncio.create_subprocess_exec(
            "bash", "-c", script, cwd=folder, env=surroundings() | (about.get("env") or {}), stdin=asyncio.subprocess.DEVNULL,
            stdout=into, stderr=into, start_new_session=True, preexec_fn=first)
    finally:
        os.close(into)
    known.add(program.pid)
    os.set_blocking(out, False)
    said = asyncio.StreamReader(limit=PIECE)
    line, _ = await asyncio.get_running_loop().connect_read_pipe(lambda: asyncio.StreamReaderProtocol(said), os.fdopen(out, "rb"))
    late = False

    busy, moved = False, 0.0

    async def pour():
        nonlocal busy, moved
        while part := await said.read(PIECE):
            busy = True
            await stream.write(part)
            busy, moved = False, time.monotonic()

    pouring, leaving, ending = asyncio.ensure_future(pour()), asyncio.ensure_future(hung_up(stream)), asyncio.ensure_future(program.wait())
    try:
        await asyncio.wait({leaving, ending}, timeout=about.get("seconds") or None, return_when=asyncio.FIRST_COMPLETED)
        if not ending.done():
            late = not leaving.done()
            signal_all(program.pid, signal.SIGTERM)
            await asyncio.wait({ending}, timeout=3)
            signal_all(program.pid, signal.SIGKILL)
            await ending
        # Something left in the background can hold it open for good.
        moved = time.monotonic()
        while not pouring.done() and (busy or time.monotonic() - moved < 0.3):
            await asyncio.wait({pouring}, timeout=0.05)
    finally:
        for task in (pouring, leaving, ending):
            task.cancel()
        line.close()
        known.discard(program.pid)
    try:
        with open(note) as f:
            at = os.path.relpath(f.read().rstrip("\n"), os.path.realpath(WORK))
        os.unlink(note)
    except (OSError, ValueError):
        at = os.path.relpath(folder, WORK)
    await stream.end({"exit": program.returncode, "late": late, "folder": "" if at == "." else at})


async def hung_up(stream):
    while not stream.dead:
        # The event is shared with what writes, so this only looks now and then.
        await asyncio.sleep(0.2)


async def put(about, stream):
    path = inside(about["path"])
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path + ".part", "wb") as f:
        while part := await stream.read():
            f.write(part)
    os.replace(path + ".part", path)
    await stream.end({})


async def get(about, stream):
    path = inside(about["path"])
    if not os.path.isfile(path):
        raise Over("there's no such file")
    with open(path, "rb") as f:
        while part := f.read(PIECE):
            await stream.write(part)
    await stream.end({})


async def pass_on(stream, reader, writer):
    """Both ways between a connection in here and a stream."""

    async def outward():
        while part := await reader.read(PIECE):
            await stream.write(part)
        await stream.end()

    async def inward():
        while part := await stream.read():
            writer.write(part)
            await writer.drain()
        if writer.can_write_eof():
            writer.write_eof()

    both = [asyncio.ensure_future(outward()), asyncio.ensure_future(inward())]
    try:
        await asyncio.gather(*both)
    finally:
        for one in both:
            one.cancel()
        writer.close()


async def connect(about, stream):
    port = int(about["port"])
    for host in ("127.0.0.1", "::1"):
        try:
            reader, writer = await asyncio.open_connection(host, port)
            break
        except OSError:
            continue
    else:
        raise Over(f"nothing answers on port {port}")
    await pass_on(stream, reader, writer)


DOES = {"run": run, "put": put, "get": get, "connect": connect}


async def answer(about, stream):
    try:
        await DOES[about["do"]](about, stream)
    except Over as why:
        await stream.refuse(str(why))
    except (OSError, ValueError, KeyError) as why:
        await stream.refuse(str(why) or "that didn't work")


known = set()


async def bury():
    """As process 1 this inherits what others left running, and has to note when those end."""
    while True:
        await asyncio.sleep(5)
        for name in os.listdir("/proc"):
            if not name.isdigit() or int(name) in known:
                continue
            try:
                with open(f"/proc/{name}/stat") as f:
                    state, parent = f.read().rpartition(")")[2].split()[:2]
                if state == "Z" and int(parent) == os.getpid():
                    os.waitpid(int(name), os.WNOHANG)
            except (OSError, ValueError):
                pass


async def main():
    # Or the code could speak in this one's name.
    ctypes.CDLL(None).prctl(4, 0)  # PR_SET_DUMPABLE
    for folder in (".home/matplotlib", ".tmp", ".tools/bin"):
        os.makedirs(f"{WORK}/{folder}", exist_ok=True)
    loop = asyncio.get_running_loop()
    reader = asyncio.StreamReader(limit=1 << 20)
    await loop.connect_read_pipe(lambda: asyncio.StreamReaderProtocol(reader), sys.stdin.buffer)
    line, protocol = await loop.connect_write_pipe(asyncio.streams.FlowControlMixin, os.fdopen(os.dup(1), "wb"))
    pipe = Pipe(reader, asyncio.StreamWriter(line, protocol, None, loop))

    async def outward(inner, writer):
        stream = await pipe.open({"do": "internet"})
        try:
            await pass_on(stream, inner, writer)
        except (Over, OSError):
            await stream.refuse()

    async with await asyncio.start_server(outward, "127.0.0.1", PROXY):
        pipe.begin(pipe.beat())
        if os.getpid() == 1:
            pipe.begin(bury())
        await pipe.listen(answer)
    os._exit(0)


if __name__ == "__main__":
    asyncio.run(main())
