#!/usr/bin/env python3
"""Stage the F1 Recovery initramfs using the current ARM64 rootfs libraries."""

import re
import shutil
import subprocess
import sys
from pathlib import Path


def stage_web_assets(stage):
    htool = Path(__file__).resolve().parents[2] / "htool"
    assets = stage / "usr/share/houzzkit-recovery"
    assets.mkdir(parents=True, exist_ok=True)
    for source in ("web/styles/style.css", "web/icons/icons.svg",
                   "recovery-web/index.html", "recovery-web/recovery.js"):
        shutil.copyfile(htool / source, assets / Path(source).name)


def main():
    root, stage = (Path(value).resolve() for value in sys.argv[1:3])
    init, identity = map(Path, sys.argv[3:5])
    for directory in ("dev", "proc", "sys", "run/houzzkit-ota/rootfs", "userdata", "usr/local/bin"):
        (stage / directory).mkdir(parents=True, exist_ok=True)
    for source, dest in ((init, stage / "init"), (identity, stage / "usr/local/bin/htoold")):
        shutil.copyfile(source, dest)
        dest.chmod(0o755)

    def from_root(name):
        candidate = root / name.lstrip("/")
        for _ in range(24):
            if candidate.is_symlink():
                link = candidate.readlink()
                candidate = root / str(link).lstrip("/") if link.is_absolute() else candidate.parent / link
                continue
            resolved = candidate.resolve(strict=True)
            if resolved.is_relative_to(root) and resolved.is_file():
                return resolved
            break
        raise ValueError(f"unsafe or missing Recovery input: {name}")

    copied = set()

    def copy_elf(name, destination):
        if destination in copied:
            return
        copied.add(destination)
        binary = from_root(name)
        target = stage / destination.lstrip("/")
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(binary, target)
        target.chmod(0o755)
        dynamic = subprocess.check_output(["readelf", "-W", "-l", "-d", binary], text=True)
        for interp in re.findall(r"Requesting program interpreter: ([^\]]+)", dynamic):
            copy_elf(interp, interp)
        for so in re.findall(r"Shared library: \[([A-Za-z0-9._+-]+)\]", dynamic):
            path = "/lib/aarch64-linux-gnu/" + so
            copy_elf(path, path)

    for path in ("/usr/bin/lsblk", "/usr/bin/findmnt", "/usr/bin/zstd", "/usr/sbin/blkid"):
        copy_elf(path, path)
    if len(sys.argv) == 6 and sys.argv[5] == "directory":
        ip = "/usr/bin/ip" if (root / "usr/bin/ip").is_file() else "/usr/sbin/ip"
        copy_elf(ip, "/usr/bin/ip")
        copy_elf("/usr/bin/tar", "/usr/bin/tar")
        stage_web_assets(stage)


if __name__ == "__main__":
    main()
