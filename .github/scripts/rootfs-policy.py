"""Install shared image defaults and verify the permissions packed into ext4."""

import argparse
import json
import os
import re
import stat
import subprocess
import tempfile
from pathlib import Path

PTP_HELPER = "/usr/lib/aarch64-linux-gnu/gstreamer1.0/gstreamer-1.0/gst-ptp-helper"
APT_DIRS = ("/var/lib/apt/lists", "/var/cache/apt/archives")
APT_PARTIALS = tuple(f"{directory}/partial" for directory in APT_DIRS)
IMAGE_PREFIX = ""
RESOLVER = "/run/systemd/resolve/stub-resolv.conf"
BOARD_ETHERNET = {"eno1": "platform-fe2a0000.ethernet", "eno2": "platform-fe010000.ethernet"}
NETWORK_CONFIGURATION = {
    f"/etc/systemd/network/10-houzzkit-{name}.link":
        f"[Match]\nPath={path}\n\n[Link]\nNamePolicy=\nName={name}\nMACAddressPolicy=persistent\n"
    for name, path in BOARD_ETHERNET.items()
}
NM_BOARD_CONFIG = "/etc/NetworkManager/conf.d/99-houzzkit-wired.conf"
NM_BOARD_POLICY = "[device-houzzkit-wired]\nmatch-device=interface-name:eno1;interface-name:eno2\nmanaged=0\n"
NM_BOARD_POLICY += "\n[device-houzzkit-wifi]\nmatch-device=interface-name:wl-houzzkit\nmanaged=0\n"
NETWORK_LINKS = (
    "multi-user.target.wants/systemd-networkd.service",
    "sysinit.target.wants/systemd-resolved.service",
)
REQUIRED_UNIT_LINKS = {
    "bluetooth.target.wants/bluetooth.service": "bluetooth.service",
    "multi-user.target.wants/houzzkit-ethernet-tuning.service": "houzzkit-ethernet-tuning.service",
    "timers.target.wants/htool-ota-prune.timer": "htool-ota-prune.timer",
    "sockets.target.wants/htool-firmware-check.socket": "htool-firmware-check.socket",
    "sockets.target.wants/htool-tailscale.socket": "htool-tailscale.socket",
    "timers.target.wants/htool-tailscaled.timer": "htool-tailscaled.timer",
    "sockets.target.wants/htool-mcp.socket": "htool-mcp.socket",
    "multi-user.target.wants/htool-factory-reset.service": "htool-factory-reset.service",
    "htool-account.socket.requires/htool-factory-reset.service": "htool-factory-reset.service",
    "docker.service.requires/htool-factory-reset.service": "htool-factory-reset.service",
    "containerd.service.requires/htool-factory-reset.service": "htool-factory-reset.service",
    "timers.target.wants/htool-ssd.timer": "htool-ssd.timer",
    "timers.target.wants/htool-ssd-watch.timer": "htool-ssd-watch.timer",
    "multi-user.target.wants/htool-restore-recovery.service": "htool-restore-recovery.service",
    "docker.service.requires/htool-restore-recovery.service": "htool-restore-recovery.service",
}
TTY_RULES = ("51-tty.rules", "51-ttyusb.rules")
POSIX_ACLS = ("system.posix_acl_access", "system.posix_acl_default")
ACL_PARENTS = ("/", "/etc", "/var", "/var/lib")
UNITS = {
    "/usr/lib/systemd/system/htool-tailscale.socket": (
        "ListenStream=/run/htool-tailscale.sock", "SocketUser=htool", "SocketMode=0600",
    ),
    "/usr/lib/systemd/system/htool-tailscale.service": (
        "Requires=htool-tailscale.socket", "ExecStart=/usr/local/bin/htoold tailscale-control",
    ),
    "/usr/lib/systemd/system/htool-tailscaled.timer": (
        "OnBootSec=10s", "Unit=htool-tailscaled.service",
    ),
    "/usr/lib/systemd/system/htool-tailscaled.service": (
        "ExecCondition=/usr/local/bin/htoold tailscale-allowed",
        "ExecStart=/usr/local/bin/htoold tailscale-daemon",
        "RuntimeDirectoryMode=0700",
    ),
    "/usr/lib/systemd/system/htool-ssd.timer": (
        "OnBootSec=5s", "Unit=htool-ssd.service", "WantedBy=timers.target",
    ),
    "/usr/lib/systemd/system/htool-ssd.service": (
        "After=local-fs.target htool-factory-reset.service multi-user.target",
        "ExecStart=/usr/local/bin/htoold mount-ssd", "TimeoutStartSec=24s",
    ),
    "/usr/lib/systemd/system/htool-ssd-watch.timer": (
        "OnCalendar=*-*-* *:*:00/20", "WantedBy=timers.target",
    ),
    "/usr/lib/systemd/system/htool-ssd-watch.service": (
        "After=multi-user.target", "Before=htool-ssd.service", "ExecStart=/usr/local/bin/htoold watch-ssd-runtime",
        "ConditionPathExists=|/userdata/.houzzkit-identity/ssd-runtime.json",
        "ConditionPathExists=|/userdata/.houzzkit-identity/ota-apps-ssd",
        "ConditionPathExists=|/var/lib/htool-maintenance/restore-transaction.json",
    ),
    "/usr/lib/systemd/system/htool-ota-confirm.service": (
        "After=htool-userdata-identity.service ssh.service htoold.service",
        "ExecStart=/usr/local/bin/htool-ota confirm-device",
    ),
    "/usr/lib/systemd/system/htool-ssd-resume.service": (
        "After=docker.service", "ExecStart=/usr/local/bin/htoold resume-ssd-runtime",
    ),
    "/usr/lib/systemd/system/htool-ota-prune.timer": ("OnUnitActiveSec=1h",),
    "/usr/lib/systemd/system/htool-ota-prune.service": (
        "ConditionPathExists=/etc/houzzkit-ota/device.json", "ExecStart=/usr/local/bin/htool-ota prune-device",
    ),
    "/usr/lib/systemd/system/htool-firmware-check.service": (
        "User=htool-release", "PrivateDevices=yes", "StateDirectoryMode=0700",
    ),
    "/usr/lib/systemd/system/htool-firmware-check.socket": (
        "SocketUser=htool", "SocketMode=0600",
    ),
    "/usr/lib/systemd/system/htool-mcp.service": (
        "Sockets=htool-mcp.socket", "ExecStart=/usr/local/bin/htoold mcp-broker",
        "RestrictAddressFamilies=AF_UNIX",
    ),
    "/usr/lib/systemd/system/htool-mcp.socket": (
        "ListenStream=/run/htool-mcp.sock", "SocketUser=htool-mcp", "SocketMode=0600",
    ),
    "/usr/lib/systemd/system/htoold.service": ("User=htool", "ProtectSystem=strict", "PrivateNetwork=yes"),
    "/usr/lib/systemd/system.conf.d/60-houzzkit-watchdog.conf": ("[Manager]", "RuntimeWatchdogSec=20s"),
    "/usr/lib/systemd/system/htool-hardware.service": (
        "RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET", "IPAddressDeny=any", "IPAddressAllow=localhost",
    ),
    "/usr/lib/systemd/system/houzzkit-ethernet-tuning.service": (
        "Before=systemd-networkd.service", "ExecStart=/usr/local/libexec/houzzkit-ethernet-tuning",
    ),
    "/usr/lib/systemd/system/htool-account.service": ("ReadWritePaths=/etc /home",),
    "/usr/lib/systemd/system/htool-account.socket": ("SocketUser=htool", "SocketMode=0600"),
    "/usr/lib/systemd/system/htool-hardware.socket": ("SocketUser=htool", "SocketMode=0600"),
    "/usr/lib/systemd/system/htool-maintenance.socket": ("SocketUser=htool", "SocketMode=0600"),
    "/usr/lib/systemd/system/htool-maintenance.service": ("StateDirectoryMode=0700",),
    "/usr/lib/systemd/system/htool-restore-recovery.service": ("Before=docker.service",),
    "/usr/lib/systemd/system/htool-factory-reset.service": (
        "ConditionPathExists=/var/lib/htool-maintenance/factory-reset.json",
        "ProtectSystem=yes", "ReadWritePaths=/usr/bin /usr/local/bin",
    ),
    "/usr/lib/systemd/system/docker.service.d/10-htool-hardware.conf": (
        "After=htool-hardware.service",
    ),
    "/usr/lib/systemd/system/docker.socket.d/10-houzzkit-permissions.conf": (
        "SocketUser=root", "SocketGroup=docker", "SocketMode=0660",
    ),
    "/usr/lib/systemd/system/containerd.service.d/10-houzzkit-storage.conf": (
        "ExecStart=/usr/local/libexec/houzzkit-containerd",
    ),
}


