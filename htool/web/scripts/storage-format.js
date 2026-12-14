"use strict";

function storageFormatButton(id, action, device, kind, disabled = false, filesystems, currentFilesystem) {
  const button = document.createElement("button");
  button.type = "button";
  button.className = "action-button storage-action";
  button.disabled = disabled;
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.classList.add("action-icon");
  svg.setAttribute("aria-hidden", "true");
  const icon = document.createElementNS(svg.namespaceURI, "use");
  icon.setAttribute("href", "/icons.svg#hard-drive");
  svg.append(icon);
  button.append(svg, action === "rebuild" ? "清空并重建整盘" : "格式化分区");
  button.addEventListener("click", () => openStorageFormat({id, action, device, kind, filesystems, currentFilesystem}));
  return button;
}

const openStorageFormat = (() => {
  const byID = (id) => document.getElementById(id);
  const dialog = byID("storage-format-dialog");
  const filesystem = byID("storage-format-filesystem");
  const table = byID("storage-format-table");
  const label = byID("storage-format-label");
  const preview = byID("storage-format-preview");
  const confirm = byID("storage-format-confirm");
  const backup = byID("storage-format-backup");
  const phrase = byID("storage-format-phrase");
  const details = byID("storage-format-details");
  const status = byID("storage-format-status");
  const url = "/api/v1/storage/format";
  let target;
  let plan;
  let busy = false;

  function updateConfirm() {
    confirm.disabled = busy || !plan || !backup.checked ||
      (target?.action === "rebuild" && phrase.value !== "清空整盘");
  }

  function clearPreview() {
    plan = null;
    details.replaceChildren();
    backup.checked = false;
    phrase.value = "";
    byID("storage-format-confirmation").hidden = true;
    updateConfirm();
  }

  function requestOptions() {
    return {
      id: target.id, action: target.action, filesystem: filesystem.value,
      table: target.action === "rebuild" ? table.value : "",
      label: label.value.trim().toUpperCase(),
    };
  }

  async function request(path, options) {
    const response = await fetch(path, options);
    if (response.status === 401) {
      location.replace("/login");
      throw new Error("请重新登录。");
    }
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.error || "磁盘操作失败，请查看维护任务。");
    return data;
  }

  function setBusy(value) {
    busy = value;
    for (const control of [filesystem, table, label, preview]) control.disabled = value;
    updateConfirm();
  }

  preview.addEventListener("click", async () => {
    clearPreview();
    setBusy(true);
    status.textContent = "正在核对设备和占用…";
    try {
      const options = requestOptions();
      const result = await request(url + "?" + new URLSearchParams(options));
      if (!dialog.open) return;
      const lines = [
        ["/dev/" + result.device, result.model, formatByteSize(result.size)].filter(Boolean).join(" · "),
        [result.table === "dos" ? "MBR" : result.table?.toUpperCase(),
          {vfat: "FAT32", exfat: "exFAT", ext4: "ext4"}[result.filesystem], result.label].filter(Boolean).join(" · "),
        "将清除：" + result.affected.join("、"),
      ];
      if (result.unmount?.length) lines.push("将先卸载：" + result.unmount.map((name) => "/dev/" + name).join("、"));
      for (const line of lines) {
        const entry = document.createElement("li");
        entry.textContent = line;
        details.append(entry);
      }
      plan = {options, token: result.token};
      byID("storage-format-confirmation").hidden = false;
      status.textContent = "请核对影响范围。格式化后需要从备份恢复原数据。";
    } catch (error) {
      status.textContent = error.message;
    } finally {
      setBusy(false);
    }
  });

  confirm.addEventListener("click", async () => {
    if (confirm.disabled || byID("maintenance-auth").open) return;
    const selection = plan;
    const confirmation = phrase.value;
    const password = await authorizeMaintenance("确认在 /dev/" + target.device + " 执行上述磁盘操作。");
    if (!password || !dialog.open || selection !== plan || confirm.disabled) return;
    setBusy(true);
    try {
      await request(url + "/operate", {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(password)},
        body: JSON.stringify({...selection.options, token: selection.token, phrase: confirmation, backupConfirmed: true}),
      });
      byID("message").textContent = "格式化已开始，可在此页查看维护任务。";
      dialog.close();
    } catch (error) {
      clearPreview();
      status.textContent = error.message;
    } finally {
      setBusy(false);
    }
  });

  for (const control of [filesystem, table, label]) {
    control.addEventListener("input", () => {
      clearPreview();
      status.textContent = "";
    });
  }
  backup.addEventListener("change", updateConfirm);
  phrase.addEventListener("input", updateConfirm);
  byID("storage-format-close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("cancel", (event) => { if (busy) event.preventDefault(); });

  if (location.pathname === "/storage/ssd") {
    subscribeWorkspace("tasks", (jobs) => {
      const list = byID("ssd-format-jobs");
      const tasks = jobs.filter((job) => job.kind === "storage-format").slice(0, 5);
      list.hidden = tasks.length === 0;
      list.replaceChildren(...tasks.map((job) => {
        const entry = document.createElement("li");
        entry.textContent = ({running:"进行中", complete:"完成", failed:"失败", interrupted:"中断"}[job.state] || job.state) + " · " + job.detail;
        return entry;
      }));
    });
  }

  return (selection) => {
    if (busy || dialog.open || byID("maintenance-auth").open) return;
    target = selection;
    const ssd = target.kind === "ssd";
    const allowed = target.filesystems || (ssd ? ["ext4"] : ["exfat", "vfat", "ext4"]);
    for (const option of filesystem.options) {
      option.disabled = !allowed.includes(option.value);
      option.hidden = option.disabled;
    }
    filesystem.value = allowed.includes(target.currentFilesystem) ? target.currentFilesystem : allowed[0];
    table.options[1].hidden = ssd;
    table.value = "gpt";
    label.value = "";
    byID("storage-format-title").textContent = (target.action === "rebuild" ? "清空并重建整盘" : "格式化分区") + " · /dev/" + target.device;
    byID("storage-format-table-row").hidden = target.action !== "rebuild";
    byID("storage-format-phrase-row").hidden = target.action !== "rebuild";
    status.textContent = "";
    clearPreview();
    dialog.showModal();
  };
})();
