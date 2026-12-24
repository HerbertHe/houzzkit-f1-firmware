#!/usr/bin/env bash
set -euo pipefail

: "${RUNNER_TEMP:?Run this script with RUNNER_TEMP set to the output directory}"
flavor=${1:-ubuntu}
export HOUZZKIT_FIXED_GPT=${HOUZZKIT_FIXED_GPT:-0}
unset HOUZZKIT_BOOT_CONTROL_IMAGE HOUZZKIT_OTA_RECOVERY_RAMDISK
ota_baseline=${HOUZZKIT_OTA_BASELINE:-1}
export HOUZZKIT_OTA_LAYOUT=${HOUZZKIT_OTA_LAYOUT:-directory}
case "$HOUZZKIT_OTA_LAYOUT" in
  partition) ;;
  directory) [[ "$ota_baseline" == 1 ]] || { echo "Directory OTA requires the OTA baseline" >&2; exit 1; } ;;
  *) echo "Unknown OTA layout: $HOUZZKIT_OTA_LAYOUT" >&2; exit 1 ;;
esac
[[ "$ota_baseline" == 0 || "$ota_baseline" == 1 ]] || exit 1
if [[ "$ota_baseline" == 1 ]]; then
  export HOUZZKIT_FIXED_GPT=1
fi
sdk="$PWD/houzzkit-f1-bsp-k6199"
armbian_profile="$PWD/houzzkit-f1-rootfs-armbian"
rootfs="$PWD/houzzkit-f1-rootfs-ubuntu"
restore_script="$PWD/.github/scripts/restore-rootfs.py"
rootfs_policy="$PWD/.github/scripts/rootfs-policy.py"
defconfig=szzn_rk3568_jl-rzw-v1_ubuntu-lite-2404_defconfig
ubuntu_defconfig=$defconfig
rootfs_image="$sdk/rootfs/ubuntu-rootfs.img"

chip="$sdk/device/rockchip/.chips/rk3566_rk3568"
partition_template="$chip/parameter-ubuntu-fit.txt"
firmware_layout=rockchip-gpt-single-rootfs-v1
if [[ "$ota_baseline" == 1 ]]; then
  partition_template="$chip/parameter-recovery-ota.txt"
  firmware_layout=rockchip-gpt-recovery-ota-v1
  if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
    partition_template="$chip/parameter-directory-ota.txt"
    firmware_layout=rockchip-gpt-directory-ota-v2
  fi
fi
userdata_uuid=9f1d6f04-1742-4c3f-aa9c-426bc7408fb7
images="$sdk/device/rockchip/common/images"
toolchain="$sdk/prebuilts/gcc/linux-x86/aarch64/gcc-arm-10.3-2021.07-x86_64-aarch64-none-linux-gnu/bin/aarch64-none-linux-gnu-gcc"
pack_dir="$sdk/tools/linux/Linux_Pack_Firmware/rockdev"
library="$rootfs/ubuntu-rootfs/usr/lib/aarch64-linux-gnu/libLLVM-15.so.1"

fail() {
  printf '::error::%s\n' "$*" >&2
  exit 1
}

require_file() {
  [[ -f "$1" && -s "$1" ]] || fail "Firmware input is missing or empty: $1"
}

rootfs_partition() {
  sed -nE 's/.*[, ](0x[[:xdigit:]]+)@(0x[[:xdigit:]]+)\(rootfs\).*/\1 \2/p' "$1"
}

prepare_pack_tools() (
  # ArmSoM publishes the Linux Rockchip tools with an RK3568 packaging example.
  revision=9737320c3a906fc4bcf25edf222258e80fc00c5b
  checksum=06049f3eb612de5d1a3866bffe4b1d8d7dabaef4fd38b07decd79380f5af5a36
  archive_url="https://raw.githubusercontent.com/ArmSoM/rockchip-tools/$revision/downloads/firmware-pack-tools/rockdev-linux-directory-snapshot.zip"
  temp_dir=$(mktemp -d "$RUNNER_TEMP/rockdev.XXXXXXXX")
  trap 'rm -rf "$temp_dir"' EXIT
  archive="$temp_dir/rockdev.zip"
  curl --fail --silent --show-error --location --retry 3 --connect-timeout 15 --max-time 120 \
    "$archive_url" --output "$archive"
  printf '%s  %s\n' "$checksum" "$archive" | sha256sum --check -
  for tool in afptool rkImageMaker; do
    unzip -p "$archive" "Linux_Pack_Firmware/rockdev/$tool" > "$temp_dir/$tool"
    require_file "$temp_dir/$tool"
    install -D -m 0755 "$temp_dir/$tool" "$pack_dir/$tool"
  done
)

# Check this board's static inputs before changing rootfs permissions or compiling.
require_file "$RUNNER_TEMP/htoold-arm64"
require_file "$RUNNER_TEMP/htool-ota-arm64"
require_file "$RUNNER_TEMP/htoold-pam-arm64"
require_file "$rootfs_policy"
[[ "$HOUZZKIT_FIXED_GPT" == 0 || "$HOUZZKIT_FIXED_GPT" == 1 ]] ||
  fail "HOUZZKIT_FIXED_GPT must be 0 or 1"
require_file "$PWD/.github/scripts/configure-apt-sources.sh"
require_file "$PWD/.github/scripts/houzzkit-containerd"
require_file "$PWD/.github/scripts/houzzkit-system-check"

for input in \
  "$chip/$defconfig" "$partition_template" "$chip/boot4recovery.its" \
  "$images/rk356x-recovery-arm64.cpio.gz" "$images/wipe_all-misc.img" \
  "$sdk/kernel/arch/arm64/configs/jl_v1_linux_defconfig" \
  "$sdk/kernel/arch/arm64/boot/dts/rockchip/rk3568-jl-rm01.dts" \
  "$sdk/kernel/ramdisk.img" "$sdk/rkbin/RKBOOT/RK3568MINIALL.ini" \
  "$sdk/u-boot/configs/rk3568_defconfig" "$sdk/rkbin/tools/mkimage" "$toolchain"; do
  require_file "$input"