for runtime_unit in (
    "docker.service", "docker.socket", "containerd.service", "1panel.service",
    "1panel-core.service", "1panel-agent.service", "htool-ota-panel.service",
):
    UNITS[f"/usr/lib/systemd/system/{runtime_unit}.d/65-houzzkit-ota-runtime.conf"] = (
        "[Unit]", "ConditionPathExists=!/etc/htool/ota-runtime-hold.json",
    )


def account_id(root, database, name):
    for line in (root / "etc" / database).read_text().splitlines():
        fields = line.split(":")
        if fields[0] == name:
            return int(fields[2])
    raise ValueError(f"{database}: missing {name}")


def prepare_device_identity(root):
    machine_id = root / "etc/machine-id"
    machine_id.unlink(missing_ok=True)
    machine_id.touch(mode=0o444)

    # D-Bus may otherwise provide the cloned ID when systemd initializes it.
    dbus = root / "var/lib/dbus/machine-id"
    dbus.parent.mkdir(parents=True, exist_ok=True)
    dbus.unlink(missing_ok=True)
    dbus.symlink_to("/etc/machine-id")
    (root / "var/lib/systemd/random-seed").unlink(missing_ok=True)


def prepare_board_network(root):
    network_dir = root / "etc/systemd/network"
    network_dir.mkdir(parents=True, exist_ok=True)
    (network_dir / "50-friendlyelec.link").unlink(missing_ok=True)
    for path, config in NETWORK_CONFIGURATION.items():
        target = root / path.lstrip("/")
        target.unlink(missing_ok=True)
        target.write_text(config)
        target.chmod(0o644)


