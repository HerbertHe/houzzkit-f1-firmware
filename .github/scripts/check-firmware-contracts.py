#!/usr/bin/env python3
"""Check the F1 layout and release asset contracts without building the SDK."""

import argparse
import json
import re
import runpy
import subprocess
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
ROCKCHIP = ROOT / "houzzkit-f1-bsp-k6199/device/rockchip"
CHIP = ROCKCHIP / ".chips/rk3566_rk3568"
SCRIPTS = ROCKCHIP / "common/scripts"
TEMPLATE = "parameter-directory-ota.txt"
GO_BOOT = ROOT / "htool/cmd/htool-ota/directory_boot_linux.go"
UBOOT = ROOT / "houzzkit-f1-bsp-k6199/u-boot/arch/arm/mach-rockchip/houzzkit_ota.c"
LAYOUT = "rockchip-gpt-directory-ota-v2"
ASSET_LIMIT = 2_000_000_000


def require(condition, message):
    if not condition:
        raise ValueError(message)


def check_links():
    sources = [ROOT / "AGENTS.md", ROOT / "docs/development/change-map.md"]
    sources.extend(sorted((ROOT / ".agents/skills").glob("*/SKILL.md")))
    for source in sources:
        for link in re.findall(r"\[[^\]\n]+\]\(([^)\s]+)\)", source.read_text()):
            if ":" in link or link.startswith("#"):
                continue
            target = (source.parent / link.split("#", 1)[0]).resolve()
            message = f"{source.relative_to(ROOT)}: invalid repository link {link}"
            require(target.is_relative_to(ROOT), message)
            if not target.exists():
                # The lightweight workflow omits the SDK and rootfs trees.
                entries = subprocess.check_output(
                    ["git", "ls-files", "-t", "--", str(target.relative_to(ROOT))], cwd=ROOT, text=True
                ).splitlines()
                require(any(entry.startswith("S ") for entry in entries), message)


def check_uboot_fit_config(root):
    uboot = root / "houzzkit-f1-bsp-k6199/u-boot"
    fragment = uboot / "configs/houzzkit-ota.config"
    lines = fragment.read_text().splitlines()
    board = "rk3568-houzzkit-f1"
    for symbol in ("CONFIG_DEFAULT_DEVICE_TREE", "CONFIG_OF_LIST"):
        values = [line for line in lines if line.startswith(f"{symbol}=")]
        require(values == [f'{symbol}="{board}"'],
                f"{fragment.name}: {symbol} must explicitly select {board}")
    require((uboot / "arch/arm/dts" / f"{board}.dts").is_file(),
            f"{fragment.name}: missing source for {board}.dtb")


