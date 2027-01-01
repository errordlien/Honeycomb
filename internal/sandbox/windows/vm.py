"""Starts a throwaway copy of Windows, and runs one piece of code in it.

It runs in a container of its own, from dockur's image, which brings QEMU. The
copy is a disk that only holds what's different from the one build.py made, so
it starts clean each time and nothing in it lasts. Windows has no network card
that leads anywhere: what goes in and out goes through a virtual serial port.

Windows is started before there's a job, because that takes longest. The job
turns up in /in/job. From there on it goes like in the Linux sandbox, whose
run.py this uses, apart from where the code runs.
"""

import importlib.util
import io
import json
import os
import re
import shutil
import socket
import stat
import struct
import subprocess
import sys
import tarfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
TOLD = "/tmp/port"
GATE = "/tmp/gate"  # where the way to the internet is, for the script "way"
GIB = 1 << 30
DISK_MOST = 24 * GIB  # what a run may write
DISK_SPARE = 3 * GIB  # what has to stay free on the server
FRAME = 128 << 20
START = 300  # seconds Windows may take
# After this many it's taken to be stuck, and gets one more go. It usually needs 10, and the domain 35.
STUCK = {"disk": 90, "domain": 150}
MONITOR = "/tmp/monitor"
TROUBLE = "/storage/trouble"  # Honeycomb puts what's in there in its log
WAIT = 30 * 60  # for a job. Honeycomb gives up on it sooner
GRACE = 90  # seconds on top of the code's own, to get files in and out


class Problem(Exception):
    """Something the person can be told."""


class Gone(Exception):
    """Windows stopped."""


class Port:
    """The serial port. Each message has its length in front."""

    def __init__(self, path):
        self.socket = socket.socket(socket.AF_UNIX)
        for _ in range(100):
            try:
                self.socket.connect(path)
                return
            except OSError:
                time.sleep(0.1)
        raise Gone

    def until(self, deadline):
        self.socket.settimeout(max(deadline - time.monotonic(), 0.01))

    def take(self, size):
        out = bytearray()
        while len(out) < size:
            try:
                part = self.socket.recv(min(size - len(out), 1 << 20))
            except ConnectionError:
                part = b""
            if not part:
                raise Gone
            out += part
        return bytes(out)

    def read(self, deadline):
        self.until(deadline)
        (size,) = struct.unpack(">I", self.take(4))
        if size > FRAME:
            raise Gone
        out = bytearray()
        while len(out) < size:
            self.until(deadline)
            out += self.take(min(size - len(out), 1 << 20))
        return bytes(out)

    def send(self, data, deadline):
        self.until(deadline)
        try:
            self.socket.sendall(struct.pack(">I", len(data)) + data)
        except ConnectionError:
            raise Gone


def smaller_rights():
    """Root is only needed to get at /dev/kvm, which its group can use too."""
    kvm = os.stat("/dev/kvm")
    if os.getuid() != 0 or kvm.st_mode & 0o060 != 0o060:
        return
    os.setgroups([kvm.st_gid])
    os.setgid(10001)
    os.setuid(10001)


def qemu(disk, firmware, variables, more=()):
    """Windows itself. The devices are like the ones dockur installed it on."""
    memory, cpus = os.environ["MEMORY_MB"], os.environ["CPUS"]
    hyperv = "hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_time,hv_vpindex,hv_runtime,hv_synic,hv_stimer,hv_frequencies,hv_reset"
    command = [
        "qemu-system-x86_64", "-nodefaults", "-display", "none", "-name", "windows",
        # Not elevateprivileges=deny: that kills the script "way", which QEMU starts
        # in a session of its own. There's nothing to elevate to in here anyway.
        "-sandbox", "on,obsolete=deny,resourcecontrol=deny",
        "-machine", "type=q35,accel=kvm,smm=off,vmport=off,hpet=off,graphics=off,dump-guest-core=off",
        "-cpu", f"host,migratable=no,l3-cache=on,vmx=off,svm=off,arch-capabilities=off,{hyperv}",
        "-smp", f"{cpus},sockets=1,cores={cpus},threads=1", "-m", f"{memory}M",
        "-global", "kvm-pit.lost_tick_policy=discard", "-global", "ICH9-LPC.disable_s3=1", "-global", "ICH9-LPC.disable_s4=1",
        "-rtc", "base=localtime",
        "-drive", f"file={firmware},if=pflash,unit=0,format=raw,readonly=on",
        "-drive", f"file={variables},if=pflash,unit=1,format=raw",
        "-fw_cfg", "name=opt/org.tianocore/UninstallMemAttrProtocol,string=y",
        "-object", "iothread,id=io",
        # Nothing on the copy has to survive a power cut.
        "-drive", f"file={disk},id=disk,format=qcow2,if=none,cache=unsafe,aio=threads,discard=unmap,detect-zeroes=on",
        "-device", "virtio-scsi-pci,id=scsi,iothread=io", "-device", "scsi-hd,drive=disk,bus=scsi.0,rotation_rate=1,bootindex=1",
        "-object", "rng-random,id=rng,filename=/dev/urandom", "-device", "virtio-rng-pci,rng=rng",
        "-device", "virtio-serial-pci", "-chardev", f"socket,id=port,path={TOLD},server=on,wait=off",
        "-device", "virtserialport,chardev=port,name=net.hive.honeycomb",
        "-monitor", f"unix:{MONITOR},server=on,wait=off",
        *more,
    ]
    return subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=sys.stderr, stderr=sys.stderr)


