"""Runs one piece of code and says what came of it, as one line of JSON.

/in holds job.json, the code and the files to work on. They come on standard
input, and /in is memory, so none of it touches the server's disk. The code runs
in /work, which is memory and disappears with the container. As this is process
1, code can't stop it, and it can stop everything the code started.

A job with "keep" goes on in the folder an earlier one left, which is in
/in/folder.tgz if there was one. Only what's in /work/outputs is for the person
then, and the folder goes back with the answer.
"""

import base64
import glob
import hashlib
import io
import json
import os
import re
import resource
import shutil
import signal
import socket
import stat
import subprocess
import sys
import struct
import tarfile
import threading
import time

OUTPUT = 100_000  # characters kept of what it printed
FILES = 20
ONE_FILE = 20 * 1024 * 1024
ALL_FILES = 30 * 1024 * 1024
LOOKS = 20
ALL_LOOKS = 12 * 1024 * 1024
FOLDER = 24 * 1024 * 1024  # packed
GIVEN = "/work/.given.json"
IN = "/in"
SKIPPED = {"node_modules", "__pycache__", ".terraform"}  # downloaded again when they're needed
COMMANDS = {
    "python": ["python", "/opt/cell.py", "/in/code"],
    "javascript": ["node", "--import", "/opt/require.mjs", "/work/.code.mjs"],
    "bash": ["bash", "/in/code"],
    "powershell": ["pwsh", "-NoLogo", "-NoProfile", "-NonInteractive", "-File", "/work/.code.ps1"],
}


def digest(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while part := f.read(1 << 20):
            h.update(part)
    return h.digest()


def same(path, mark):
    try:
        return digest(path) == mark
    except OSError:
        return False


def before_code():
    # When memory runs out, the code goes first.
    try:
        with open("/proc/self/oom_score_adj", "w") as f:
            f.write("1000")
    except OSError:
        pass
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))


def find_gate():
    """Waits for the way to the internet, and tells programs to use it."""
    for _ in range(100):
        try:
            socket.create_connection(("internet", 3128), 5).close()
            break
        except OSError:
            time.sleep(0.1)
    way = "http://internet:3128"
    names = {"HTTP_PROXY": way, "HTTPS_PROXY": way, "ALL_PROXY": way, "NO_PROXY": "localhost,127.0.0.1"}
    return names | {k.lower(): v for k, v in names.items()} | {"NODE_USE_ENV_PROXY": "1"}


def stop_everything():
    try:
        os.kill(-1, signal.SIGKILL)
    except ProcessLookupError:
        pass


def files_in(top):
    """Real files below a folder, without the ones nobody means to keep."""
    for folder, folders, names in os.walk(top):
        folders[:] = sorted(d for d in folders if not d.startswith(".") and d not in ("node_modules", "__pycache__"))
        for name in sorted(names):
            path = os.path.join(folder, name)
            if not name.startswith(".") and stat.S_ISREG(os.lstat(path).st_mode):
                yield path


def clear(path):
    """Code can leave anything by any name."""
    if os.path.isdir(path) and not os.path.islink(path):
        shutil.rmtree(path)
    elif os.path.lexists(path):
        os.unlink(path)


def remembered():
    """What was given in earlier runs, by name."""
    try:
        with open(GIVEN) as f:
            given = json.load(f)
        return given if isinstance(given, dict) else {}
    except (OSError, ValueError):
        return {}


def receive():
    """Gets the job: how long it is, and then a tar file."""
    size = struct.unpack(">Q", sys.stdin.buffer.read(8))[0]
    with tarfile.open(fileobj=io.BytesIO(sys.stdin.buffer.read(size))) as given:
        given.extractall(IN, filter="data")
    os.makedirs(f"{IN}/files", exist_ok=True)


def unpack():
    """Puts back what the last run left. False if there's nothing."""
    try:
        with tarfile.open(f"{IN}/folder.tgz") as old:
            old.extractall("/work", filter="data")
        return True
    except (OSError, tarfile.TarError, EOFError):
        return False


class TooBig(Exception):
    pass


class Limited(io.BytesIO):
    def write(self, part):
        if self.tell() + len(part) > FOLDER:
            raise TooBig
        return super().write(part)


def pack():
    """The folder for the next run, or None if it's too big. Files inside an unpacked document can have names like .rels."""
    out = Limited()

    try:
        with tarfile.open(fileobj=out, mode="w:gz", compresslevel=3) as new:
            for folder, folders, names in os.walk("/work"):
                top = folder == "/work"
                folders[:] = sorted(d for d in folders if d not in SKIPPED and not (top and d == ".tmp"))
                for name in folders + sorted(names):
                    path = os.path.join(folder, name)
                    try:
                        kind = os.lstat(path).st_mode
                        if (stat.S_ISREG(kind) or stat.S_ISDIR(kind)) and not (top and name in (".code.mjs", ".code.ps1")):
                            new.add(path, os.path.relpath(path, "/work"), recursive=False)
                    except (OSError, ValueError):
                        continue  # one it can't read
    except (TooBig, tarfile.TarError):
        return None
    return out.getvalue()


def pictures(wanted):
    """The pictures to show the model, and the names of those that couldn't be."""
    shown, not_shown, total, seen = [], [], 0, set()
    for pattern in wanted:
        found = sorted(glob.glob(os.path.join("/work", pattern))) or [os.path.join("/work", pattern)]
        for path in found:
            name = os.path.relpath(path, "/work")
            if name in seen:
                continue
            seen.add(name)
            try:
                size = os.stat(path).st_size
                if not os.path.isfile(path) or len(shown) >= LOOKS or total + size > ALL_LOOKS:
                    raise OSError
                with open(path, "rb") as f:
                    data = f.read(ALL_LOOKS)
            except OSError:
                if len(not_shown) < LOOKS:
                    not_shown.append(name)
                continue
            total += len(data)
            shown.append({"name": name, "data": base64.b64encode(data).decode()})
    return shown, not_shown