def check_bsp_geometry():
    parameter = (CHIP / TEMPLATE).read_text()
    match = re.search(r"^CMDLINE: mtdparts=[^:\n]+:(.+)$", parameter, flags=re.M)
    require(match, f"{TEMPLATE}: missing partition list")
    entries = match[1].split(",")
    geometry = {}
    end = 0
    for index, entry in enumerate(entries):
        spec = re.fullmatch(r"(-|0x[\da-fA-F]+)@(0x[\da-fA-F]+)\(([^):]+)(:[^)]+)?\)", entry)
        require(spec, f"{TEMPLATE}: invalid partition entry {entry}")
        size, start, label, flags = spec.groups()
        start = int(start, 16)
        require(label not in geometry and start >= end,
                f"{TEMPLATE}: overlapping or repeated partition {label} at {start:#x}, previous end {end:#x}")
        if index == len(entries) - 1:
            require((label, size, flags) == ("rootfs", "-", ":grow"),
                    f"{TEMPLATE}: final partition must be rootfs:grow")
        else:
            require(size != "-" and int(size, 16) > 0,
                    f"{TEMPLATE}: invalid fixed partition size for {label}")
        length = 0 if size == "-" else int(size, 16)
        geometry[label] = (start, length)
        end = start + length

    go_code = GO_BOOT.read_text()
    runtime_parts = {
        name: (int(start, 0), int(size, 0))
        for name, start, size in re.findall(
            r"\{disk\.(\w+),\s*(0x[\da-fA-F]+|0),\s*(0x[\da-fA-F]+|0)\}", go_code
        )
    }
    for name, label in {"boot": "boot", "control": "ota-control", "root": "rootfs"}.items():
        require(label in geometry and runtime_parts.get(name) == geometry[label],
                f"{GO_BOOT.relative_to(ROOT)}: {label} geometry {runtime_parts.get(name)} "
                f"differs from {TEMPLATE} {geometry.get(label)} (start, sectors)")
    uuid = re.search(r"^uuid:rootfs=([0-9a-f-]{36})$", parameter, flags=re.M)
    require(uuid, f"{TEMPLATE}: missing rootfs PARTUUID")
    require(f'directoryRootUUID = "{uuid[1]}"' in go_code and f'root.uuid, "{uuid[1]}"' in UBOOT.read_text(),
            f"{TEMPLATE}: rootfs PARTUUID {uuid[1]} must match the device and U-Boot")

    build = (SCRIPTS / "build.sh").read_text()
    firmware = (SCRIPTS / "mk-firmware.sh").read_text()
    require(re.search(r'source "\$PARTITION_HELPER"\s*\nrk_partition_init_firmware\b', build.replace("\t", "")),
            "BSP build.sh: call rk_partition_init_firmware before pack hooks")
    require('link_image "$CHIP_DIR/$RK_PARAMETER" "$RK_FIRMWARE_DIR/parameter.txt"' in firmware,
            "mk-firmware.sh: package the parameter selected by the BSP initializer")
    # Exercise the initializer and size lookup used in the actual BSP. No SDK build.
    with tempfile.TemporaryDirectory(prefix="houzzkit-layout-") as logs:
        command = '''
set -e
RK_SESSION=contract-check
RK_LOG_DIR="$1"
CHIP_DIR="$2"
RK_PARAMETER=parameter-ubuntu-fit.txt
export HOUZZKIT_FIXED_GPT=1 HOUZZKIT_BOOT_CONTROL_IMAGE=seed HOUZZKIT_OTA_LAYOUT=directory
source "$3"
rk_partition_init_firmware
boot=$(rk_partition_size boot)
printf '%s %s\\n' "$RK_PARAMETER" "$((boot * 512))"
'''
        result = subprocess.check_output(
            ["bash", "-c", command, "check", logs, str(CHIP), str(SCRIPTS / "partition-helper")],
            text=True,
        ).strip()
    expected = f"{TEMPLATE} {geometry['boot'][1] * 512}"
    require(result == expected, f"Rockchip cached boot limit: expected {expected}, got {result}")


def check_recovery_web_assets():
    stager = runpy.run_path(str(ROOT / ".github/scripts/stage-ota-recovery.py"))
    with tempfile.TemporaryDirectory() as directory:
        stage = Path(directory)
        stager["stage_web_assets"](stage)
        assets = stage / "usr/share/houzzkit-recovery"
        expected = {"style.css", "icons.svg", "index.html", "recovery.js"}
        require({path.name for path in assets.iterdir()} == expected,
                "Recovery web staging must provide all four runtime assets")
        for name in sorted(expected):
            require((assets / name).stat().st_size > 0, f"Recovery web asset is empty: {name}")


def check_ota_assets(directory):
    manifest = json.loads((directory / "manifest.json").read_text())
    require(manifest.get("format") == 2 and manifest.get("purpose") == "directory-ota" and
            manifest.get("layout") == LAYOUT, f"{directory}/manifest.json: invalid directory OTA format or layout")
    assets = manifest.get("assets")
    require(isinstance(assets, list) and 1 <= len(assets) <= 64,
            f"{directory}/manifest.json: expected 1 through 64 OTA assets")
    total = 0
    expected = {"manifest.json"}
    for index, item in enumerate(assets):
        name = "firmware-ota.tar.zst"
        if len(assets) > 1:
            name += f".part-{index:03d}"
        require(isinstance(item, dict) and item.get("name") == name,
                f"{directory}/manifest.json: asset {index} should be {name}")
        size = item.get("bytes")
        path = directory / name
        require(type(size) is int and 0 < size < ASSET_LIMIT and path.is_file() and not path.is_symlink(),
                f"{path}: missing asset, unsafe file type or size outside the release limit")
        actual = path.stat().st_size
        require(actual == size, f"{path}: expected {size} bytes, got {actual}")
        expected.add(name)
        total += size
    require(total == manifest.get("download_bytes"),
            f"{directory}/manifest.json: download_bytes must equal the asset sizes ({total})")
    extras = {p.name for p in directory.iterdir()} - expected
    require(not extras, f"{directory}: unexpected OTA files {', '.join(sorted(extras))}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ota-dir", type=Path, help="also check a built OTA asset directory")
    args = parser.parse_args()
    try:
        check_links()
        check_uboot_fit_config(ROOT)
        check_bsp_geometry()
        check_recovery_web_assets()
        if args.ota_dir:
            check_ota_assets(args.ota_dir)
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"Firmware contract check failed: {error}\n")
    print("Firmware contract checks passed.")


if __name__ == "__main__":
    main()
