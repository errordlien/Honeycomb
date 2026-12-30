"""Runs one piece of code and says what came of it, as one line of JSON.

/in holds job.json, the code and the files to work on, read-only. The code runs
in /work, which is memory and disappears with the container. As this is process
1, code can't stop it, and it can stop everything the code started.
"""

import base64
import hashlib
import json
import os
import resource
import shutil
import signal
import stat
import subprocess
import sys
import threading
import time

OUTPUT = 100_000  # characters kept of what it printed
FILES = 20
ONE_FILE = 20 * 1024 * 1024
ALL_FILES = 30 * 1024 * 1024
COMMANDS = {
    "python": ["python", "/opt/cell.py", "/in/code"],
    "javascript": ["node", "/work/.code.mjs"],
    "bash": ["bash", "/in/code"],
}


def digest(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while part := f.read(1 << 20):
            h.update(part)
    return h.digest()


def before_code():
    # When memory runs out, the code goes first.
    try:
        with open("/proc/self/oom_score_adj", "w") as f:
            f.write("1000")
    except OSError:
        pass
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))


def stop_everything():
    try:
        os.kill(-1, signal.SIGKILL)
    except ProcessLookupError:
        pass


def main():
    with open("/in/job.json") as f:
        job = json.load(f)
    had = {}
    for name in os.listdir("/in/files"):
        shutil.copyfile(f"/in/files/{name}", f"/work/{name}")
        had[name] = digest(f"/work/{name}")
    if job["language"] == "javascript":
        shutil.copyfile("/in/code", "/work/.code.mjs")
    os.mkdir("/work/.tmp")
    # With the list of fonts from when the image was built.
    shutil.copytree("/opt/matplotlib", "/work/.tmp/matplotlib")
    env = {**os.environ, "HOME": "/work/.tmp", "TMPDIR": "/work/.tmp", "MPLCONFIGDIR": "/work/.tmp/matplotlib"}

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

    if exit_code == -signal.SIGKILL and not late:
        said += "\n[Stopped: it used more memory than there is. Files in /work count towards that.]\n"

    files, left_out, total = [], [], 0
    for folder, folders, names in os.walk("/work"):
        folders[:] = sorted(d for d in folders if not d.startswith(".") and d not in ("node_modules", "__pycache__"))
        for name in sorted(names):
            path = os.path.join(folder, name)
            shown = os.path.relpath(path, "/work")
            try:
                about = os.lstat(path)
                if name.startswith(".") or not stat.S_ISREG(about.st_mode) or (shown in had and digest(path) == had[shown]):
                    continue
                if len(files) >= FILES or about.st_size > ONE_FILE or total + about.st_size > ALL_FILES:
                    if len(left_out) < FILES:
                        left_out.append(shown)
                    continue
                with open(path, "rb") as f:
                    data = f.read()
            except OSError:
                continue
            total += len(data)
            files.append({"name": shown.encode(errors="replace").decode(), "data": base64.b64encode(data).decode()})

    json.dump({
        "exitCode": exit_code, "timedOut": late, "seconds": round(took, 1), "output": said,
        "files": files, "leftOut": [n.encode(errors="replace").decode() for n in left_out],
    }, sys.stdout)
    sys.stdout.write("\n")
    sys.stdout.flush()


main()
