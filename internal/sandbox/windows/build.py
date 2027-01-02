"""Installs Windows once, for vm.py to start copies of.

It runs in a container from dockur's image, which knows how to install Windows
without anyone at the keyboard. This gets Windows from Microsoft itself and
checks it, because dockur goes on to other sites when that fails. Then dockur
installs it, oem/setup.ps1 sets it up, and a first start the way vm.py does it
shows that it works. On top of that comes a test domain. What's in /windows/base is complete once about.json is there.
"""

import glob
import hashlib
import json
import os
import secrets
import shutil
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request

import vm

NEW = "/windows/new"  # also /storage, where dockur works
BASE = "/windows/base"
STATUS = "/windows/status.json"

# Microsoft's evaluation of Windows Server 2025, and the checksum dockur has for it.
WINDOWS = (
    "https://software-static.download.prss.microsoft.com/dbazure/998969d5-f34g-4e03-ac9d-1f9786c66749/26100.32230.260111-0550.lt_release_svc_refresh_SERVER_EVAL_x64FRE_en-us.iso",
    "7b052573ba7894c9924e3e87ba732ccd354d18cb75a883efa9b900ea125bfd51",
)
POWERSHELL = ("https://github.com/PowerShell/PowerShell/releases/download/v7.6.11/PowerShell-7.6.11-win-x64.zip", "6be9b24d7675e053209e4c7a388f01524d95c8eb083523b45ee40523d91a463a")
MODULES = {
    "PSScriptAnalyzer_1.25.0": ("https://www.powershellgallery.com/api/v2/package/PSScriptAnalyzer/1.25.0", "14e634c828eb98efb9f40b2918ba90f139ed5eccdf663a2a747736d996995d60"),
    "Pester_6.3.0": ("https://www.powershellgallery.com/api/v2/package/Pester/6.3.0", "cb60972ace947c6f4ca37b4d32fef91b49bfc317bc3a66fddf74d4193fc2a3a2"),
}
INSTALL = 90 * 60
# Seconds after which a Windows that's starting is taken to be stuck, as vm.py does. It usually needs one or two minutes.
STUCK = 10 * 60


class Failed(Exception):
    pass


def tell(state, detail):
    print(f"Honeycomb: {state}: {detail}", flush=True)
    with open(STATUS + ".next", "w") as f:
        json.dump({"state": state, "detail": detail}, f)
    os.chmod(STATUS + ".next", 0o644)
    os.replace(STATUS + ".next", STATUS)


def fetch(source, path, what, loud=False):
    """Downloads a file, going on where it stopped if the connection drops."""
    address, wanted = source
    told = 0.0
    for tries in range(10):
        have = os.path.getsize(path) if os.path.exists(path) else 0
        ask = urllib.request.Request(address, headers={"User-Agent": "Honeycomb", **({"Range": f"bytes={have}-"} if have else {})})
        try:
            with urllib.request.urlopen(ask, timeout=60) as reply, open(path, "ab" if reply.status == 206 else "wb") as f:
                have = f.tell()
                size = have + int(reply.headers.get("Content-Length") or 0)
                while part := reply.read(1 << 20):
                    f.write(part)
                    have += len(part)
                    if loud and time.monotonic() - told > 5:
                        told = time.monotonic()
                        tell("building", f"Downloading {what}, {have * 100 // max(size, 1)}% of {size / 1e9:.1f} GB")
            if have >= size:
                break
        except urllib.error.HTTPError as e:
            if e.code == 416:
                break  # it was all there
            problem = e
        except OSError as e:
            problem = e
        else:
            problem = "the connection dropped"
        print(f"Honeycomb: {what}: {problem}", flush=True)
        time.sleep(min(2 ** tries, 60))
    else:
        raise Failed(f"{what} couldn't be downloaded. Check the server's internet connection and try again")
    if loud:
        tell("building", f"Checking {what}")
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while part := f.read(1 << 22):
            h.update(part)
    print(f"Honeycomb: {what} is {h.hexdigest()}", flush=True)
    if h.hexdigest() != wanted:
        os.remove(path)
        raise Failed(f"{what} isn't the file it should be, so it wasn't used. Try again, and if it happens again, Honeycomb needs an update for it")


def install():
    """Lets dockur do its work, and listens to what setup.ps1 says."""
    env = {
        **os.environ, "VERSION": "2025", "EDITION": "core", "RAM_SIZE": os.environ["MEMORY_MB"] + "M", "CPU_CORES": os.environ["CPUS"], "RAM_CHECK": "N",
        "DISK_FMT": "qcow2", "DISK_SIZE": "64G", "DISK_CACHE": "writeback", "DISK_IO": "threads",
        # No way in, and no shared folder. Windows itself may use the internet, to activate.
        "NETWORK": "user", "SAMBA": "N", "WEB": "N", "DISPLAY": "disabled", "USER_PORTS": "",
        # Remote desktop is on while it installs, so not with dockur's usual password.
        "PASSWORD": "Aa1" + secrets.token_hex(16),
    }
    done = subprocess.Popen(["/run/entry.sh"], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL)
    late = threading.Timer(INSTALL, lambda: (screen(), done.terminate()))
    late.start()
    last = ""
    for line in done.stdout:
        line = line.decode(errors="replace").strip()
        print(line, flush=True)
        _, mark, said = line.partition("HONEYCOMB: ")
        if mark:
            last = said
            if not said.startswith(("done", "failed")):
                tell("building", f"Installing Windows: {said}")
    done.wait()
    late.cancel()
    if last != "done":
        raise Failed(f"Windows was installed, but couldn't be set up: {last}" if last else "Windows couldn't be installed. The log of the container honeycomb-windows-setup says why")