def verify_workbench_account(root):
    expected = 895
    for path, fields in (("etc/passwd", (2, 3)), ("etc/group", (2,))):
        entries = [line.split(":") for line in (root / path).read_text().splitlines()]
        matches = [entry for entry in entries if entry[0] == "htool"]
        if len(matches) != 1 or any(int(matches[0][field]) != expected for field in fields):
            raise ValueError(f"{path}: htool must use reserved UID/GID {expected}")
        for entry in entries:
            if entry[0] != "htool" and int(entry[2]) == expected:
                raise ValueError(f"{path}: reserved htool ID conflicts with {entry[0]}")


def prepare(root, flavor):
    verify_workbench_account(root)
    prepare_device_identity(root)
    prepare_board_network(root)
    apt_uid = account_id(root, "passwd", "_apt")
    account_id(root, "group", "docker")
    directories = {"/home": (0, 0o755), "/tmp": (0, 0o1777), "/var/tmp": (0, 0o1777)}
    directories.update({path: (0, 0o755) for path in APT_DIRS})
    directories.update({path: (apt_uid, 0o700) for path in APT_PARTIALS})
    for entry, (uid, mode) in directories.items():
        path = root / entry.lstrip("/")
        if path.is_symlink():
            raise ValueError(f"{entry}: expected a real directory")
        path.mkdir(parents=True, exist_ok=True)
        os.chown(path, uid, 0)
        path.chmod(mode)

    resolver = root / "etc/resolv.conf"
    if not resolver.is_symlink() or os.readlink(resolver) != RESOLVER:
        resolver.unlink(missing_ok=True)
        resolver.symlink_to(RESOLVER)

    nm_policy = root / NM_BOARD_CONFIG.lstrip("/")
    nm_policy.parent.mkdir(parents=True, exist_ok=True)
    nm_policy.write_text(NM_BOARD_POLICY)
    nm_policy.chmod(0o644)

    if flavor == "ubuntu":
        interfaces = root / "etc/network/interfaces"
        for path in (interfaces, *interfaces.with_name("interfaces.d").glob("*")):
            if path.is_file() and re.search(r"(?m)^\s*iface\s+eno[12](?:\s|$)", path.read_text()):
                raise ValueError(f"{path}: board Ethernet is reserved for networkd")
        # This is an offline image after the APT subprocess has exited.
        # Drop the snapshot's stale locks, archives and indexes.
        archives = root / "var/cache/apt/archives"
        lists = root / "var/lib/apt/lists"
        cache_files = list(archives.glob("*.deb"))
        cache_files.append(archives / "lock")
        cache_files.extend(path for path in lists.iterdir() if path.name not in {"partial", "auxfiles"})
        cache_files.extend((root / "var/cache/apt").glob("*pkgcache.bin"))
        removed_bytes = 0
        for path in cache_files:
            if path.is_file() and not path.is_symlink():
                removed_bytes += path.stat().st_size
                path.unlink()
        print(f"rootfs-policy: flavor=ubuntu stage=clean-apt-cache removed_bytes={removed_bytes}", flush=True)

    docker_dir = root / "etc/docker"
    docker_dir.mkdir(exist_ok=True)
    config = docker_dir / "daemon.json"
    if config.is_symlink():
        raise ValueError(f"unexpected symlink in offline rootfs: {config}")
    exists = config.exists()
    settings = json.loads(config.read_text()) if exists else {}
    if not isinstance(settings, dict):
        raise ValueError(f"{config}: expected a JSON object")
    if settings.setdefault("log-driver", "json-file") == "json-file":
        options = settings.setdefault("log-opts", {})
        if not isinstance(options, dict):
            raise ValueError(f"{config}: expected an object for log-opts")
        options.setdefault("max-size", "10m")
        options.setdefault("max-file", "3")
    config.write_text(json.dumps(settings, indent=2) + "\n")
    if not exists:
        config.chmod(0o644)

    # Git/ACL manifests lose xattrs. Restore the Ubuntu package's recorded
    # non-setuid PTP helper mode with the capability used by its postinst.
    helper = root / PTP_HELPER.lstrip("/")
    if flavor == "ubuntu" and helper.is_file() and not helper.stat().st_mode & stat.S_ISUID:
        subprocess.run(
            ["setcap", "cap_sys_nice,cap_net_bind_service,cap_net_admin+ep", str(helper)],
            check=True,
        )
    policy = root / "usr/sbin/policy-rc.d"
    if policy.is_symlink() or (policy.is_file() and policy.stat().st_mode & 0o111):
        raise ValueError("offline policy-rc.d survived into the target image")