done
case "$flavor" in
  ubuntu)
    require_file "$restore_script"
    require_file "$PWD/.github/scripts/install-ubuntu-compose.sh"
    for input in "$rootfs/emptydirlist.txt" "$rootfs/permission.txt" "$rootfs/symlinks.txt" \
      "$rootfs/ubuntu-rootfs/usr/lib/systemd/systemd"; do
      require_file "$input"
    done
    if [[ ! -s "$library" ]]; then
      require_file "$library.tar.gz"
    fi
    ;;
  armbian)
    for input in version.env config-houzzkit.conf prepare-rootfs.sh configure-rootfs.sh; do
      require_file "$armbian_profile/$input"
    done
    for rule in 51-tty.rules 51-ttyusb.rules; do
      require_file "$rootfs/ubuntu-rootfs/etc/udev/rules.d/$rule"
    done
    [[ -d "$rootfs/ubuntu-rootfs/usr/lib/firmware" ]] ||
      fail "Missing Ubuntu firmware blobs needed by Armbian"
    docker info >/dev/null || fail "Armbian rootfs requires Docker on the Linux build runner"
    ;;
  *) fail "Unknown firmware variant: $flavor" ;;
esac

for tool in gcc python2 python3 jq dtc fdtget fakeroot hexdump zstd mke2fs e2fsck debugfs dumpe2fs \
  setcap systemctl systemd-sysusers update-alternatives /usr/bin/time; do
  command -v "$tool" >/dev/null || fail "Host build tool is missing: $tool"
done
for header in openssl/ssl.h gmp.h mpc.h; do
  gcc -E -include "$header" - </dev/null >/dev/null || fail "Host header is missing: $header"
done
[[ -x "$toolchain" ]] || fail "Cross-compiler is not executable: $toolchain"
"$toolchain" --version
prepare_pack_tools

if [[ "$HOUZZKIT_FIXED_GPT" == 1 ]]; then
  read -r fixed_gpt_checksum _ < <(sha256sum "$partition_template")
fi
root_partuuid=$(sed -n 's/^uuid:rootfs=//p' "$partition_template")
[[ "$root_partuuid" =~ ^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$ ]] ||
  fail "Invalid rootfs PARTUUID in the F1 partition table"

if [[ "$flavor" == ubuntu ]]; then
  (cd "$rootfs" && sudo python3 "$restore_script")
  rootfs_tree="$rootfs/ubuntu-rootfs"
else
  staging=$(mktemp -d "$RUNNER_TEMP/f1-armbian.XXXXXXXX")
  arm_kernel=jl_v1_armbian_defconfig
  defconfig=szzn_rk3568_jl-rzw-v1_armbian-noble_defconfig
  rootfs_image="$sdk/rootfs/armbian-rootfs.img"
  kernel_config="$sdk/kernel/arch/arm64/configs/$arm_kernel"
  trap 'rm -f -- "$kernel_config" "$chip/$defconfig"; sudo rm -rf -- "$staging"' EXIT
  sed -e 's|^PREBUILT_ROOTFS_IMG=.*|PREBUILT_ROOTFS_IMG="rootfs/armbian-rootfs.img"|' \
    -e "s|^RK_KERNEL_CFG=.*|RK_KERNEL_CFG=\"$arm_kernel\"|" "$chip/$ubuntu_defconfig" > "$chip/$defconfig"
  cp "$sdk/kernel/arch/arm64/configs/jl_v1_linux_defconfig" "$kernel_config"
  "$sdk/kernel/scripts/config" --file "$kernel_config" -e MEMCG -e SWAP -e ZRAM -e CRYPTO_LZ4 \
    -e DEVTMPFS -e DEVTMPFS_MOUNT
  rootfs_tree="$staging/rootfs"
  bash "$armbian_profile/prepare-rootfs.sh" "$rootfs_tree" "$rootfs/ubuntu-rootfs/usr/lib/firmware" "$root_partuuid"

fi

# Capture the version from the same boot target that the BSP packs.
(cd "$sdk" && ./build.sh "$defconfig" && ./build.sh extboot </dev/null)
kernel_release=$(cat "$sdk/kernel/include/config/kernel.release")
for watchdog_config in DW_WATCHDOG=y WATCHDOG_HANDLE_BOOT_ENABLED=y WATCHDOG_OPEN_TIMEOUT=120 WATCHDOG_SYSFS=y; do
  grep -Fxq "CONFIG_$watchdog_config" "$sdk/kernel/.config" ||
    fail "Missing Force1 watchdog configuration: CONFIG_$watchdog_config"
done
# Native Tailscale requires IPv6 policy routing in both firmware variants.
grep -Fxq 'CONFIG_IPV6_MULTIPLE_TABLES=y' "$sdk/kernel/.config" ||
  fail "Missing IPv6 policy routing for Tailscale: CONFIG_IPV6_MULTIPLE_TABLES"
# Both images use the Force1 PCIe WLAN driver with its embedded firmware.
grep -qx 'CONFIG_RTL88x2CE=y' "$sdk/kernel/.config" || fail "Missing built-in RTL8822CE driver"
[[ "$kernel_release" =~ ^[0-9][A-Za-z0-9._+-]*$ ]] || fail "Invalid BSP kernel release"

modules="$sdk/kernel/extboot/lib/modules/$kernel_release"
bluetooth_module="kernel/drivers/bluetooth/rtk_btusb.ko"
grep -qx 'CONFIG_BT_HCIBTUSB_RTLBTUSB=m' "$sdk/kernel/.config" || fail "Missing BSP Realtek Bluetooth module"
require_file "$modules/$bluetooth_module"
if [[ "$flavor" == armbian ]]; then
  require_file "$modules/modules.order"
  sudo install -d "$rootfs_tree/usr/lib/modules/$kernel_release"
  sudo rsync -a --exclude=build --exclude=source "$modules/" "$rootfs_tree/usr/lib/modules/$kernel_release/"
  for feature in MEMCG SWAP ZRAM CRYPTO_LZ4; do
    grep -qx "CONFIG_$feature=y" "$sdk/kernel/.config" || fail "Missing Armbian kernel feature: $feature"
  done
fi