def screen():
    """A picture of what Windows shows, to find out why it's stuck."""
    subprocess.run("echo screendump /windows/screen.ppm | nc -q 1 -w 3 -U /run/shm/monitor.sock", shell=True, timeout=10)


def firmware(kind):
    found = glob.glob(f"{NEW}/*.{kind}")
    if len(found) != 1:
        raise Failed("Windows was installed in a way this doesn't know")
    return found[0]


def ready(port, deadline, heard):
    """Waits until Windows is there, or has said why it won't be."""
    while True:
        try:
            return port.read(min(time.monotonic() + 5, deadline))
        except TimeoutError:
            with open(heard, errors="replace") as f:
                _, failed, why = f.read().partition("HONEYCOMB: failed, ")
            if failed:
                raise Failed(f"Windows was installed, but something is wrong with it: {' '.join(why.split())[:300]}")
            if time.monotonic() >= deadline:
                raise


def start(disk, script):
    """Starts Windows the way vm.py does, and runs a script that switches it off at the end. Gives what that says."""
    heard = f"{NEW}/heard"

    def boot():
        for path in (vm.TOLD, vm.MONITOR):
            if os.path.exists(path):
                os.unlink(path)
        return vm.qemu(disk, firmware("rom"), firmware("vars"), ("-serial", f"file:{heard}", *vm.NETWORK))

    machine = boot()
    try:
        for more in (2, 1, 0):
            began = time.monotonic()
            try:
                port = vm.Port(vm.TOLD)
                ready(port, began + STUCK, heard)
                break
            except (vm.Gone, TimeoutError):
                vm.trouble(machine, time.monotonic() - began)
                with open(vm.TROUBLE) as f:
                    print(f.read(), flush=True)
                os.unlink(vm.TROUBLE)
                if not more:
                    raise
            # Nothing was asked of it yet, so it's like switching it off and on.
            machine.kill()
            machine.wait()
            machine = boot()
        port.send(vm.script(script), time.monotonic() + 60)
        about = json.loads(port.read(time.monotonic() + 30 * 60))
        if "broken" in about:
            raise Failed(f"Windows was installed, but something is wrong with it: {about['broken']}")
        machine.wait(10 * 60)
        return about
    except (vm.Gone, TimeoutError, ValueError, subprocess.TimeoutExpired) as e:
        raise Failed(f"Windows was installed, but doesn't start in the sandbox ({script}, {type(e).__name__})")
    finally:
        machine.kill()
        machine.wait()
        with open(heard, errors="replace") as f:
            print(f.read(), flush=True)


def main():
    for name in os.listdir(NEW):
        if name != "custom.iso":  # from a try that failed later on
            path = os.path.join(NEW, name)
            shutil.rmtree(path) if os.path.isdir(path) else os.remove(path)
    os.makedirs(f"{NEW}/oem/modules")
    shutil.copytree(f"{vm.HERE}/oem", f"{NEW}/oem", dirs_exist_ok=True)
    tell("building", "Downloading PowerShell")
    fetch(POWERSHELL, f"{NEW}/oem/powershell.zip", "PowerShell")
    for name, source in MODULES.items():
        fetch(source, f"{NEW}/oem/modules/{name}.zip", name)
    fetch(WINDOWS, f"{NEW}/custom.iso", "Windows", loud=True)
    tell("building", "Installing Windows. This part takes longest")
    install()
    tell("building", "Starting Windows for the first time")
    os.rename(f"{NEW}/data.qcow2", f"{NEW}/disk.qcow2")
    about = start(f"{NEW}/disk.qcow2", "settle.ps1")
    about["built"] = int(time.time())
    # What the domain adds, on top of the other. It finds that by its name in the same folder.
    tell("building", "Making a test domain")
    subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", "-b", "disk.qcow2", "-F", "qcow2", f"{NEW}/domain.qcow2"], check=True)
    start(f"{NEW}/domain.qcow2", "domain.ps1")
    tell("building", "Filling the test domain")
    about |= start(f"{NEW}/domain.qcow2", "people.ps1")
    if os.path.isdir(BASE):
        shutil.rmtree(BASE)
    os.makedirs(BASE, 0o755)
    for old, name in ((f"{NEW}/disk.qcow2", "disk.qcow2"), (f"{NEW}/domain.qcow2", "domain.qcow2"), (firmware("rom"), "firmware.rom"), (firmware("vars"), "firmware.vars")):
        os.replace(old, f"{BASE}/{name}")
        os.chmod(f"{BASE}/{name}", 0o644)
    with open(f"{BASE}/about.json", "w") as f:
        json.dump(about, f)
    for name in os.listdir(NEW):
        path = os.path.join(NEW, name)
        shutil.rmtree(path) if os.path.isdir(path) else os.remove(path)
    tell("ready", "Windows is ready")


if __name__ == "__main__":
    try:
        main()
    except Failed as e:
        tell("failed", f"{e}.")
        sys.exit(1)
    except Exception as e:
        tell("failed", f"Something went wrong: {type(e).__name__}: {e}")
        raise
