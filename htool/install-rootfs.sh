#!/usr/bin/env bash
set -euo pipefail

rootfs=${1:?rootfs tree is required}
binary=${2:?htoold Linux ARM64 binary is required}
pam_helper=${3:?htoold Linux ARM64 PAM helper is required}
project=$(dirname "$(realpath "$0")")
rootfs=$(realpath "$rootfs")
[[ "$rootfs" != / ]] || { echo "Use an offline rootfs" >&2; exit 1; }
mode=${4:-fresh}
ota_binary=${5:-}
storage_profile=${6:-rootfs}
[[ "$storage_profile" == rootfs || "$storage_profile" == userdata ]] || exit 1
[[ "$storage_profile" != userdata || "$mode" == fresh ]] || exit 1
[[ "$mode" == fresh || "$mode" == preserve-state ]] || exit 1

test -f "$rootfs/etc/passwd"
test -f "$rootfs/etc/ssh/sshd_config"
test -x "$rootfs/usr/sbin/useradd"
test -x "$rootfs/usr/sbin/chpasswd"
test -x "$rootfs/usr/bin/su"
test -x "$rootfs/usr/sbin/avahi-daemon"
test -f "$rootfs/etc/avahi/avahi-daemon.conf"
test -e "$rootfs/usr/lib/aarch64-linux-gnu/libpam.so.0"
test -f "$rootfs/usr/lib/aarch64-linux-gnu/security/pam_unix.so"
install -D -m 0755 "$binary" "$rootfs/usr/local/bin/htoold"
install -D -m 0644 "$project/GORILLA-WEBSOCKET-LICENSE" "$rootfs/usr/share/doc/htoold/GORILLA-WEBSOCKET-LICENSE"
for notice in YAML-LICENSE YAML-NOTICE; do
  install -D -m 0644 "$project/$notice" "$rootfs/usr/share/doc/htoold/$notice"
done
install -D -m 0644 "$project/MCP-DEPENDENCIES-LICENSE" "$rootfs/usr/share/doc/htoold/MCP-DEPENDENCIES-LICENSE"
install -D -m 0750 "$pam_helper" "$rootfs/usr/local/libexec/htoold-pam"
install -D -m 0644 "$project/pam/htoold" "$rootfs/etc/pam.d/htoold"
install -D -m 0644 "$project/systemd/60-houzzkit-watchdog.conf" \
  "$rootfs/usr/lib/systemd/system.conf.d/60-houzzkit-watchdog.conf"
install -D -m 0644 "$project/systemd/htool.sysusers.conf" "$rootfs/usr/lib/sysusers.d/htool.conf"
install -D -m 0755 "$project/scripts/htool-mcp-shell" "$rootfs/usr/local/libexec/htool-mcp-shell"
if ! grep -Eq '^[[:space:]]*Include[[:space:]]+/etc/ssh/sshd_config[.]d/[*][.]conf([[:space:]]|$)' "$rootfs/etc/ssh/sshd_config"; then
  echo "Missing OpenSSH configuration directory include" >&2
  exit 1
fi
install -D -m 0644 "$project/ssh/htool-mcp.conf" "$rootfs/etc/ssh/sshd_config.d/90-houzzkit-mcp.conf"
install -d -m 0700 "$rootfs/etc/htool"
install -d -m 0755 "$rootfs/etc/systemd/system/ssh.service.d"
if [[ "$mode" == fresh ]]; then
  rm -f -- "$rootfs"/etc/ssh/ssh_host_*
  cat > "$rootfs/etc/systemd/system/ssh.service.d/10-generate-host-keys.conf" <<'EOF'
[Service]
ExecStartPre=
ExecStartPre=/usr/bin/ssh-keygen -A
ExecStartPre=/usr/sbin/sshd -t
EOF
fi
sed -i -E '/^[[:space:]]*(host-name|allow-interfaces)[[:space:]]*=/d; /^\[server\]$/a host-name=houzzkit' \
  "$rootfs/etc/avahi/avahi-daemon.conf"
[[ -x "$rootfs/usr/bin/curl" ]] || { echo "Missing curl for Wi-Fi failover" >&2; exit 1; }
# Apply the same controller startup policy as the stock Ubuntu snapshot.
install -d -m 0755 "$rootfs/etc/bluetooth"
printf '[Policy]\nAutoEnable=true\n' > "$rootfs/etc/bluetooth/main.conf"
chmod 0644 "$rootfs/etc/bluetooth/main.conf"
for binary in wpa_supplicant wpa_cli; do
  [[ -x "$rootfs/usr/sbin/$binary" ]] || { echo "Missing Wi-Fi tool: $binary" >&2; exit 1; }