# Use the driver from this kernel build in both root filesystems.
sudo install -D -m 0644 "$modules/$bluetooth_module" "$rootfs_tree/usr/lib/modules/$kernel_release/$bluetooth_module"
for metadata in modules.builtin modules.builtin.modinfo; do
  require_file "$modules/$metadata"
  sudo install -m 0644 "$modules/$metadata" "$rootfs_tree/usr/lib/modules/$kernel_release/$metadata"
done
for blob in rtl8822cu_fw rtl8822cu_config; do
  source="$sdk/external/rkwifibt/firmware/realtek/RTL8822CE/$blob"
  require_file "$source"
  sudo install -D -m 0644 "$source" "$rootfs_tree/usr/lib/firmware/$blob"
done

printf 'firmware: flavor=%s stage=configure-apt\n' "$flavor"
sudo bash "$PWD/.github/scripts/configure-apt-sources.sh" "$rootfs_tree" "$flavor"
if [[ "$flavor" == ubuntu ]]; then
  sudo unshare --mount --propagation private bash "$PWD/.github/scripts/install-ubuntu-compose.sh" "$rootfs_tree"
  # Netplan uses networkd. Keep the snapshot's wait-online policy, while
  # ensuring the configured renderer and its resolver start on the device.
  sudo systemctl --root="$rootfs_tree" add-wants multi-user.target systemd-networkd.service
  sudo systemctl --root="$rootfs_tree" enable systemd-resolved.service
fi

for feature in TUN VLAN_8021Q NF_TABLES NF_TABLES_INET NF_TABLES_ARP NFT_CT NFT_FIB_INET NF_CT_NETLINK NF_CONNTRACK_MARK IP_MULTIPLE_TABLES IPV6_MULTIPLE_TABLES; do
  grep -qx "CONFIG_$feature=y" "$sdk/kernel/.config" || fail "Missing $feature support in $flavor kernel"
done
sudo bash "$PWD/.github/scripts/install-tailscale.sh" "$rootfs_tree"

# The Ubuntu snapshot also ships a generic btusb module for a different kernel setup.
sudo install -D -m 0644 "$PWD/htool/systemd/50-houzzkit-bluetooth.conf" \
  "$rootfs_tree/usr/lib/modprobe.d/50-houzzkit-bluetooth.conf"
if [[ -e "$rootfs_tree/usr/lib/systemd/system/brcm_patchram_plus.service" ]]; then
  sudo rm -f -- "$rootfs_tree/etc/systemd/system/multi-user.target.wants/brcm_patchram_plus.service"
fi
sudo depmod -b "$rootfs_tree" "$kernel_release"
grep -Eq '^alias usb:.* rtk_btusb$' "$rootfs_tree/usr/lib/modules/$kernel_release/modules.alias" ||
  fail "Missing USB modalias entries for the board Bluetooth driver"

# Pin the same firewall tools in both images after package installation.
for tool in iptables ip6tables; do
  target="/usr/sbin/${tool}-nft"
  [[ -x "$rootfs_tree$target" ]] || fail "Missing nft firewall tool in $flavor rootfs: $target"
  sudo update-alternatives --root "$rootfs_tree" --set "$tool" "$target" \
    || fail "Could not select $target in $flavor rootfs"

  for suffix in "" -save -restore; do
    link="$tool$suffix"
    [[ "$(readlink "$rootfs_tree/usr/sbin/$link")" == "/etc/alternatives/$link" &&
       "$(readlink "$rootfs_tree/etc/alternatives/$link")" == "$target$suffix" &&
       -x "$rootfs_tree$target$suffix" ]] \
      || fail "Incorrect nft alternative for $link in $flavor rootfs"
  done
done

case "$flavor" in
  ubuntu) distro_version=24.04 ;;
  armbian)
    source "$armbian_profile/version.env"
    distro_version=$ARMBIAN_VERSION
    ;;
esac
if [[ -n ${FIRMWARE_VERSION:-} ]]; then
  build_run_id=${GITHUB_RUN_ID:?GitHub Actions run ID is required for firmware metadata}
  [[ "$build_run_id" =~ ^[0-9]+$ ]] || fail "Invalid GitHub Actions run ID"
  read -r partition_template_sha256 _ < <(sha256sum "$partition_template")
  [[ "$partition_template_sha256" =~ ^[a-f0-9]{64}$ ]] || fail "Invalid partition template checksum"
  jq -n --arg version "$FIRMWARE_VERSION" --arg flavor "$flavor" \
    --arg distribution_version "$distro_version" --arg source_commit "$(git rev-parse HEAD)" \
    --arg build_run_id "$build_run_id" --arg kernel_release "$kernel_release" \
    --arg partition_template_sha256 "$partition_template_sha256" --arg layout "$firmware_layout" \
    '{version: $version, flavor: $flavor, distribution_version: $distribution_version,
      source_commit: $source_commit, board: "houzzkit-force1", build_run_id: $build_run_id,
      kernel_release: $kernel_release, partition_layout_id: $layout,
      partition_template_sha256: $partition_template_sha256}' > "$RUNNER_TEMP/houzzkit-firmware.json"
  sudo install -m 0644 "$RUNNER_TEMP/houzzkit-firmware.json" "$rootfs_tree/etc/houzzkit-firmware.json"
fi

storage_profile=rootfs
if [[ "$HOUZZKIT_FIXED_GPT" == 1 ]]; then
  storage_profile=userdata
fi
sudo bash "$PWD/htool/install-rootfs.sh" "$rootfs_tree" \
  "$RUNNER_TEMP/htoold-arm64" "$RUNNER_TEMP/htoold-pam-arm64" fresh "$RUNNER_TEMP/htool-ota-arm64" "$storage_profile"

# Verify runtime dependencies before sealing either rootfs.
for executable in docker dockerd containerd ctr rsync sync findmnt lsblk getfacl ip ss python3 resolvectl udisksctl udevadm mount bluetoothctl zstd tar df du nsenter umount tailscale tailscaled; do
  [[ -x "$rootfs_tree/usr/bin/$executable" ]] ||
    fail "Missing executable in $flavor rootfs: /usr/bin/$executable"
done
for executable in sfdisk wipefs blkid mkfs.ext4 mkfs.fat mkfs.exfat e2fsck; do
  [[ -x "$rootfs_tree/usr/sbin/$executable" ]] ||
    fail "Missing SSD executable in $flavor rootfs: /usr/sbin/$executable"
