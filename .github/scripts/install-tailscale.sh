#!/usr/bin/env bash
set -euo pipefail

rootfs=$(realpath "${1:?offline rootfs is required}")
[[ "$rootfs" != / && -d "$rootfs/usr/bin" ]] || exit 1
version=1.106.6
archive_sha=76acc25127c51ea02241030e996e986144d8b9e1097140bba84bd37853ed0c28
package="tailscale_${version}_arm64"
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT

curl --fail --silent --show-error --retry 3 --connect-timeout 15 --max-time 180   "https://pkgs.tailscale.com/stable/$package.tgz" -o "$stage/package.tgz"
read -r actual_sha _ < <(sha256sum "$stage/package.tgz")
[[ "$actual_sha" == "$archive_sha" ]] || { echo "Tailscale archive checksum mismatch" >&2; exit 1; }
install -d -m 0755 "$rootfs/usr/share/doc/tailscale"
for binary in tailscale tailscaled; do
  tar -xOzf "$stage/package.tgz" "$package/$binary" > "$stage/$binary"
  install -m 0755 "$stage/$binary" "$rootfs/usr/bin/$binary"
done
install -m 0644 "$(dirname "$0")/../../htool/TAILSCALE-LICENSE" "$rootfs/usr/share/doc/tailscale/copyright"
printf 'Tailscale %s (Linux ARM64)\nhttps://github.com/tailscale/tailscale/tree/v%s\nSHA-256 %s\n'   "$version" "$version" "$archive_sha" > "$rootfs/usr/share/doc/tailscale/upstream"