def run_here(job, keep):
    """Runs the code as a program in this container. Gives its exit code, whether it took too long, how long it took and what it printed."""
    if job["language"] == "javascript":
        shutil.copyfile(f"{IN}/code", "/work/.code.mjs")
    if job["language"] == "powershell":
        shutil.copyfile(f"{IN}/code", "/work/.code.ps1")
    shutil.rmtree("/work/.tmp", ignore_errors=True)
    os.mkdir("/work/.tmp")
    # With the list of fonts from when the image was built.
    shutil.copytree("/opt/matplotlib", "/work/.tmp/matplotlib")
    env = {**os.environ, "HOME": "/work/.tmp", "TMPDIR": "/work/.tmp", "MPLCONFIGDIR": "/work/.tmp/matplotlib", "CHARTS": "/work/outputs" if keep else "/work"}
    # Python only looks there for what pip installs if it exists when it starts.
    os.makedirs("/work/.tmp/.local/lib/python%d.%d/site-packages" % sys.version_info[:2])
    env["PATH"] = "/work/.tmp/.local/bin:" + env["PATH"]  # where pip puts programs

    if job.get("online"):
        env |= find_gate()
        # Or npm would take the image's own, which can't be written to.
        if not os.path.isdir("/work/node_modules"):
            clear("/work/node_modules")
            os.mkdir("/work/node_modules")

    started = time.monotonic()
    code = subprocess.Popen(
        COMMANDS[job["language"]], cwd="/work", env=env, stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True, preexec_fn=before_code,
    )
    head, tail, size = bytearray(), bytearray(), 0

    def listen():
        nonlocal size, tail
        while part := code.stdout.read1(65536):
            size += len(part)
            room = OUTPUT // 2 - len(head)
            if room > 0:
                head.extend(part[:room])
                part = part[room:]
            tail = (tail + part)[-(OUTPUT // 2):]

    listener = threading.Thread(target=listen, daemon=True)
    listener.start()
    late = False
    try:
        code.wait(job["seconds"])
    except subprocess.TimeoutExpired:
        late = True
    # Whatever it left running as well, so the files stay as they are.
    stop_everything()
    exit_code = code.wait()
    listener.join(5)
    took = time.monotonic() - started

    skipped = size - len(head) - len(tail)
    said = head.decode(errors="replace")
    said += (f"\n[{skipped} bytes left out]\n" if skipped > 0 else "") + tail.decode(errors="replace")
    said = re.sub(r"\x1b\[[0-9;]*m", "", said)  # colours

    if exit_code == -signal.SIGKILL and not late:
        said += "\n[Stopped: it used more memory than there is. Files in /work count towards that.]\n"
    return exit_code, late, took, said


def main(execute=run_here):
    with open(f"{IN}/job.json") as f:
        job = json.load(f)
    keep = job.get("keep", False)
    had = {}
    again = keep and unpack()
    if keep:
        if not os.path.isdir("/work/outputs"):
            clear("/work/outputs")
        os.makedirs("/work/outputs", exist_ok=True)
        had = {os.path.relpath(path, "/work"): digest(path) for path in files_in("/work/outputs")}
    # Named again, a file that's being worked on isn't put back to how it was.
    given = remembered() if again else {}
    already = []
    for name in os.listdir(f"{IN}/files"):
        mark = digest(f"{IN}/files/{name}")
        if given.get(name) != mark.hex() or not os.path.exists(f"/work/{name}"):
            if keep:
                clear(f"/work/{name}")
            shutil.copyfile(f"{IN}/files/{name}", f"/work/{name}")
        elif not same(f"/work/{name}", mark):
            already.append(name)
        given[name] = mark.hex()
        if not keep:
            had[name] = mark
    if keep:
        clear(GIVEN)
        with open(GIVEN, "w") as f:
            json.dump(given, f)
    exit_code, late, took, said = execute(job, keep)

    files, left_out, total = [], [], 0
    for path in files_in("/work/outputs" if keep else "/work"):
        shown = os.path.relpath(path, "/work")
        try:
            if shown in had and digest(path) == had[shown]:
                continue
            size = os.lstat(path).st_size
            if len(files) >= FILES or size > ONE_FILE or total + size > ALL_FILES:
                if len(left_out) < FILES:
                    left_out.append(shown)
                continue
            with open(path, "rb") as f:
                data = f.read()
        except OSError:
            continue
        total += len(data)
        files.append({"name": shown.encode(errors="replace").decode(), "data": base64.b64encode(data).decode()})

    answer = {
        "exitCode": exit_code, "timedOut": late, "seconds": round(took, 1), "output": said,
        "files": files, "leftOut": [n.encode(errors="replace").decode() for n in left_out],
    }
    looks, not_shown = pictures(job.get("look", []))
    answer["looks"] = [{**look, "name": look["name"].encode(errors="replace").decode()} for look in looks]
    answer["notShown"] = [n.encode(errors="replace").decode() for n in not_shown]
    if keep:
        folder = pack()
        answer |= {"fresh": not again, "kept": folder is not None, "already": already}
        if folder is not None:
            answer["folder"] = base64.b64encode(folder).decode()
    json.dump(answer, sys.stdout)
    sys.stdout.write("\n")
    sys.stdout.flush()


if __name__ == "__main__":
    receive()
    main()