def expected_modes(root):
    apt_uid = account_id(root, "passwd", "_apt")
    shadow_gid = account_id(root, "group", "shadow")
    entries = {
        "/etc/passwd": ((0, 0, 0o644),),
        "/etc/group": ((0, 0, 0o644),),
        "/etc/shadow": ((0, shadow_gid, 0o640), (0, shadow_gid, 0o600), (0, 0, 0o600)),
        "/etc/gshadow": ((0, shadow_gid, 0o640), (0, shadow_gid, 0o600), (0, 0, 0o600)),
        "/etc/htool": ((0, 0, 0o700),),
        "/etc/htool/uninitialized": ((0, 0, 0o600),),
        "/etc/docker/daemon.json": ((0, 0, 0o644), (0, 0, 0o640), (0, 0, 0o600)),
        "/home": ((0, 0, 0o755),),
        "/tmp": ((0, 0, 0o1777),),
        "/var/tmp": ((0, 0, 0o1777),),
        "/var/lib/dpkg": ((0, 0, 0o755),),
        "/var/lib/dpkg/status": ((0, 0, 0o644),),
        "/usr/bin/su": ((0, 0, 0o4755),),
        "/usr/bin/sudo": ((0, 0, 0o4755),),
        "/usr/local/bin/htoold": ((0, 0, 0o755),),
        "/usr/local/bin/htool-ota": ((0, 0, 0o755),),
        "/usr/local/libexec/htoold-pam": ((0, 0, 0o750),),
        "/usr/local/libexec/houzzkit-ethernet-tuning": ((0, 0, 0o755),),
        "/usr/local/libexec/houzzkit-containerd": ((0, 0, 0o755),),
        "/usr/local/sbin/houzzkit-system-check": ((0, 0, 0o755),),
    }
    entries["/etc/machine-id"] = ((0, 0, 0o444),)
    entries.update({path: ((0, 0, 0o644),) for path in NETWORK_CONFIGURATION})
    entries.update({path: ((0, 0, 0o755),) for path in APT_DIRS})
    entries.update({path: ((apt_uid, 0, 0o700),) for path in APT_PARTIALS})
    entries.update({path: ((0, 0, 0o644),) for path in UNITS})
    entries.update({f"/etc/udev/rules.d/{rule}": ((0, 0, 0o644),) for rule in TTY_RULES})
    return entries