done
install -D -m 0644 "$project/systemd/30-htool-wifi.network" "$rootfs/usr/lib/systemd/network/30-htool-wifi.network"
install -D -m 0644 "$project/systemd/72-htool-wifi.rules" "$rootfs/usr/lib/udev/rules.d/72-htool-wifi.rules"
# The board service owns association through its private control socket.
systemctl --root="$rootfs" disable wpa_supplicant.service
for unit in "$project"/systemd/*.{service,socket}; do
  install -D -m 0644 "$unit" "$rootfs/usr/lib/systemd/system/${unit##*/}"
done
for unit in docker.service docker.socket containerd.service 1panel.service 1panel-core.service 1panel-agent.service htool-ota-panel.service; do
  destination="$rootfs/usr/lib/systemd/system/$unit.d/65-houzzkit-ota-runtime.conf"
  install -d -m 0755 "$(dirname "$destination")"
  printf '[Unit]\nConditionPathExists=!/etc/htool/ota-runtime-hold.json\n' > "$destination"
  chmod 0644 "$destination"
done
for timer in htool-ssd.timer htool-ssd-watch.timer; do
  install -D -m 0644 "$project/systemd/$timer" "$rootfs/usr/lib/systemd/system/$timer"
done
install -D -m 0755 "$project/scripts/houzzkit-ethernet-tuning" \
  "$rootfs/usr/local/libexec/houzzkit-ethernet-tuning"
# Retire the inherited unit that matches only the PCIe r8125 driver.
rm -f -- "$rootfs/etc/systemd/system/setup-eth-smp.service" \
  "$rootfs/etc/systemd/system/multi-user.target.wants/setup-eth-smp.service" \
  "$rootfs/usr/lib/systemd/system/setup-eth-smp.service"
install -D -m 0644 "$project/systemd/docker.service.d/10-htool-hardware.conf" \
  "$rootfs/usr/lib/systemd/system/docker.service.d/10-htool-hardware.conf"
install -D -m 0644 "$project/systemd/docker.socket.d/10-houzzkit-permissions.conf" \
  "$rootfs/usr/lib/systemd/system/docker.socket.d/10-houzzkit-permissions.conf"
systemd-sysusers --root="$rootfs" htool.conf
# An impossible password hash permits public-key authentication even without PAM.
usermod --root "$rootfs" --password '*' htool-mcp
rm -f -- "$rootfs/usr/lib/systemd/system/htool-web.service"
if [[ -L "$rootfs/etc/systemd/system/multi-user.target.wants/htool-web.service" ]]; then
  rm -- "$rootfs/etc/systemd/system/multi-user.target.wants/htool-web.service"
fi
if [[ "$mode" == fresh ]]; then
  # The first-boot form is the only source of the initial root password.
  usermod --root "$rootfs" --password '!' root
  rm -f -- "$rootfs/etc/shadow-"
  printf 'uninitialized\n' > "$rootfs/etc/htool/uninitialized"
  chmod 0600 "$rootfs/etc/htool/uninitialized"
