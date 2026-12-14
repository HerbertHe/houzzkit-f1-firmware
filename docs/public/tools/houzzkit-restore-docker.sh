#!/usr/bin/env bash
set -Eeuo pipefail
umask 077
src=/var/lib/docker
dst=/userdata/docker
cfg=/etc/docker/daemon.json
if [[ $EUID != 0 ]]; then
    echo "请使用 su - 切换到 root 后运行。" >&2
    exit 1
fi
docker() { command docker -H unix:///var/run/docker.sock "$@"; }
root=$(docker info --format '{{.DockerRootDir}}')
if [[ "$root" != "$src" && "$root" != "$dst" ]]; then
    echo "当前 Docker 目录是 $root，需要单独核对存储布局。" >&2
    exit 1
fi
baseline=/etc/htool/ota-docker-defaults.json
test "$(realpath -e -- "$cfg")" = "$cfg"
test "$(realpath -e -- "$baseline")" = "$baseline"
test "$(realpath -e -- "$root")" = "$root"
exec_start=$(systemctl show docker.service --property=ExecStart --value)
if grep -Eq '(^|[[:space:]])(--data-root|--config-file|-g)([=[:space:]]|$)' <<<"$exec_start"; then
    echo "Docker 的 systemd 命令行覆盖了配置文件或数据目录，需要先核对该配置。" >&2
    exit 1
fi
test "$(findmnt --mountpoint /userdata -n -o FSTYPE)" = ext4
if [[ "$root" == "$src" && ( -e "$dst" || -L "$dst" ) ]]; then
    [[ -d "$dst" && ! -L "$dst" ]]
    if findmnt --mountpoint "$dst" >/dev/null; then
        echo "目标是独立挂载点，迁移已停止。" >&2
        exit 1
    fi
fi
work=$(mktemp -d /userdata/.docker-root-migration.XXXXXXXX)
log="$work/migration.log"
exec > >(tee -a "$log") 2>&1
echo "日志和配置备份目录: $work"
cp -a -- "$cfg" "$work/daemon.before.json"
python3 - "$baseline" "$work/daemon.before.json" "$work/daemon.after.json" "$root" <<'PY'
import json
import sys
from pathlib import Path

baseline, previous, candidate = map(Path, sys.argv[1:4])
root = sys.argv[4]
defaults = json.loads(baseline.read_text())
settings = json.loads(previous.read_text())
if not isinstance(defaults, dict) or not isinstance(settings, dict):
    sys.exit("Docker 配置应为 JSON 对象")
if defaults.get("data-root") != "/userdata/docker" or settings.get("data-root", root) != root:
    sys.exit("Docker 实际路径与配置不一致，需要先核对配置")

replayable = {
    "registry-mirrors", "proxies", "dns", "dns-opts", "dns-search",
    "default-address-pools", "bip", "bip6", "log-opts",
}
settings["data-root"] = defaults["data-root"]
for key, value in settings.items():
    if value is None or (key not in replayable and value != defaults.get(key)):
        sys.exit(f"当前配置有需要人工核对的属性：{key}")
missing = sorted(defaults.keys() - settings.keys())
for key in missing:
    settings[key] = defaults[key]
candidate.write_text(json.dumps(settings, indent=2) + "\n")
print("补齐固件默认项：" + (", ".join(missing) or "无"))
PY
dockerd --validate --config-file "$work/daemon.after.json"
write_config() {
    if ! cmp -s "$work/daemon.before.json" "$cfg"; then
        echo "Docker 配置已被其他进程修改，请重新检查。" >&2
        return 1
    fi
    local tmp_cfg
    tmp_cfg=$(mktemp /etc/docker/.daemon.json.XXXXXXXX)
    if ! install -o root -g root -m 0644 "$work/daemon.after.json" "$tmp_cfg" ||
        ! mv -Tf -- "$tmp_cfg" "$cfg"; then
        rm -f -- "$tmp_cfg"
        return 1
    fi
}
if [[ "$root" == "$dst" ]]; then
    write_config
    echo "Docker 目录已正确，配置已修复，无需为 OTA 预检重启 Docker。日志: $log"
    exit 0
fi
if ! command -v rsync >/dev/null; then
    echo "迁移需要 rsync，请从发行版软件源安装后重试。" >&2
    exit 1
fi
src_bytes=$(du -sxB1 -- "$src" | cut -f1)
free_bytes=$(df -PB1 /userdata | awk 'NR==2 {print $4}')
if (( free_bytes < src_bytes + 67108864 )); then
    echo "空间不足，Docker 仍在原目录运行。" >&2
    exit 1
fi
docker ps -q > "$work/containers.running"
docker ps -aq | sort > "$work/containers.before"
docker volume ls -q | sort > "$work/volumes.before"
panel_units=()
for unit in 1panel-core.service 1panel-agent.service 1panel.service; do
    if systemctl is-active --quiet "$unit"; then
        panel_units+=("$unit")
    fi
done
config_changed=0
previous_moved=0
new_moved=0
stopping=0
switched=0
restore_services() {
    systemctl start docker.socket docker.service || return 1
    local failed=0
    while IFS= read -r id; do
        [[ -z "$id" ]] || docker start "$id" >/dev/null || failed=1
    done < "$work/containers.running"
    if (( ${#panel_units[@]} )); then
        systemctl start "${panel_units[@]}" || failed=1
    fi
    return "$failed"
}
rollback() {
    rc=$?
    trap - EXIT
    if (( rc == 0 || switched )); then
        exit "$rc"
    fi
    set +e
    if (( stopping )); then
        if (( config_changed )); then
            systemctl stop docker.socket docker.service
            cp -a -- "$work/daemon.before.json" "$cfg"
        fi
        if (( new_moved )); then mv -T -- "$dst" "$work/new-docker.failed"; fi
        if (( previous_moved )); then mv -T -- "$work/previous-userdata-docker" "$dst"; fi
        if restore_services; then
            echo "迁移失败，原 Docker 目录和服务已恢复。"
        else
            echo "迁移失败，启动原服务也失败。请查阅 $log。" >&2
        fi
    fi
    exit "$rc"
}
trap rollback EXIT
echo "停止 1Panel 和 Docker 容器。"
stopping=1
if (( ${#panel_units[@]} )); then systemctl stop "${panel_units[@]}"; fi
mapfile -t running < "$work/containers.running"
if (( ${#running[@]} )); then docker stop --time 30 "${running[@]}"; fi
systemctl stop docker.socket docker.service
! systemctl is-active --quiet docker.service
! systemctl is-active --quiet docker.socket
if findmnt -ln -o TARGET | awk -v path="$src/" 'index($0, path) == 1 {found=1} END {exit !found}'; then
    echo "原目录仍有活动的子挂载，迁移已停止。" >&2
    exit 1
fi
mkdir "$work/new-docker"
rsync -aHAXx --numeric-ids -- "$src/" "$work/new-docker/"
diffout=$(rsync -aHAXxnc --numeric-ids --itemize-changes -- "$src/" "$work/new-docker/")
if [[ -n "$diffout" ]]; then
    printf '复制后的校验有差异：\n%s\n' "$diffout" >&2
    exit 1
fi
if [[ -d "$dst" ]]; then
    mv -T -- "$dst" "$work/previous-userdata-docker"
    previous_moved=1
fi
mv -T -- "$work/new-docker" "$dst"
new_moved=1
write_config
config_changed=1
systemctl start docker.socket docker.service
test "$(docker info --format '{{.DockerRootDir}}')" = "$dst"
docker ps -aq | sort > "$work/containers.after"
docker volume ls -q | sort > "$work/volumes.after"
diff -u "$work/containers.before" "$work/containers.after"
diff -u "$work/volumes.before" "$work/volumes.after"
switched=1
restore_services
docker info --format 'DockerRootDir={{.DockerRootDir}}'
docker ps --format '{{.Names}} {{.Status}}'
echo "迁移验证通过；原目录和旧配置均已保留。日志: $log"