def image_metadata(image, path):
    result = subprocess.run(
        ["debugfs", "-R", f"stat {IMAGE_PREFIX}{path}", str(image)],
        check=True, capture_output=True, text=True,
    )
    mode = re.search(r"\bMode:\s+([0-7]+)", result.stdout)
    owner = re.search(r"\bUser:\s+(\d+)\s+Group:\s+(\d+)", result.stdout)
    if not mode or not owner:
        raise ValueError(f"image: cannot read inode for {path}: {result.stderr.strip()}")
    return (int(owner[1]), int(owner[2]), int(mode[1], 8)), result.stdout


def verify_attribute(target, image, path, details, attribute):
    present = attribute in os.listxattr(target)
    packed = re.search(rf"^\s+{re.escape(attribute)} \(", details, re.MULTILINE)
    if present != bool(packed):
        raise ValueError(f"{path}: {attribute} presence differs in the image")
    if present:
        with tempfile.TemporaryDirectory() as stage:
            extracted = Path(stage) / "attribute"
            # Read without -r so debugfs exposes POSIX ACLs in the Linux xattr format.
            result = subprocess.run(
                ["debugfs", "-R", f'ea_get -f "{extracted}" {IMAGE_PREFIX}{path} {attribute}', str(image)],
                check=True, capture_output=True,
            )
            if not extracted.is_file() or extracted.read_bytes() != os.getxattr(target, attribute):
                error = result.stderr.decode(errors="replace").strip()
                raise ValueError(f"{path}: image {attribute} does not match source: {error}")
    return present


def verify_optional_ssd_startup(root):
    critical = (
        "local-fs.target", "multi-user.target", "ssh.service", "ssh.socket",
        "htoold.service", "htool-web.socket", "htool-maintenance.service",
        "htool-account.service", "htool-account.socket", "htool-userdata-identity.service",
        "htool-factory-reset.service", "systemd-networkd.service",
        "docker.service", "docker.socket", "containerd.service",
    )
    optional = {"htool-ssd.service", "htool-ssd-watch.service", "mnt-ssd.mount", "mnt-ssd.automount"}
    for directory in (root / "etc/systemd/system", root / "usr/lib/systemd/system"):
        for name in optional:
            if any(directory.glob(f"*.wants/{name}")) or any(directory.glob(f"*.requires/{name}")):
                raise ValueError(f"{name}: optional SSD mount must not be enabled in a boot target")
        for name in critical:
            units = [directory / name, *(directory / f"{name}.d").glob("*.conf")]
            for unit in units:
                if unit.is_symlink() or not unit.is_file():
                    continue
                for line in unit.read_text().splitlines():
                    key, _, value = line.partition("=")
                    if key.strip() in {"After", "Requires", "Wants", "Requisite", "BindsTo", "RequiresMountsFor"}:
                        if any(item in optional or item == "/mnt/ssd" or item.startswith("/mnt/ssd/")
                               for item in value.split()):
                            raise ValueError(f"{unit.relative_to(root)}: startup depends on optional SSD storage")


def verify_optional_storage_fstab(entries):
    for source, target, *_ in entries:
        if target == "/mnt/ssd" or target.startswith("/mnt/ssd/") or source.startswith("/dev/nvme"):
            raise ValueError(f"/etc/fstab: unexpected SSD mount {source} at {target}")


