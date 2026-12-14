"use strict";

if (location.pathname === "/storage") {
  const list = document.getElementById("removable-disks");
  const status = document.getElementById("removable-status");
  const endpoint = "/api/v1/storage/removable/operate";
  let latest = [];
  let busy = false;
  let notice = "";

  function fill(tag, text, className) {
    const node = document.createElement(tag);
    if (text) node.textContent = text;
    if (className) node.className = className;
    return node;
  }

  function icon(name) {
    const namespace = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(namespace, "svg");
    svg.classList.add("action-icon");
    svg.setAttribute("aria-hidden", "true");
    const use = document.createElementNS(namespace, "use");
    use.setAttribute("href", "/icons.svg#" + name);
    svg.append(use);
    return svg;
  }

  function render() {
    const groups = document.createDocumentFragment();
    for (const disk of latest) {
      const group = fill("section", "", "removable-disk");
      const heading = fill("div", "", "card-heading removable-heading");
      const title = fill("h3");
      title.append(icon(disk.kind === "sd" ? "tf-card" : "usb"), disk.kind === "sd" ? "TF 卡" : "U 盘");
      heading.append(title, fill("strong", formatByteSize(disk.size)));
      group.append(heading, fill("p", [disk.name, disk.model].filter(Boolean).join(" · "), "note removable-device"));
      const bar = fill("div", "", "emmc-bar");
      bar.setAttribute("aria-hidden", "true");
      const legend = fill("dl", "", "emmc-legend removable-legend");
      legend.setAttribute("aria-label", "分区容量占比");
      const parts = disk.volumes.filter((volume) => volume.size > 0)
        .map((volume) => ({name: volume.label || volume.name, bytes: volume.size}));
      const unallocated = disk.size - parts.reduce((sum, part) => sum + part.bytes, 0);
      if (unallocated > 0) parts.push({name: "预留及未分配", bytes: unallocated});
      renderStorageCapacity(bar, legend, disk.size, parts);
      if (parts.length) group.append(bar, legend);
      const volumes = fill("dl", "", "hardware-rows");
      for (const volume of disk.volumes) {
        const row = fill("div");
        const name = fill("dt", "", "removable-volume");
        const volumeName = volume.label || volume.name;
        const mounted = volume.mounts.length > 0;
        name.append(fill("strong", volumeName),
          fill("span", [volume.label && volume.name, volume.filesystem || "未识别格式",
            volume.read_only && "写保护"].filter(Boolean).join(" · "), "removable-meta"));
        if (mounted) name.append(fill("code", volume.mounts.join(" · "), "removable-meta"));
        const controls = fill("dd", "", "removable-actions");
        if (mounted) {
          const state = fill("span", volume.can_unmount ? "已挂载" : "系统已挂载", "container-state");
          state.dataset.state = "running";
          controls.append(state);
        } else if (!volume.can_mount) {
          controls.append(fill("span", "不可挂载", "note"));
        }
        if (volume.can_mount) {
          const action = fill("button", "", "action-button storage-action");
          action.type = "button";
          action.disabled = busy;
          action.title = "挂载";
          action.setAttribute("aria-label", "挂载 " + volumeName);
          action.append(icon("plug"), "挂载");
          action.addEventListener("click", () => operate(volume, false));
          controls.append(action);
        }
        if (volume.format_id) {
          controls.append(storageFormatButton(volume.format_id, "partition", volume.name, disk.kind, busy || disk.in_use, volume.format_filesystems, volume.filesystem));
        }
        row.append(name, controls);
        volumes.append(row);
      }
      if (disk.volumes.length) group.append(volumes);
      else group.append(fill("p", "没有可用分区", "note"));
      const mounted = disk.volumes.some((volume) => volume.mounts.length);
      const actions = fill("footer", "", "removable-footer");
      if (mounted || disk.in_use) {
        const detach = fill("button", "", "action-button storage-action");
        detach.type = "button";
        detach.disabled = busy || !disk.can_unmount;
        detach.setAttribute("aria-label", "卸载整盘 " + disk.name);
        detach.append(icon("unplug"), "卸载整盘");
        detach.addEventListener("click", () => operate(disk, true));
        actions.append(fill("p", disk.can_unmount ? "卸载后即可拔出" : "设备仍被系统或程序使用", "note"), detach);
      }
      if (disk.format_id) actions.append(storageFormatButton(disk.format_id, "rebuild", disk.name, disk.kind, busy || disk.in_use));
      if (actions.childElementCount) group.append(actions);
      groups.append(group);
    }
    list.replaceChildren(groups);
    status.textContent = notice || (latest.length ? "" : "未检测到 TF 卡或 U 盘。");
  }

  async function operate(device, unmount) {
    if (busy || document.getElementById("maintenance-auth").open) return;
    const description = unmount ? "将卸载此设备上全部已挂载的分区。请先停止访问该设备的程序。" : "挂载所选的可移动存储分区。";
    const secret = await authorizeMaintenance(description);
    if (!secret) return;
    busy = true;
    notice = unmount ? "正在卸载…" : "正在挂载…";
    render();
    try {
      const response = await fetch(endpoint, {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(secret)},
        body: JSON.stringify({id: device.id, action: unmount ? "unmount-disk" : "mount"}),
      });
      if (response.status === 401) window.location.replace("/login");
      const result = await response.json();
      if (!response.ok || !result.ok) throw new Error(result.error || "存储操作失败。");
      notice = unmount ? "整盘已卸载，可以安全拔出。" : "分区已挂载。";
    } catch (error) {
      notice = error.message;
    } finally {
      busy = false;
      render();
    }
  }

  subscribeWorkspace("removable", (disks) => {
    latest = disks;
    render();
  }, (error) => {
    if (error) status.textContent = error;
  });
}
