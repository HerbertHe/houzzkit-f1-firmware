"use strict";

(() => {
  if (location.pathname !== "/storage/ssd") return;

  const status = document.getElementById("ssd-status");
  const disks = document.getElementById("ssd-disks");
  const runtime = document.getElementById("ssd-runtime");
  const setupStatus = document.getElementById("ssd-setup-status");
  const controls = document.getElementById("ssd-setup-controls");
  const feedback = document.getElementById("ssd-setup-feedback");
  let lastSetup;
  let busy = false;
  let lastDisks;
  let lastRuntime;

  function element(tag, text, className) {
    const node = document.createElement(tag);
    if (text) node.textContent = text;
    if (className) node.className = className;
    return node;
  }

  function row(list, label, value) {
    const container = element("div");
    container.append(element("dt", label), element("dd", value));
    list.append(container);
  }

  function volumeRows(list, volume, wholeDisk, mountsKnown) {
    const kind = wholeDisk ? "整盘文件系统" : volume.type === "part" ? "分区" : "逻辑设备";
    const heading = [kind, "/dev/" + volume.name, volume.label].filter(Boolean).join(" · ");
    if (!wholeDisk || volume.filesystem || volume.mounts?.length) {
      row(list, heading, [formatByteSize(volume.size), volume.filesystem || "文件系统未识别"].join(" · "));
      for (const mount of volume.mounts ?? []) {
        const available = mount.available === null ? "可用空间未知" : "可用 " + formatByteSize(mount.available);
        row(list, mount.target, available);
      }
      if (mountsKnown && !volume.mounts?.length) row(list, "挂载状态", "未挂载");
    }
    for (const child of volume.children ?? []) volumeRows(list, child, false, mountsKnown);
  }

  function appendCapacity(card, volume) {
    if (!(volume.size > 0)) return;

    // Count physical partitions only. Mapped volumes share the same space.
    const parts = (volume.children ?? []).filter((child) => child.type === "part" && child.size > 0)
      .map((child) => ({name: child.label || child.name, bytes: child.size}));
    if (parts.length === 0 && (volume.filesystem || volume.mounts?.length)) {
      parts.push({name: volume.label || "整盘文件系统", bytes: volume.size});
    }
    const remainder = volume.size - parts.reduce((sum, part) => sum + part.bytes, 0);
    if (remainder < 0) return;
    if (remainder > 0) parts.push({name: "预留及未分配", bytes: remainder});

    const bar = element("div", "", "emmc-bar");
    bar.setAttribute("aria-hidden", "true");
    const legend = element("dl", "", "emmc-legend");
    legend.setAttribute("aria-label", "SSD 容量分布");
    renderStorageCapacity(bar, legend, volume.size, parts);
    if (remainder > 0) {
      bar.lastElementChild.classList.add("ssd-unallocated");
      legend.lastElementChild.classList.add("ssd-unallocated");
    }
    card.append(bar, legend);
  }

  function renderDisk(disk, mountsKnown) {
    const volume = disk.volume;
    const card = element("section", "", "removable-disk");
    const heading = element("div", "", "emmc-usage-heading");
    heading.append(element("h3", disk.model || "NVMe SSD"), element("strong", formatByteSize(volume.size)));
    const identity = ["/dev/" + volume.name, disk.partition_table?.toUpperCase(), disk.serial].filter(Boolean).join(" · ");
    const list = element("dl", "", "hardware-rows");
    volumeRows(list, volume, true, mountsKnown);
    card.append(heading, element("p", identity, "note ssd-identity"));
    appendCapacity(card, volume);
    if (list.childElementCount) card.append(list);
    else card.append(element("p", disk.partition_table ? "已识别分区表，暂无分区。" : "未检测到分区或可识别的文件系统。", "note"));
    return card;
  }

  const setupActions = {
    initialize: ["初始化", "hard-drive"],
    resume: ["继续初始化", "refresh-cw"],
    reuse: ["复用并挂载", "plug"],
    retry: ["重试挂载", "refresh-cw"],
    forget: ["清除绑定", "x"],
  };

  function setupButton(action, item) {
    const [label, iconName] = setupActions[action];
    const button = element("button", "", "action-button storage-action");
    button.type = "button";
    button.disabled = busy || Boolean(lastSetup?.working);
    button.setAttribute("aria-label", item ? label + " " + item.device : label);
    const namespace = "http://www.w3.org/2000/svg";
    const icon = document.createElementNS(namespace, "svg");
    const use = document.createElementNS(namespace, "use");
    icon.classList.add("action-icon");
    icon.setAttribute("aria-hidden", "true");
    use.setAttribute("href", "/icons.svg#" + iconName);
    icon.append(use);
    button.append(icon, label);
    button.addEventListener("click", () => operate(action, item));
    return button;
  }

  function renderSetup(setup) {
    lastSetup = setup;
    const notes = {
      unavailable: "暂时无法核对挂载或绑定记录。",
      occupied: "/mnt/ssd 已有挂载。请先检查当前挂载。",
      available: "选择空盘初始化，或复用现有 ext4 分区。",
      mounted: "数据盘已挂载到 /mnt/ssd。",
      unmounted: "SSD 已连接，尚未挂载到 /mnt/ssd。",
      missing: "未找到已绑定的 SSD 分区。请接回原盘后重试。",
      pending: "初始化尚未完成。请连接原 SSD 后继续。",
    };
    setupStatus.textContent = setup.working ? "正在处理 SSD，请稍候…" : setup.status === "available" && !setup.candidates?.length
      ? "当前没有可初始化的空盘或可复用的 ext4 分区。"
      : notes[setup.status];
    controls.replaceChildren();
    const list = element("dl", "", "hardware-rows ssd-setup-list");
    if (setup.uuid) row(list, "文件系统 UUID", setup.uuid);
    for (const item of setup.candidates ?? []) {
      const entry = element("div");
      const name = element("dt", "", "ssd-setup-device");
      name.append(element("strong", item.model || "NVMe SSD"),
        element("span", "/dev/" + item.device + " · " + formatByteSize(item.size), "note"));
      const action = element("dd");
      action.append(setupButton(item.action, item));
      entry.append(name, action);
      list.append(entry);
    }
    if (list.childElementCount) controls.append(list);
    if (["unmounted", "missing", "pending"].includes(setup.status)) {
      const footer = element("footer", "", "storage-footer");
      if (setup.status !== "pending") footer.append(setupButton("retry"));
      footer.append(setupButton("forget"));
      controls.append(footer);
    }
  }

  async function operate(action, item) {
    if (busy || lastSetup?.working || document.getElementById("maintenance-auth").open) return;
    const device = item && [item.model, "/dev/" + item.device, formatByteSize(item.size),
      item.serial && "序列号 " + item.serial, item.uuid && "UUID " + item.uuid].filter(Boolean).join(" · ");
    const description = {
      initialize: "将在 " + device + " 上创建一个 GPT 分区及 ext4 文件系统，再挂载到 /mnt/ssd。请确认盘上没有要保留的数据。",
      resume: "将在 " + device + " 上继续已记录的 ext4 初始化，再挂载到 /mnt/ssd。",
      reuse: "将 " + device + " 挂载到 /mnt/ssd，并保留现有文件。",
      retry: "重新核对已绑定的 SSD 并挂载到 /mnt/ssd。",
      forget: "清除本机保存的 SSD 绑定。盘上的文件不会被删除。",
    }[action];
    const id = item?.id ?? lastSetup.binding_id;
    const password = await authorizeMaintenance(description);
    if (!password) return;
    busy = true;
    renderSetup(lastSetup);
    feedback.hidden = false;
    feedback.textContent = "正在处理…";
    try {
      const response = await fetch("/api/v1/storage/ssd/setup", {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(password)},
        body: JSON.stringify({action, id}),
      });
      if (response.status === 401) {
        location.replace("/login");
        return;
      }
      const result = await response.json();
      if (!response.ok || !result.ok) throw new Error(result.error || "SSD 操作未完成。");
      feedback.textContent = action === "forget" ? "已清除 SSD 绑定。" : "SSD 已挂载到 /mnt/ssd。";
    } catch (error) {
      feedback.textContent = error.message || "暂时无法确认结果，请查看 SSD 状态。";
    } finally {
      busy = false;
      renderSetup(lastSetup);
    }
  }

  subscribeWorkspace("ssd", (snapshot) => {
    const detected = snapshot.disks ?? [];
    const mountsKnown = snapshot.mounts_known;
    const diskState = JSON.stringify([detected, mountsKnown]);
    status.textContent = detected.length === 0 ? "未检测到 NVMe SSD。" :
      mountsKnown ? "" : "暂时无法读取挂载状态。";
    if (diskState !== lastDisks) {
      disks.replaceChildren(...detected.map((disk) => renderDisk(disk, mountsKnown)));
      lastDisks = diskState;
    }

    if (snapshot.setup && JSON.stringify(snapshot.setup) !== JSON.stringify(lastSetup)) renderSetup(snapshot.setup);

    const roots = [snapshot.docker_root, snapshot.containerd_root];
    const runtimeState = JSON.stringify(roots);
    if (runtimeState !== lastRuntime) {
      runtime.replaceChildren();
      row(runtime, "Docker", roots[0] || "暂时无法读取");
      row(runtime, "containerd", roots[1] || "暂时无法读取");
      lastRuntime = runtimeState;
    }
  }, (message) => {
    if (message) {
      status.textContent = message;
      renderSetup({status: "unavailable"});
    }
  });
})();