done
# Install the containerd storage selection.
sudo install -D -m 0755 "$PWD/.github/scripts/houzzkit-containerd" \
  "$rootfs_tree/usr/local/libexec/houzzkit-containerd"
sudo install -D -m 0644 "$PWD/htool/systemd/containerd.service.d/10-houzzkit-storage.conf" \
  "$rootfs_tree/usr/lib/systemd/system/containerd.service.d/10-houzzkit-storage.conf"
sudo install -D -m 0755 "$PWD/.github/scripts/houzzkit-system-check" \
  "$rootfs_tree/usr/local/sbin/houzzkit-system-check"
sudo python3 "$rootfs_policy" "$rootfs_tree" "$flavor"
if [[ "$HOUZZKIT_FIXED_GPT" == 1 ]]; then
  # The USB image initializes userdata once. OTA only carries boot and rootfs.
  if [[ "$HOUZZKIT_OTA_LAYOUT" != directory ]]; then
    export HOUZZKIT_USERDATA_IMAGE="$RUNNER_TEMP/houzzkit-userdata.img"
    mke2fs -q -t ext4 -F -m 0 -U "$userdata_uuid" -L houzzkit-data "$HOUZZKIT_USERDATA_IMAGE" 64M
    e2fsck -fn "$HOUZZKIT_USERDATA_IMAGE"
  fi
  sudo install -d -m 0755 "$rootfs_tree/userdata"
  sudo python3 - "$rootfs_tree/etc/docker/daemon.json" <<'PY_USERDATA'
import json
import sys
from pathlib import Path

path = Path(sys.argv[1])
settings = json.loads(path.read_text())
settings["data-root"] = "/userdata/docker"
path.write_text(json.dumps(settings, indent=2) + "\n")
PY_USERDATA
  [[ -x "$rootfs_tree/usr/lib/systemd/systemd-growfs" && -f "$rootfs_tree/usr/lib/systemd/system/systemd-growfs-root.service" ]] ||
    fail "Missing systemd root filesystem grow support in $flavor"
  sudo install -d "$rootfs_tree/usr/lib/systemd/system/systemd-growfs-root.service.d"
  printf '[Unit]\nBefore=local-fs.target\n' |
    sudo tee "$rootfs_tree/usr/lib/systemd/system/systemd-growfs-root.service.d/10-houzzkit.conf" >/dev/null
  sudo sed -i -E '/^[[:space:]]*[^#[:space:]]+[[:space:]]+\/[[:space:]]/d' "$rootfs_tree/etc/fstab"
  printf 'PARTUUID=%s / ext4 defaults,x-systemd.growfs 0 1\n' "$root_partuuid" |
    sudo tee -a "$rootfs_tree/etc/fstab" >/dev/null
  for service in docker containerd; do
    sudo install -d -m 0755 "$rootfs_tree/usr/lib/systemd/system/$service.service.d"
    sudo tee "$rootfs_tree/usr/lib/systemd/system/$service.service.d/20-houzzkit-userdata.conf" >/dev/null <<EOF
[Unit]
Requires=htool-userdata-identity.service
After=htool-userdata-identity.service

[Service]
ExecCondition=/usr/local/bin/htoold ssd-runtime-allowed
ExecStartPre=/usr/local/bin/htoold ssd-prepare-runtime $service
EOF
  done
  sudo tee -a "$rootfs_tree/usr/lib/systemd/system/docker.service.d/20-houzzkit-userdata.conf" >/dev/null <<'EOF'

[Service]
ExecStartPost=-/usr/bin/systemctl --no-block start htool-ssd-resume.service
EOF
  sudo tee -a "$rootfs_tree/usr/lib/systemd/system/containerd.service.d/20-houzzkit-userdata.conf" >/dev/null <<'EOF'

[Service]
ExecStart=
ExecStart=/usr/local/libexec/houzzkit-containerd --root /userdata/containerd
EOF
  if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
    sudo sed -i -E '/^[[:space:]]*[^#[:space:]]+[[:space:]]+\/[[:space:]]/d' "$rootfs_tree/etc/fstab"
    printf '[Unit]\nAfter=systemd-remount-fs.service\n\n[Service]\nExecStart=\nExecStart=/usr/lib/systemd/systemd-growfs /run/houzzkit/sysroot\n' |
      sudo tee -a "$rootfs_tree/usr/lib/systemd/system/systemd-growfs-root.service.d/10-houzzkit.conf" >/dev/null
    sudo systemctl --root="$rootfs_tree" add-wants local-fs.target systemd-growfs-root.service
  else
    printf '\nUUID=%s /userdata ext4 defaults,nodev,nosuid,x-systemd.growfs 0 2\n' "$userdata_uuid" |
      sudo tee -a "$rootfs_tree/etc/fstab" >/dev/null
  fi
fi

if [[ "$ota_baseline" == 1 ]]; then
  for service in docker containerd; do
    printf '[Service]\nExecCondition=/usr/local/bin/htool-ota runtime-allowed\n' |
      sudo tee "$rootfs_tree/usr/lib/systemd/system/$service.service.d/30-houzzkit-ota.conf" >/dev/null
  done
  sudo install -m 0600 "$rootfs_tree/etc/docker/daemon.json" "$rootfs_tree/etc/htool/ota-docker-defaults.json"
  sudo python3 - "$rootfs_tree" <<'PY_NETWORK_DEFAULTS'
import hashlib
import json
import sys
from pathlib import Path

etc = Path(sys.argv[1]).resolve() / "etc"
patterns = (
    "netplan/*.yaml", "systemd/network/*.network", "systemd/network/*.netdev",
    "systemd/network/*.link", "systemd/network/*.network.d/*.conf",
    "systemd/network/*.netdev.d/*.conf", "systemd/network/*.link.d/*.conf",
    "systemd/resolved.conf", "systemd/resolved.conf.d/*.conf",
    "default/ufw", "ufw/ufw.conf", "ufw/*.rules",
    "firewalld/firewalld.conf", "firewalld/*.xml", "firewalld/*/*.xml",
    "iptables/rules.v4", "iptables/rules.v6", "nftables.conf", "nftables.d/*.nft",
)
defaults = {}
for pattern in patterns:
    for path in etc.glob(pattern):
        if not path.is_file() or path.resolve() != path or path.stat().st_size > 65536:
            raise ValueError(f"Invalid stock network configuration: {path}")
        defaults[path.relative_to(etc).as_posix()] = hashlib.sha256(path.read_bytes()).hexdigest()