fi
if [[ "$storage_profile" == userdata ]]; then
  identity=/userdata/.houzzkit-identity
  install -d -m 0700 "$rootfs/var/lib/bluetooth"
  install -D -m 0644 "$project/systemd/bluetooth.service.d/50-houzzkit-userdata.conf" \
    "$rootfs/usr/lib/systemd/system/bluetooth.service.d/50-houzzkit-userdata.conf"
  for path in /srv /opt/1panel; do
    destination=/userdata/houzzkit/${path##*/}
    if [[ -L "$rootfs$path" ]]; then
      [[ "$(readlink "$rootfs$path")" == "$destination" ]] || exit 1
    else
      if [[ -e "$rootfs$path" ]]; then
        rmdir -- "$rootfs$path"
      fi
      ln -s -- "$destination" "$rootfs$path"
    fi
  done
  for service in htool-account htoold htool-maintenance ssh 1panel 1panel-core 1panel-agent; do
    install -d -m 0755 "$rootfs/etc/systemd/system/$service.service.d"
    cat > "$rootfs/etc/systemd/system/$service.service.d/50-userdata-identity.conf" <<'EOF'
[Unit]
Requires=htool-userdata-identity.service
After=htool-userdata-identity.service
EOF
  done
  for service in 1panel 1panel-core 1panel-agent; do
    cat >> "$rootfs/etc/systemd/system/$service.service.d/50-userdata-identity.conf" <<'EOF'
[Service]
ExecStartPre=/usr/local/bin/htoold check-panel-userdata
EOF
  done
  cat >> "$rootfs/etc/systemd/system/htool-account.service.d/50-userdata-identity.conf" <<EOF
[Service]
Environment=HTOOL_ACCOUNT_IDENTITY=$identity/accounts/setup.json
ReadWritePaths=$identity/accounts
EOF
  cat >> "$rootfs/etc/systemd/system/htoold.service.d/50-userdata-identity.conf" <<EOF
[Service]
Environment=HTOOL_WEB_IDENTITY=$identity/web
ReadWritePaths=$identity/web
EOF
  install -d -m 0755 "$rootfs/etc/systemd/system/htool-hardware.service.d"
  cat > "$rootfs/etc/systemd/system/htool-hardware.service.d/50-userdata-identity.conf" <<'EOF'
[Unit]
After=htool-userdata-identity.service

[Service]
ReadWritePaths=-/userdata/.houzzkit-logs/hardware
EOF
  cat >> "$rootfs/etc/systemd/system/ssh.service.d/50-userdata-identity.conf" <<EOF
[Service]
ExecStartPre=
ExecStartPre=/usr/bin/ssh-keygen -A -f $identity/ssh
ExecStartPre=/usr/sbin/sshd -t
EOF
  install -d -m 0755 "$rootfs/etc/ssh/sshd_config.d"
  for type in rsa ecdsa ed25519; do
    printf 'HostKey %s/ssh/etc/ssh/ssh_host_%s_key\n' "$identity" "$type"
  done > "$rootfs/etc/ssh/sshd_config.d/00-houzzkit-host-keys.conf"
  systemctl --root="$rootfs" enable htool-userdata-identity.service
fi
install -D -m 0644 "$project/systemd/htool-tailscaled.timer" "$rootfs/usr/lib/systemd/system/htool-tailscaled.timer"
install -D -m 0644 "$project/systemd/htool-tailscaled.json" "$rootfs/usr/lib/htool/tailscaled.json"
systemctl --root="$rootfs" enable htool-tailscale.socket htool-tailscaled.timer
systemctl --root="$rootfs" enable htool-ssd.timer htool-ssd-watch.timer bluetooth.service avahi-daemon.service htool-account.socket htool-web.socket htool-redirect.socket htool-hardware.socket htool-maintenance.socket htool-maintenance.service htool-mcp.socket htool-firmware-check.socket htool-factory-reset.service htool-restore-recovery.service htoold.service htool-hardware.service houzzkit-ethernet-tuning.service htool-wifi-failover.service

# Keep the startup diagnostics in the journal and on the physical console.
install -d -m 0755 "$rootfs/etc/systemd/system.conf.d"
printf '[Manager]\nShowStatus=yes\n' > "$rootfs/etc/systemd/system.conf.d/60-houzzkit-console.conf"
for service in htool-userdata-identity htool-hardware htool-factory-reset htool-ota-confirm htool-ota-trial-deadline htoold bluetooth systemd-networkd ssh; do
  install -d -m 0755 "$rootfs/etc/systemd/system/$service.service.d"
  printf '[Service]\nStandardOutput=journal+console\nStandardError=journal+console\n' > \
    "$rootfs/etc/systemd/system/$service.service.d/60-houzzkit-console.conf"
done

if [[ -n "$ota_binary" ]]; then
  install -D -m 0755 "$ota_binary" "$rootfs/usr/local/bin/htool-ota"
  for timer in htool-ota-confirm.timer htool-ota-trial-deadline.timer; do
    install -D -m 0644 "$project/systemd/$timer" "$rootfs/usr/lib/systemd/system/$timer"
  done
  install -D -m 0644 "$project/systemd/htool-ota-prune.timer" \
    "$rootfs/usr/lib/systemd/system/htool-ota-prune.timer"
  systemctl --root="$rootfs" enable htool-ota-prune.timer
fi
