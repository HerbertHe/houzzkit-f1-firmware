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
      if (!wholeDisk && mountsKnown && volume.format_id && !volume.mounts?.length) {
        const details = list.lastElementChild.querySelector("dd");
        details.append(storageFormatButton(volume.format_id, "partition", volume.name, "ssd"));
      }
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
    if (mountsKnown && volume.format_id && !volume.mounts?.length && !volume.children?.some((part) => part.mounts?.length)) {
      const actions = element("footer", "", "storage-footer");
      actions.append(storageFormatButton(volume.format_id, "rebuild", volume.name, "ssd"));
      card.append(actions);
    }
    return card;
  }

  const setupActions = {
    initialize: ["初始化", "hard-drive"],
    resume: ["继续初始化", "refresh-cw"],
    reuse: ["复用并挂载", "plug"],
    retry: ["重试挂载", "refresh-cw"],
    forget: ["清除绑定", "x"],
    detach: ["卸载并清除绑定", "unplug"],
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
    if (["unmounted", "missing", "pending"].includes(setup.status) || setup.status === "mounted" && setup.can_forget) {
      const footer = element("footer", "", "storage-footer");
      if (setup.status === "mounted") {
        footer.append(setupButton("detach"));
      } else {
        if (setup.status !== "pending") footer.append(setupButton("retry"));
        if (setup.can_forget) footer.append(setupButton("forget"));
      }
      if (footer.childElementCount) controls.append(footer);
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
      detach: "卸载 SSD 并清除本机绑定，保留 SSD 文件。请先停止访问该盘的程序。",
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
      feedback.textContent = action === "detach" ? "SSD 已卸载，绑定已清除。" :
        action === "forget" ? "已清除 SSD 绑定。" : "SSD 已挂载到 /mnt/ssd。";
    } catch (error) {
      feedback.textContent = error.message || "暂时无法确认结果，请查看 SSD 状态。";
    } finally {
      busy = false;
      renderSetup(lastSetup);
    }
  }

  const migrationStatus = document.getElementById("ssd-migration-status");
  const migrationPlan = document.getElementById("ssd-migration-plan");
  const migrationFeedback = document.getElementById("ssd-migration-feedback");
  const getPlan = document.getElementById("ssd-migration-preview");
  const returnPlan = document.getElementById("ssd-migration-return");
  const cleanupPlan = document.getElementById("ssd-migration-cleanup");
  const startMigration = document.getElementById("ssd-migration-start");
  const confirmLabel = document.getElementById("ssd-migration-confirm-label");
  const retryMigration = document.getElementById("ssd-migration-retry");
  const migrationURL = "/api/v1/storage/ssd/migration";
  let preview;
  let lastMigration;
  let migrationBusy = false;

  function updateMigration(state) {
    if (!state) return;
    lastMigration = state;
    const messages = {
      "": state.ready ? "将 Docker 和 containerd 数据从 eMMC 迁到已挂载的 SSD。" : "请先挂载 SSD。",
      copying: "迁移进行中，容器服务暂时停止。",
      returning: "正在将最新容器数据迁回 eMMC。",
      returned: state.resume ? "数据已迁回 eMMC，仍有容器等待恢复。" : "容器正在使用 eMMC。",
      interrupted: state.resume ? "迁移中断。原 eMMC 为活动存储，正在恢复容器。" : "迁移中断，容器使用原 eMMC。可以重新预览并迁移。",
      active: state.ready
        ? (state.resume ? "SSD 已挂载，仍有容器等待恢复。" : "容器数据已切换到 SSD。")
        : "SSD 未就绪，依赖它的容器服务处于暂停状态。",
      error: "无法核对迁移状态。",
    };
    migrationStatus.textContent = [messages[state.state], state.detail, state.storage].filter(Boolean).join(" ");
    const canMove = state.ready && !state.resume && ["", "interrupted", "returned"].includes(state.state);
    const canReturn = state.ready && state.state === "active";
    const available = {start: canMove, return: canReturn, cleanup: canReturn && !state.resume && !state.old_copy_cleared};
    if (!available[preview?.action]) {
      migrationPlan.hidden = true;
      preview = null;
    }
    getPlan.hidden = !available.start;
    returnPlan.hidden = !available.return;
    cleanupPlan.hidden = !available.cleanup;
    startMigration.hidden = !preview;
    confirmLabel.textContent = {start: "确认并迁移", return: "确认迁回", cleanup: "删除 eMMC 旧副本"}[preview?.action] || "";
    retryMigration.hidden = !(state.state === "active" || ["interrupted", "returned"].includes(state.state) && state.resume);
    for (const button of [getPlan, returnPlan, cleanupPlan, startMigration, retryMigration]) button.disabled = migrationBusy;
  }

  async function migrationRequest(action, execute = false, password = "") {
    migrationBusy = true;
    updateMigration(lastMigration);
    migrationFeedback.hidden = false;
    migrationFeedback.textContent = "正在检查…";
    try {
      const query = execute ? "/operate" : "?action=" + encodeURIComponent(action);
      const response = await fetch(migrationURL + query, {
        method: execute ? "POST" : "GET",
        ...(execute && {headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(password)},
          body: JSON.stringify({action, token: preview?.token ?? ""})}),
      });
      if (response.status === 401) {
        location.replace("/login");
        return;
      }
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || "SSD 迁移操作未完成。");
      if (execute) {
        preview = null;
        migrationPlan.hidden = true;
        migrationFeedback.textContent = action === "retry" ? "已请求恢复容器服务。" : "任务已开始，可在此页查看进度。";
      } else {
        preview = {...result, action};
        migrationPlan.replaceChildren();
        if (action === "cleanup") {
          row(migrationPlan, "预计释放", formatByteSize(result.bytes));
          row(migrationPlan, "清理范围", "eMMC 上的 Docker 和 containerd 旧副本");
          migrationFeedback.textContent = "正在运行的容器继续使用 SSD，旧副本删除后无法取回。";
        } else {
          row(migrationPlan, "预计复制", formatByteSize(result.bytes));
          row(migrationPlan, action === "return" ? "eMMC 实际可用空间" : "目标可用空间（含可复用副本）", formatByteSize(result.available));
          row(migrationPlan, "将暂停的容器", String(result.running.length));
          row(migrationPlan, "将复制的命名卷", result.volumes.join("、") || "无");
          row(migrationPlan, "宿主机绑定目录（路径保持）", result.binds.join("、") || "无");
          migrationFeedback.textContent = action === "return"
            ? "使用 SSD 上的最新数据覆写 eMMC 旧副本。切换后保留 SSD 副本。"
            : "复制和核验期间容器暂停，原 eMMC 副本会保留。";
        }
        migrationPlan.hidden = false;
      }
    } catch (error) {
      preview = null;
      migrationPlan.hidden = true;
      migrationFeedback.textContent = error.message || "无法读取迁移状态。";
    } finally {
      migrationBusy = false;
      updateMigration(lastMigration);
    }
  }

  getPlan.addEventListener("click", () => migrationRequest("start"));
  returnPlan.addEventListener("click", () => migrationRequest("return"));
  cleanupPlan.addEventListener("click", () => migrationRequest("cleanup"));
  startMigration.addEventListener("click", async () => {
    if (!preview || document.getElementById("maintenance-auth").open) return;
    const selected = preview;
    const messages = {
      start: "请确认已备份数据库、卷和配置。迁移期间会暂停容器，原 eMMC 数据将保留。",
      return: "请确认已备份应用数据。迁回会暂停容器，用 SSD 上的最新数据覆盖 eMMC 旧副本。",
      cleanup: "永久删除 eMMC 上的 Docker 和 containerd 旧副本。SSD 数据与运行中的容器会保留。",
    };
    const password = await authorizeMaintenance(messages[selected.action]);
    if (password && preview === selected) await migrationRequest(selected.action, true, password);
  });
  retryMigration.addEventListener("click", async () => {
    if (document.getElementById("maintenance-auth").open) return;
    const password = await authorizeMaintenance("重新核对当前的数据盘和容器存储，再启动相关服务。");
    if (password) await migrationRequest("retry", true, password);
  });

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

    if (snapshot.migration && JSON.stringify(lastMigration) !== JSON.stringify(snapshot.migration)) {
      updateMigration(snapshot.migration);
    }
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
      updateMigration({state: "error"});
    }
  });
})();