manifest = etc / "htool/ota-network-defaults.json"
manifest.write_text(json.dumps(defaults, sort_keys=True) + "\n")
manifest.chmod(0o600)
PY_NETWORK_DEFAULTS
  [[ "$FIRMWARE_VERSION" =~ ^houzzkit-firmware-(ubuntu|armbian)-([0-9]{4})_([0-9]{2})_([0-9]{2})(_([1-9][0-9]{0,5}))?$ ]] ||
    fail "Invalid OTA release sequence"
  day="${BASH_REMATCH[2]}${BASH_REMATCH[3]}${BASH_REMATCH[4]}"
  serial="${BASH_REMATCH[6]:-0}"
  sequence=$((10#$day * 1000000 + 10#$serial + 1))
  (
    cd htool
    CGO_ENABLED=0 go build -trimpath -o "$RUNNER_TEMP/htool-ota-host" ./cmd/htool-ota
  )
  export HOUZZKIT_BOOT_CONTROL_IMAGE="$RUNNER_TEMP/ota-control.img"
  export HOUZZKIT_OTA_RECOVERY_RAMDISK="$RUNNER_TEMP/houzzkit-recovery.cpio.gz"
  "$RUNNER_TEMP/htool-ota-host" make-boot-control -output "$HOUZZKIT_BOOT_CONTROL_IMAGE" -sequence "$sequence"
  recovery_tree=$(mktemp -d "$RUNNER_TEMP/houzzkit-recovery.XXXXXXXX")
  sudo python3 .github/scripts/stage-ota-recovery.py "$rootfs_tree" "$recovery_tree" \
    "$RUNNER_TEMP/htool-ota-arm64" "$RUNNER_TEMP/htoold-arm64" "$HOUZZKIT_OTA_LAYOUT"
  sudo mknod -m 0600 "$recovery_tree/dev/console" c 5 1
  (cd "$recovery_tree" && sudo find . -print0 | sudo cpio --null -o -H newc --owner 0:0 | gzip -n) > "$HOUZZKIT_OTA_RECOVERY_RAMDISK"
  sudo install -d -m 0755 "$rootfs_tree/etc/houzzkit-ota"
  sudo systemctl --root="$rootfs_tree" disable ssh.socket
  sudo systemctl --root="$rootfs_tree" enable ssh.service htool-ota-confirm.timer htool-ota-trial-deadline.timer
fi

packed_tree="$rootfs_tree"
image_prefix=
if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
  sudo dpkg-query --admindir="$rootfs_tree/var/lib/dpkg" -W -f='${Package} ${db:Status-Status}\n' |
    awk '$2 == "installed" {print $1}' | sort -u |
    sudo tee "$rootfs_tree/etc/htool/ota-stock-packages" >/dev/null
  output=$(mktemp -d "$RUNNER_TEMP/f1-directory.XXXXXXXX")
  packed_tree=$(mktemp -d "$(dirname "$rootfs_tree")/.f1-sysroot.XXXXXXXX")
  sudo chown 0:0 "$packed_tree"
  sudo chmod 0755 "$packed_tree"
  image_prefix="/deployments/$sequence"
  boot_tree="$output/boot"
  boot_deployment="$boot_tree$image_prefix"
  sudo install -d -m 0755 "$packed_tree$image_prefix" "$packed_tree/userdata"
  sudo install -d -m 0755 "$rootfs_tree"/{boot,run,proc,sys,dev,userdata}
  sudo cp -al "$rootfs_tree/." "$packed_tree$image_prefix/"
  mkdir -p "$boot_deployment"
  install -m 0644 "$sdk/kernel/extboot/Image-$kernel_release" "$boot_deployment/Image"
  install -m 0644 "$sdk/kernel/extboot/rk-kernel.dtb" "$boot_deployment/board.dtb"
  install -m 0644 "$HOUZZKIT_OTA_RECOVERY_RAMDISK" "$boot_deployment/initrd"
  cat > "$boot_deployment/extlinux.conf" <<EOF_BOOT
default houzzkit
label houzzkit
  kernel $image_prefix/Image
  fdt $image_prefix/board.dtb
  initrd $image_prefix/initrd
  append rw console=tty0 console=ttyFIQ0,1500000n8 houzzkit.deployment=$sequence
EOF_BOOT
  sudo chown -R 0:0 "$boot_tree"
  export HOUZZKIT_DIRECTORY_BOOT_IMAGE="$output/boot.img"
  # Size the boot filesystem from the same GPT template used for packaging.
  directory_boot_sectors=$(sed -nE 's/.*[, ](0x[[:xdigit:]]+)@0x[[:xdigit:]]+\(boot(:bootable)?\).*/\1/p' "$partition_template")
  [[ "$directory_boot_sectors" =~ ^0x[[:xdigit:]]+$ ]] ||
    fail "Cannot parse directory OTA boot partition capacity"
  directory_boot_bytes=$((directory_boot_sectors * 512))
  (( directory_boot_bytes > 16 * 1024 * 1024 && directory_boot_bytes % 4096 == 0 )) ||
    fail "Invalid directory OTA boot partition capacity"
  # Keep this filesystem compatible with the BSP's U-Boot ext4 reader.
  mke2fs -q -t ext4 -F -m 0 -O ^64bit,^metadata_csum -L boot -d "$boot_tree" "$HOUZZKIT_DIRECTORY_BOOT_IMAGE" "$((directory_boot_bytes / 1024))K"
  e2fsck -fn "$HOUZZKIT_DIRECTORY_BOOT_IMAGE"
  boot_tar="$output/boot.tar"
  root_tar="$output/rootfs.tar"
  tar --format=pax --numeric-owner -C "$boot_deployment" -cf "$boot_tar" .
  sudo tar --format=pax --numeric-owner --xattrs --xattrs-include='*' --acls --one-file-system \
    -C "$packed_tree$image_prefix" -cf "$root_tar" .
  sudo chown "$(id -u):$(id -g)" "$root_tar"
  count=$(sudo find "$packed_tree$image_prefix" -xdev -printf '.' | wc -c)
  root_budget=$(( $(stat -c %s "$root_tar") + count * 4096 ))
  boot_size=$(stat -c %s "$boot_tar")
  (( boot_size * 2 + 16 * 1024 * 1024 < directory_boot_bytes )) ||
    fail "Boot filesystem cannot hold two generated deployment boot sets: set=$boot_size bytes, capacity=$directory_boot_bytes bytes, reserve=16777216 bytes"
  "$RUNNER_TEMP/htool-ota-host" pack -dir "$RUNNER_TEMP/ota" -metadata "$RUNNER_TEMP/houzzkit-firmware.json" \
    -boot "$boot_tar" -rootfs "$root_tar" -sequence "$sequence" -minimum-recovery 2 -recovery-protocol 2 \
    -control-protocol 2 -data-schema 2 -deployment-bytes "$root_budget" -deployment-inodes "$count"
  rm -f "$boot_tar" "$root_tar"
fi

# Size from allocated blocks, with space for the ext4 journal and inode tables.
read -r used_mib _ < <(sudo du -sm "$rootfs_tree")
rootfs_headroom_mib=256
if [[ "$ota_baseline" == 1 ]]; then
  # The replacement filesystem needs space for the optional 1Panel runtime.
  rootfs_headroom_mib=512
fi
rootfs_mib=$((used_mib + used_mib / 5 + rootfs_headroom_mib))
if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
  rootfs_start=$(sed -nE 's/.*,-@(0x[[:xdigit:]]+)\(rootfs:grow\).*/\1/p' "$partition_template")
  rootfs_sectors=0x03000000
else
  read -r rootfs_sectors rootfs_start <<< "$(rootfs_partition "$partition_template")"
fi
[[ "$rootfs_sectors" =~ ^0x[0-9a-fA-F]+$ && "$rootfs_start" =~ ^0x[0-9a-fA-F]+$ ]] ||
  fail "Cannot determine rootfs partition size and start from $partition_template"
((rootfs_mib * 2048 <= rootfs_sectors)) ||
  fail "$flavor rootfs image needs ${rootfs_mib} MiB, partition allows $((rootfs_sectors / 2048)) MiB"
printf 'firmware: flavor=%s stage=pack-rootfs source_mib=%s image_mib=%s partition_mib=%s\n' \
  "$flavor" "$used_mib" "$rootfs_mib" "$((rootfs_sectors / 2048))"
sudo mke2fs -q -t ext4 -F -m 0 -d "$packed_tree" "$rootfs_image" "${rootfs_mib}M"
sudo chown "$(id -u):$(id -g)" "$rootfs_image"
e2fsck -fn "$rootfs_image"
sudo python3 "$rootfs_policy" "$rootfs_tree" "$flavor" --verify-image "$rootfs_image" --image-prefix "$image_prefix"
if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
  sudo rm -rf -- "$packed_tree"
fi
LC_ALL=C dumpe2fs -h "$rootfs_image" |
  awk '/^(Block size|Block count|Free blocks|Inode count|Free inodes):/ {print}'
if [[ "$ota_baseline" == 1 ]]; then
  LC_ALL=C dumpe2fs -h "$rootfs_image" |
    awk '/^Block size:/ {block = $NF} /^Free blocks:/ {free = $NF}
         END { exit !(block * free >= 400 * 1024 * 1024) }' ||
    fail "The OTA rootfs lacks space to restore the optional 1Panel runtime"
fi

(
  cd "$sdk"
  if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
    # Full USB images already contain a confirmed deployment. Clear the
    # default bootloader message while retaining the BSP misc image size.
    export HOUZZKIT_DIRECTORY_MISC_IMAGE="$RUNNER_TEMP/directory-misc.img"
    python3 - "$images/wipe_all-misc.img" "$HOUZZKIT_DIRECTORY_MISC_IMAGE" <<'PY_MISC_SEED'
from pathlib import Path
import sys

path = Path(sys.argv[1])
data = bytearray(path.read_bytes())
offset, size = 0x4000, 2048
if len(data) < offset + size or data[offset:offset + 32].split(b"\0", 1)[0] != b"boot-recovery":
    raise SystemExit("Unexpected BSP misc bootloader message layout")
if not data[offset + 64:offset + size].startswith(b"recovery\n--wipe_all"):
    raise SystemExit("Unexpected BSP misc recovery arguments")
data[offset:offset + size] = bytes(size)
Path(sys.argv[2]).write_bytes(data)
PY_MISC_SEED
  fi
  ./build.sh "$defconfig"
  ./build.sh all </dev/null
  [[ "$(cat kernel/include/config/kernel.release)" == "$kernel_release" ]] ||
    fail "Packaged kernel release differs from the prebuilt boot target"

  # Check the Docker bridge and firewall features in the final kernel.
  for feature in BRIDGE BRIDGE_NETFILTER VETH NET_NS IPV6 NETFILTER NF_CONNTRACK NF_NAT NETFILTER_XTABLES \
    NF_TABLES NF_TABLES_INET NF_TABLES_IPV4 NF_TABLES_IPV6 \
    NFT_COMPAT NFT_CT NFT_NAT NFT_MASQ NFT_REDIR NFT_REJECT; do
    grep -qx "CONFIG_${feature}=y" kernel/.config \
      || fail "Missing $flavor kernel feature for Docker networking: $feature"
  done

  pack_dir=output/update/Image
  [[ "$pack_dir/rootfs.img" -ef "$rootfs_image" ]] ||
    fail "Rockchip packaging selected a rootfs other than the verified $flavor ext4 image"

  # The BSP recalculates rootfs and userdata boundaries during update.img packing.
  packed_parameter="$pack_dir/parameter.txt"
  require_file "$packed_parameter"
  if [[ "$HOUZZKIT_FIXED_GPT" == 1 ]]; then
    printf '%s  %s\n' "$fixed_gpt_checksum" "$packed_parameter" | sha256sum --check --status ||
      fail "Rockchip packaging changed the fixed GPT template"
  fi
  if [[ "$HOUZZKIT_OTA_LAYOUT" != directory ]]; then
    read -r packed_sectors packed_start <<< "$(rootfs_partition "$packed_parameter")"
    userdata_start=$(sed -nE 's/.*,-@(0x[[:xdigit:]]+)\(userdata:grow\).*/\1/p' "$packed_parameter")
    [[ "$packed_sectors" =~ ^0x[0-9a-fA-F]+$ && "$packed_start" =~ ^0x[0-9a-fA-F]+$ &&
       "$userdata_start" =~ ^0x[0-9a-fA-F]+$ ]] ||
      fail "Cannot parse the packed rootfs and userdata partition boundaries"
    packed_uuid=$(sed -n 's/^uuid:rootfs=//p' "$packed_parameter")
    image_bytes=$(stat -c %s "$rootfs_image")
    [[ "${packed_uuid,,}" == "${root_partuuid,,}" ]] &&
      ((packed_start == rootfs_start && packed_sectors * 512 >= image_bytes &&
        packed_start + packed_sectors <= userdata_start)) ||
      fail "Packed partition table changed the rootfs identity, truncates the image, or has an incorrect userdata boundary"
    printf 'firmware: flavor=%s stage=verify-pack rootfs_start=%s rootfs_sectors=%s userdata_start=%s\n' \
      "$flavor" "$packed_start" "$packed_sectors" "$userdata_start"
  else
    for config in PARTITION_UUIDS CMD_PXE CMD_FS_GENERIC CMD_EXT4; do
      grep -qx "CONFIG_$config=y" u-boot/.config || fail "Missing directory OTA U-Boot feature: $config"
    done
    [[ "$pack_dir/boot.img" -ef "$HOUZZKIT_DIRECTORY_BOOT_IMAGE" ]] ||
      fail "Rockchip packaging selected a different deployment boot filesystem"
    [[ ! -e "$pack_dir/userdata.img" ]] || fail "Directory OTA must not ship a separate userdata image"
  fi

  manifest="$pack_dir/package-file"
  require_file "$manifest"
  if [[ -n ${HOUZZKIT_BOOT_CONTROL_IMAGE:-} ]]; then
    [[ "$pack_dir/ota-control.img" -ef "$HOUZZKIT_BOOT_CONTROL_IMAGE" ]] ||
      fail "Rockchip packaging selected different OTA control bytes"
    awk '$1 == "ota-control" && $2 == "ota-control.img" { found = 1 } END { exit !found }' "$manifest" ||
      fail "Fixed OTA USB package is missing the boot control seed"
    grep -qx 'CONFIG_HOUZZKIT_F1_OTA_BOOT=y' u-boot/.config ||
      fail "OTA USB package uses U-Boot without persistent boot control"
    for config in DEFAULT_DEVICE_TREE OF_LIST; do
      grep -qx "CONFIG_${config}=\"rk3568-houzzkit-f1\"" u-boot/.config ||
        fail "OTA USB package uses the wrong U-Boot device tree for $config"
    done
    for config in USING_KERNEL_DTB SYS_I2C_ROCKCHIP DM_PMIC PMIC_RK8XX DM_REGULATOR REGULATOR_RK8XX; do
      grep -qx "CONFIG_${config}=y" u-boot/.config || fail "Missing U-Boot PMIC dependency: $config"
    done
    uboot_fit="$pack_dir/uboot.img"
    require_file "$uboot_fit"
    uboot_dtb="$RUNNER_TEMP/houzzkit-uboot-control.dtb"
    dtb_position=$(fdtget -t u "$uboot_fit" /images/fdt data-position)
    dtb_size=$(fdtget -t u "$uboot_fit" /images/fdt data-size)
    [[ "$dtb_position" =~ ^[0-9]+$ && "$dtb_size" =~ ^[1-9][0-9]*$ ]] ||
      fail "Invalid U-Boot FIT DTB extent"
    # Rockchip's package directory contains links to the built images.
    uboot_fit_bytes=$(stat -Lc %s "$uboot_fit")
    ((dtb_position + dtb_size <= uboot_fit_bytes)) ||
      fail "U-Boot FIT DTB extent (offset=$dtb_position, size=$dtb_size) exceeds the $uboot_fit_bytes-byte image"
    dd if="$uboot_fit" of="$uboot_dtb" bs=1 skip="$dtb_position" count="$dtb_size" status=none
    npu_pmic=/i2c@fdd40000/pmic@20
    npu_regulator="$npu_pmic/regulators/DCDC_REG4"
    pmic_gpio=/pinctrl/gpio@fdd60000
    pmic_pin=/pinctrl/f1-pmic/pmic-int
    pmic_gpio_phandle=$(fdtget -t x "$uboot_dtb" "$pmic_gpio" phandle) ||
      fail "Packed U-Boot FIT is missing the F1 PMIC GPIO phandle"
    pmic_pin_phandle=$(fdtget -t x "$uboot_dtb" "$pmic_pin" phandle) ||
      fail "Packed U-Boot FIT is missing the F1 PMIC pinctrl phandle"
    read -r pin_bank pin_number pin_function pin_config extra <<< \
      "$(fdtget -t x "$uboot_dtb" "$pmic_pin" rockchip,pins)"
    [[ "$(fdtget "$uboot_dtb" /i2c@fdd40000 status)" == okay &&
       "$(fdtget "$uboot_dtb" "$npu_pmic" compatible)" == rockchip,rk809 &&
       "$(fdtget -t x "$uboot_dtb" "$npu_pmic" reg)" == 20 &&
       "$(fdtget -t u "$uboot_dtb" "$npu_pmic" interrupts)" == "3 8" &&
       -n "$pmic_gpio_phandle" && -n "$pmic_pin_phandle" &&
       "$(fdtget -t x "$uboot_dtb" "$npu_pmic" interrupt-parent)" == "$pmic_gpio_phandle" &&
       "$(fdtget -t x "$uboot_dtb" "$npu_pmic" pinctrl-0)" == "$pmic_pin_phandle" &&
       "$pin_bank" == 0 && "$pin_number" == 3 && "$pin_function" == 0 && -n "$pin_config" && -z "$extra" &&
       "$(fdtget "$uboot_dtb" "$npu_regulator" regulator-name)" == vdd_npu &&
       "$(fdtget -t u "$uboot_dtb" "$npu_regulator" regulator-init-microvolt)" == 900000 ]] &&
      fdtget "$uboot_dtb" "$pmic_gpio" gpio-controller >/dev/null &&
      fdtget "$uboot_dtb" "$npu_regulator" regulator-boot-on >/dev/null &&
      fdtget "$uboot_dtb" "$npu_regulator" regulator-always-on >/dev/null ||
      fail "Packed U-Boot FIT is missing the F1 NPU regulator configuration"
  fi
  if [[ "$HOUZZKIT_FIXED_GPT" == 1 && "$HOUZZKIT_OTA_LAYOUT" != directory ]]; then
    [[ "$pack_dir/userdata.img" -ef "$HOUZZKIT_USERDATA_IMAGE" ]] ||
      fail "Rockchip packaging selected different userdata bytes"
    awk '$1 == "userdata" && $2 == "userdata.img" { found = 1 } END { exit !found }' "$manifest" ||
      fail "Fixed-layout USB package is missing the ext4 userdata seed"
  fi
  for input in MiniLoaderAll.bin parameter.txt uboot.img boot.img recovery.img misc.img rootfs.img; do
    require_file "output/firmware/$input"
    awk -v name="$input" '$2 == name { found = 1 } END { exit !found }' "$manifest" ||
      fail "Rockchip package manifest is missing: $input"
  done
  boot_sectors=$(sed -nE 's/.*[, ](0x[[:xdigit:]]+)@0x[[:xdigit:]]+\(boot(:bootable)?\).*/\1/p' "$packed_parameter")
  [[ "$boot_sectors" =~ ^0x[[:xdigit:]]+$ ]] ||
    fail "Cannot parse the packed boot partition capacity"
  [[ "$pack_dir/boot.img" -ef output/firmware/boot.img ]] ||
    fail "Rockchip packaging selected a different boot image"
  boot_bytes=$(stat -Lc %s "$pack_dir/boot.img")
  (( boot_bytes <= boot_sectors * 512 )) ||
    fail "Packed boot image has $boot_bytes bytes, exceeding its partition"
  recovery_sectors=$(sed -nE 's/.*[, ](0x[[:xdigit:]]+)@0x[[:xdigit:]]+\(recovery\).*/\1/p' "$packed_parameter")
  [[ "$recovery_sectors" =~ ^0x[[:xdigit:]]+$ ]] ||
    fail "Cannot parse the packed recovery partition capacity"
  [[ "$pack_dir/recovery.img" -ef output/firmware/recovery.img ]] ||
    fail "Rockchip packaging selected a different recovery image"
  recovery_bytes=$(stat -Lc %s "$pack_dir/recovery.img")
  (( recovery_bytes <= recovery_sectors * 512 )) ||
    fail "Packed recovery image has $recovery_bytes bytes, exceeding its partition"
  printf 'firmware: flavor=%s stage=verify-recovery bytes=%s partition_bytes=%s\n' \
    "$flavor" "$recovery_bytes" "$((recovery_sectors * 512))"

  # Only a provisioned OTA layout may emit online-update assets. Always use
  # the exact boot and rootfs images checked against the packed partition table.
  if [[ -f "$RUNNER_TEMP/houzzkit-firmware.json" &&
        "$(jq -r '.partition_layout_id' "$RUNNER_TEMP/houzzkit-firmware.json")" == rockchip-gpt-recovery-ota-v1 ]]; then
    [[ "$HOUZZKIT_FIXED_GPT" == 1 ]] || fail "OTA assets require fixed GPT"
    [[ -s "$HOUZZKIT_OTA_RECOVERY_RAMDISK" ]] || fail "OTA assets require the independent Recovery"
    "$RUNNER_TEMP/htool-ota-host" pack -dir "$RUNNER_TEMP/ota" \
      -metadata "$RUNNER_TEMP/houzzkit-firmware.json" \
      -boot "$pack_dir/boot.img" -rootfs "$pack_dir/rootfs.img" \
      -sequence "$sequence" -minimum-recovery 1 -recovery-protocol 1 -control-protocol 1 -data-schema 1
  fi

  image=output/firmware/update.img
  require_file "$image"
  # The BSP publishes this path as a symlink. zstd expects a regular file.
  image=$(realpath "$image")
  [[ "$(head -c 4 "$image")" == RKFW ]] || fail "Invalid Rockchip firmware header: $image"
  if [[ "$HOUZZKIT_OTA_LAYOUT" == directory ]]; then
    cmp -s "$HOUZZKIT_DIRECTORY_MISC_IMAGE" "$pack_dir/misc.img" || fail "BSP packed a different misc image"
    python3 - "$image" "$HOUZZKIT_DIRECTORY_MISC_IMAGE" "$uboot_fit" <<'PY_BOOT_VERIFY'
import mmap
from pathlib import Path
import struct
import sys

expected = {b"misc": Path(sys.argv[2]).read_bytes(), b"uboot": Path(sys.argv[3]).read_bytes()}
with Path(sys.argv[1]).open("rb") as source, mmap.mmap(source.fileno(), 0, access=mmap.ACCESS_READ) as image:
    archive = image.find(b"RKAF", 0, min(len(image), 4 * 1024 * 1024))
    if archive < 0:
        raise SystemExit("Missing RKAF archive in the USB image")
    seen = set()
    for index in range(16):
        entry = archive + 140 + index * 112
        name = image[entry:entry + 32].split(b"\0", 1)[0]
        if name not in expected:
            continue
        offset, _, _, size = struct.unpack_from("<4I", image, entry + 96)
        if name in seen or image[archive + offset:archive + offset + size] != expected[name]:
            raise SystemExit(f"USB image {name.decode()} differs from its verified input")
        seen.add(name)
    if seen != expected.keys():
        raise SystemExit("USB image is missing verified boot inputs")
PY_BOOT_VERIFY
  fi
  compressed="$RUNNER_TEMP/houzzkit-firmware.img.zst"
  zstd -T0 -6 "$image" -o "$compressed"
  zstd -t "$compressed"
)