def verify(root, flavor, image):
    verify_optional_ssd_startup(root)
    resolver = root / "etc/resolv.conf"
    if not resolver.is_symlink() or os.readlink(resolver) != RESOLVER:
        raise ValueError(f"/etc/resolv.conf: expected the resolved stub link to {RESOLVER}")
    _, details = image_metadata(image, "/etc/resolv.conf")
    if f'Fast link dest: "{RESOLVER}"' not in details:
        raise ValueError(f"/etc/resolv.conf: missing resolved stub link in the image")
    _, details = image_metadata(image, "/etc/machine-id")
    if not re.search(r"\bSize:\s+0(?:\s|$)", details):
        raise ValueError("fresh image includes a preconfigured machine ID")
    _, details = image_metadata(image, "/var/lib/dbus/machine-id")
    if 'Fast link dest: "/etc/machine-id"' not in details:
        raise ValueError("D-Bus must share the system machine ID")
    configs = {**NETWORK_CONFIGURATION, NM_BOARD_CONFIG: NM_BOARD_POLICY,
               "/etc/bluetooth/main.conf": "[Policy]\nAutoEnable=true\n"}
    for path, config in configs.items():
        packed = subprocess.run(
            ["debugfs", "-R", f"cat {IMAGE_PREFIX}{path}", str(image)],
            check=True, capture_output=True, text=True,
        )
        if packed.stdout != config:
            raise ValueError(f"{path}: board network configuration differs in the image")
    for path in ("/usr/bin/bluetoothctl", "/usr/bin/udisksctl",
                 "/usr/lib/firmware/rtl8822cu_fw", "/usr/lib/firmware/rtl8822cu_config"):
        source = root / path.lstrip("/")
        if not source.is_file() or not source.stat().st_size:
            raise ValueError(f"{path}: missing Bluetooth or removable storage input")
        image_metadata(image, path)
    board_modules = list((root / "usr/lib/modules").glob("*/kernel/drivers/bluetooth/rtk_btusb.ko"))
    if not board_modules:
        raise ValueError("missing board Bluetooth kernel module")
    for module in board_modules:
        image_metadata(image, "/" + str(module.relative_to(root)))
    packed_fstab = subprocess.run(
        ["debugfs", "-R", f"cat {IMAGE_PREFIX}/etc/fstab", str(image)],
        check=True, capture_output=True, text=True,
    ).stdout
    entries = [line.split() for line in packed_fstab.splitlines() if line.strip() and not line.lstrip().startswith("#")]
    verify_optional_storage_fstab(entries)
    fixed_layout = root / "usr/lib/systemd/system/docker.service.d/20-houzzkit-userdata.conf"
    if fixed_layout.is_file() and not IMAGE_PREFIX:
        for mountpoint in ("/", "/userdata"):
            matches = [entry for entry in entries if len(entry) >= 4 and entry[1] == mountpoint]
            if len(matches) != 1 or matches[0][2] != "ext4" or "x-systemd.growfs" not in matches[0][3].split(","):
                raise ValueError(f"{mountpoint}: packed ext4 must enable automatic filesystem growth")
    docker_baseline = "/etc/htool/ota-docker-defaults.json"
    if (root / docker_baseline.lstrip("/")).is_file():
        metadata, _ = image_metadata(image, docker_baseline)
        if metadata != (0, 0, 0o600):
            raise ValueError("packed Docker OTA baseline must be private to root")
        packed = subprocess.run(
            ["debugfs", "-R", f"cat {IMAGE_PREFIX}{docker_baseline}", str(image)],
            check=True, capture_output=True, text=True,
        ).stdout
        if json.loads(packed) != json.loads((root / "etc/docker/daemon.json").read_text()):
            raise ValueError("packed Docker OTA baseline differs from stock daemon configuration")
    for link in NETWORK_LINKS:
        if not (root / "etc/systemd/system" / link).is_symlink():
            raise ValueError(f"{link}: expected a link enabling the network service")
    for path in ("/var/lib/htool-tailscale", "/userdata/.houzzkit-identity/tailscale"):
        if os.path.lexists(root / path.lstrip("/")):
            raise ValueError(f"{path}: fresh image must not contain Tailscale state")
    tailscale_policy = root / "usr/lib/htool/tailscaled.json"
    expected = Path(__file__).resolve().parents[2] / "htool/systemd/htool-tailscaled.json"
    if json.loads(tailscale_policy.read_text()) != json.loads(expected.read_text()):
        raise ValueError("Tailscale settings differ from the firmware node policy")
    for path in (
        "usr/lib/systemd/system/nftables.service.d/60-houzzkit-tailscale.conf",
        "usr/lib/htool/tailscale/bin/ip",
    ):
        if os.path.lexists(root / path):
            raise ValueError(f"{path}: legacy Tailscale network override in rootfs")
    for path in ("usr/bin/tailscale", "usr/bin/tailscaled"):
        if not os.access(root / path, os.X_OK):
            raise ValueError(f"{path}: missing Tailscale runtime executable")
    for link, unit in REQUIRED_UNIT_LINKS.items():
        path = f"/etc/systemd/system/{link}"
        target = root / path.lstrip("/")
        if not target.is_symlink():
            raise ValueError(f"{path}: expected an enabled service link")
        destination = os.readlink(target)
        normalized = os.path.normpath(os.path.join(os.path.dirname(path), destination))
        expected = root / "usr/lib/systemd/system" / unit
        if (root / normalized.lstrip("/")).resolve() != expected:
            raise ValueError(f"{path}: unexpected service link destination {destination}")
        _, details = image_metadata(image, path)
        if f'Fast link dest: "{destination}"' not in details:
            raise ValueError(f"{path}: service link was not preserved in the image")
    for path, permitted in expected_modes(root).items():
        target = root / path.lstrip("/")
        info = target.lstat()
        metadata = (info.st_uid, info.st_gid, stat.S_IMODE(info.st_mode))
        if target.is_symlink() or metadata not in permitted:
            raise ValueError(f"{path}: expected {permitted}, found {metadata} or symlink")
        packed, details = image_metadata(image, path)
        if packed != metadata:
            raise ValueError(f"{path}: image metadata {packed} differs from source {metadata}")
        for attribute in POSIX_ACLS:
            verify_attribute(target, image, path, details, attribute)
    for path in ACL_PARENTS:
        target = root / path.lstrip("/")
        _, details = image_metadata(image, path)
        for attribute in POSIX_ACLS:
            verify_attribute(target, image, path, details, attribute)
    for path, required in UNITS.items():
        lines = set((root / path.lstrip("/")).read_text().splitlines())
        if not set(required) <= lines:
            raise ValueError(f"{path}: missing expected directives {set(required) - lines}")
    for rule in TTY_RULES:
        if 'MODE="0666"' not in (root / "etc/udev/rules.d" / rule).read_text():
            raise ValueError(f"{rule}: expected shared TTY device permissions")
    helper = root / PTP_HELPER.lstrip("/")
    if helper.is_file():
        mode = helper.stat().st_mode
        packed, details = image_metadata(image, PTP_HELPER)
        if packed[2] != stat.S_IMODE(mode):
            raise ValueError(f"{PTP_HELPER}: mode changed in the image")
        has_file_capability = verify_attribute(helper, image, PTP_HELPER, details, "security.capability")
        if flavor == "ubuntu" and not has_file_capability and not mode & stat.S_ISUID:
            raise ValueError(f"{PTP_HELPER}: expected package capability or setuid mode")
    print(f"rootfs-policy: flavor={flavor} stage=verify-image member={image.name} OK", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path)
    parser.add_argument("flavor", choices=("ubuntu", "armbian"))
    parser.add_argument("--verify-image", type=Path)
    parser.add_argument("--image-prefix", default="")
    args = parser.parse_args()
    global IMAGE_PREFIX
    IMAGE_PREFIX = args.image_prefix
    root = args.root.resolve()
    if root == Path("/") or not (root / "etc/passwd").is_file():
        parser.error("expected an offline rootfs")
    try:
        if args.verify_image:
            verify(root, args.flavor, args.verify_image)
        else:
            prepare(root, args.flavor)
    except (OSError, ValueError, subprocess.CalledProcessError) as err:
        parser.exit(1, f"rootfs-policy: flavor={args.flavor}: {err}\n")


if __name__ == "__main__":
    main()