# Nothing but one address, which the script "way" answers if there's a gate.
NETWORK = (
    "-netdev", f"user,id=net,restrict=on,ipv6=off,guestfwd=tcp:10.0.2.100:3128-cmd:/bin/sh {HERE}/way",
    "-device", "virtio-net-pci,netdev=net",
)


def script(name):
    with open(os.path.join(HERE, name), "rb") as f:
        return f.read()


class Watch:
    """Stops Windows before it fills the server's disk."""

    def __init__(self, machine, disk):
        self.full = False
        threading.Thread(target=self.look, args=(machine, disk), daemon=True).start()

    def look(self, machine, disk):
        while machine.poll() is None:
            there = os.statvfs(disk)
            if os.stat(disk).st_blocks * 512 > DISK_MOST or there.f_bavail * there.f_frsize < DISK_SPARE:
                self.full = True
                machine.kill()
            time.sleep(1)


def load_run():
    spec = importlib.util.spec_from_file_location("run", os.path.join(HERE, "run.py"))
    run = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(run)
    return run


EMPTY = bytes(1024)  # a tar with nothing in it
RESERVED = {"con", "prn", "aux", "nul", "conin$", "conout$", *(f"{p}{n}" for p in ("com", "lpt") for n in "123456789\u00b9\u00b2\u00b3")}


def fits(name):
    """Whether Windows takes this name, and as it is."""
    try:
        name.encode()
    except UnicodeEncodeError:
        return False
    return not (re.search(r'[\x00-\x1f<>:"|?*\\]', name) or name[-1] in " ." or name.split(".")[0].rstrip().lower() in RESERVED)


def packed():
    """The folder for Windows, what's in there, and what stays here because Windows has no such names."""
    out, sent, stays = io.BytesIO(), [], []
    with tarfile.open(fileobj=out, mode="w:gz", compresslevel=1) as new:
        for folder, folders, names in os.walk("/work"):
            there = set()
            inside, folders[:] = folders[:], []
            for name in sorted(inside) + sorted(names):
                path = os.path.join(folder, name)
                kind = os.lstat(path).st_mode
                # a.txt and A.txt are the same to Windows.
                if not fits(name) or name.lower() in there or not (stat.S_ISREG(kind) or stat.S_ISDIR(kind)):
                    stays.append(path)
                    continue
                there.add(name.lower())
                sent.append(path)
                new.add(path, os.path.relpath(path, "/work"), recursive=False)
                if stat.S_ISDIR(kind):
                    folders.append(name)
                if out.tell() > FRAME:
                    raise Problem("the folder is too big to take to Windows. Use fewer or smaller files")
    if len(out.getvalue()) > FRAME:
        raise Problem("the folder is too big to take to Windows. Use fewer or smaller files")
    return out.getvalue(), sent, stays


def unpacked(data, sent, stays, whole):
    """Puts the folder back the way the code left it. It can have put anything in there.

    What was sent and isn't there any more was deleted, unless not everything came back.
    """
    if not data:  # an empty folder
        data = EMPTY
    try:
        with tarfile.open(fileobj=io.BytesIO(data)) as back:
            all_of_it = back.getmembers()
            if whole:
                for path in reversed(sent):
                    try:
                        os.rmdir(path) if os.path.isdir(path) and not os.path.islink(path) else os.unlink(path)
                    except OSError:
                        pass  # a folder with something in it that stays
            for one in all_of_it:
                if (one.isfile() or one.isdir()) and os.path.join("/work", os.path.normpath(one.name)) not in stays:
                    try:
                        back.extract(one, "/work", filter="data")
                    except (tarfile.FilterError, ValueError, OSError):
                        whole = False
    except (OSError, tarfile.TarError, EOFError):
        return False
    return whole


