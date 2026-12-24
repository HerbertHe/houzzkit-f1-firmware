#!/usr/bin/env bash
set -euo pipefail

profile=$(dirname "$(realpath "$0")")
rootfs=$1
firmware=$2
root_partuuid=$3
source "$profile/version.env"

# These Armbian switches take host/path only. Probe the same HTTP URLs that
# the pinned framework will use and let APT verify their signatures in chroot.
probe_noble_mirror() {
  local mirror=$1 suite index
  shift
  for suite in "$@"; do
    if ! index=$(curl --fail --location --silent --show-error --connect-timeout 4 --max-time 12 \
      "http://$mirror/dists/$suite/InRelease"); then
      return 1
    fi
    if [[ "$index" != '-----BEGIN PGP SIGNED MESSAGE-----'* ]]; then
      printf 'Unexpected APT index from %s (suite %s)\n' "$mirror" "$suite" >&2
      return 1
    fi
  done
}

ubuntu_mirror=
for mirror in ports.ubuntu.com/ubuntu-ports mirrors.tuna.tsinghua.edu.cn/ubuntu-ports; do
  if probe_noble_mirror "$mirror" noble noble-updates noble-security noble-backports; then
    ubuntu_mirror=$mirror
    break
  fi
done
[[ -n "$ubuntu_mirror" ]] || { echo '::error::No Ubuntu Ports mirror serves all Noble indexes' >&2; exit 1; }

armbian_mirror=
for mirror in mirrors.tuna.tsinghua.edu.cn/armbian mirrors.bfsu.edu.cn/armbian armbian.hosthatch.com/apt; do
  if probe_noble_mirror "$mirror" noble; then
    armbian_mirror=$mirror
    break
  fi
done
[[ -n "$armbian_mirror" ]] || { echo '::error::No direct Armbian mirror serves the Noble index' >&2; exit 1; }
printf 'Armbian rootfs build mirrors: Ubuntu Ports=%s Armbian=%s\n' "$ubuntu_mirror" "$armbian_mirror"

framework=$(mktemp -d "$RUNNER_TEMP/armbian-build.XXXXXXXX")
trap 'sudo rm -rf -- "$framework"' EXIT
git -C "$framework" init -q
git -C "$framework" remote add origin https://github.com/armbian/build.git
git -C "$framework" fetch --quiet --depth=1 origin "$ARMBIAN_REVISION"
git -C "$framework" checkout --quiet --detach FETCH_HEAD
[[ "$(git -C "$framework" rev-parse HEAD)" == "$ARMBIAN_REVISION" ]]
mkdir -p "$framework/userpatches"
cp "$profile/config-houzzkit.conf" "$framework/userpatches/"
# Stage the checksum-pinned Debian upstream release before Docker is launched.
# Armbian bind-mounts userpatches, so the container needs no GitLab access.
mmdebstrap_archive="$framework/mmdebstrap.tar.gz"
mmdebstrap_ready=no
for mirror in https://deb.debian.org/debian https://ftp.debian.org/debian; do
  if curl --fail --location --silent --show-error --retry 2 --connect-timeout 10 --max-time 90 \
    "$mirror/pool/main/m/mmdebstrap/mmdebstrap_${MMDEBSTRAP_VERSION}.orig.tar.gz" -o "$mmdebstrap_archive" &&
    printf '%s  %s\n' "$MMDEBSTRAP_SHA256" "$mmdebstrap_archive" | sha256sum -c -; then
    mmdebstrap_ready=yes
    break
  fi
done
[[ "$mmdebstrap_ready" == yes ]] || { echo '::error::Unable to download verified mmdebstrap source release' >&2; exit 1; }
mkdir -p "$framework/userpatches/mmdebstrap"
tar -xzf "$mmdebstrap_archive" -C "$framework/userpatches/mmdebstrap" --strip-components=1 \
  mmdebstrap/mmdebstrap mmdebstrap/CHANGELOG.md
chmod 0755 "$framework/userpatches/mmdebstrap/mmdebstrap"
rm -f "$mmdebstrap_archive"
git -C "$framework" apply --check "$profile/mmdebstrap-pinned-source.patch"
git -C "$framework" apply "$profile/mmdebstrap-pinned-source.patch"
(
  cd "$framework"
  ./compile.sh rootfs houzzkit ARCH=arm64 RELEASE=noble BUILD_MINIMAL=yes BUILD_DESKTOP=no \
    PREFER_DOCKER=yes ROOTFS_COMPRESSION_RATIO=5 \
    CUSTOM_UBUNTU_MIRROR_PORTS="$ubuntu_mirror" LOCAL_MIRROR="$armbian_mirror"
)

shopt -s nullglob
archives=("$framework"/cache/rootfs/rootfs-arm64-noble-*.tar.zst)
if (( ${#archives[@]} != 1 )); then
  echo "Expected one Armbian arm64 Noble rootfs archive, found ${#archives[@]}" >&2
  exit 1
fi
zstd -t "${archives[0]}"
sudo mkdir -p "$rootfs"
sudo tar --zstd --numeric-owner --xattrs --xattrs-include='*' --acls -xpf "${archives[0]}" -C "$rootfs"
sudo bash "$profile/configure-rootfs.sh" "$rootfs" "$firmware" "$ARMBIAN_VERSION" "$root_partuuid"