def trouble(machine, after):
    """Writes down what there is to know about a Windows that doesn't get anywhere."""
    said = [f"Windows wasn't ready after {after:.0f} seconds"]
    if machine.poll() is not None:
        said.append(f"QEMU stopped with {machine.returncode}")
    else:
        try:
            with socket.socket(socket.AF_UNIX) as monitor:
                monitor.settimeout(2)
                monitor.connect(MONITOR)
                monitor.sendall(b"info status\ninfo cpus\ninfo blockstats\ninfo registers\n")
                try:
                    while part := monitor.recv(65536):
                        said.append(part.decode(errors="replace"))
                except TimeoutError:
                    pass
        except OSError as e:
            said.append(f"QEMU doesn't answer: {e}")
    with open(TROUBLE, "a") as f:
        # Without the monitor drawing each letter as it's typed.
        f.write("\n".join(one for one in re.sub(r"\x1b\[\d*[A-Z]", "", "\n".join(said)).splitlines() if len(one) > 20)[:20000] + "\n")


def boot():
    """Starts a fresh copy. Gives QEMU, and what stops it when it writes too much."""
    for path in (TOLD, MONITOR, "/storage/disk.qcow2"):
        if os.path.exists(path):
            os.unlink(path)
    subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", "-b", f"/base/{os.environ['DISK']}.qcow2", "-F", "qcow2", "/storage/disk.qcow2"], check=True, stdout=sys.stderr)
    shutil.copyfile("/base/firmware.vars", "/storage/firmware.vars")
    machine = qemu("/storage/disk.qcow2", "/base/firmware.rom", "/storage/firmware.vars", ("-no-reboot", *NETWORK))
    return machine, Watch(machine, "/storage/disk.qcow2")


def main():
    smaller_rights()
    began = time.monotonic()
    machine, watch = boot()
    run = load_run()

    def in_windows(job, keep):
        try:
            port.send(script("job.ps1"), time.monotonic() + GRACE)
            with open(f"{run.IN}/code", encoding="utf-8") as f:
                code = f.read()
            about = {"code": code, "seconds": job["seconds"], "online": job.get("online", False)}
            port.send(json.dumps(about).encode(), time.monotonic() + GRACE)
            folder, sent, stays = packed()
            port.send(folder, time.monotonic() + GRACE)
            started = time.monotonic()
            deadline = started + job["seconds"] + GRACE
            answer = json.loads(port.read(deadline))
            if "broken" in answer:
                raise Problem(f"something went wrong in Windows. {answer['broken']}")
            whole = unpacked(port.read(deadline), sent, stays, not answer["left"])
            said = str(answer["output"]).replace("\r\n", "\n")
            if stays:
                some = ", ".join(os.path.relpath(path, "/work") for path in stays[:5]) + (f" and {len(stays) - 5} more" if len(stays) > 5 else "")
                said += f"\n[Not taken to Windows, which can't have files by these names: {some}. They're still here.]\n"
            if not whole:
                said += "\n[Not every file it made could be fetched from Windows.]\n"
            # Windows has codes over 2 billion, for programs that crashed.
            return int(answer["exitCode"]), bool(answer["late"]), float(answer["seconds"]), re.sub(r"\x1b\[[0-9;]*m", "", said)
        except (Gone, TimeoutError, ValueError, KeyError, TypeError) as e:
            why = "Windows stopped before the code was done"
            if watch.full:
                why = "the code filled the disk"
            elif isinstance(e, TimeoutError):
                why = "Windows didn't answer any more"
            return 1, isinstance(e, TimeoutError), 0.0, f"[Stopped: {why}, so what it printed and made is lost.]\n"

    try:
        try:
            try:
                port = Port(TOLD)
                port.read(began + STUCK[os.environ["DISK"]])
            except (Gone, TimeoutError):
                trouble(machine, time.monotonic() - began)
                if watch.full:
                    raise
                machine.kill()
                machine.wait()
                machine, watch = boot()
                port = Port(TOLD)
                port.read(began + START)
        except (Gone, TimeoutError):
            trouble(machine, time.monotonic() - began)
            raise Problem("the server's disk is nearly full" if watch.full else "Windows didn't start")
        print(f"Windows was ready after {time.monotonic() - began:.0f} seconds", file=sys.stderr, flush=True)
        run.IN = "/in/job"
        while not os.path.exists("/in/job/job.json"):
            if machine.poll() is not None or time.monotonic() - began > WAIT:
                return
            time.sleep(0.1)
        with open("/in/job/job.json") as f:
            gate = json.load(f).get("gate")
        if gate:
            with open(GATE, "w") as f:
                f.write(gate)
        run.main(in_windows)
    except Problem as p:
        print(json.dumps({"problem": str(p)}), flush=True)
    finally:
        machine.kill()
        machine.wait()


if __name__ == "__main__":
    main()
