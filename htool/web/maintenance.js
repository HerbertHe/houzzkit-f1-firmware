"use strict";

(() => {
  const byId = (id) => document.getElementById(id);
  const status = byId("message");
  const dialog = byId("maintenance-auth");
  const password = byId("maintenance-password");

  function authorize(description) {
    byId("maintenance-prompt").textContent = description;
    password.value = "";
    dialog.returnValue = "";
    dialog.showModal();
    password.focus();
    return new Promise((resolve) => {
      dialog.addEventListener("close", () => {
        const value = dialog.returnValue === "confirmed" ? password.value : "";
        password.value = "";
        resolve(value);
      }, {once: true});
    });
  }

  byId("maintenance-confirm").addEventListener("click", () => {
    if (password.value) dialog.close("confirmed");
  });
  byId("maintenance-cancel").addEventListener("click", () => dialog.close());
  password.addEventListener("keydown", (event) => {
    if (event.key === "Enter" && password.value) dialog.close("confirmed");
  });

  async function request(url, options = {}) {
    const response = await fetch(url, options);
    if (response.status === 401) {
      window.location.replace("/login");
      throw new Error("请重新登录。");
    }
    const data = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(data.error || "操作失败，请查看设备日志。");
    return data;
  }

  function handle(button, action) {
    byId(button).addEventListener("click", async (event) => {
      const button = event.currentTarget;
      button.disabled = true;
      status.textContent = "";
      try { await action(); }
      catch (error) { status.textContent = error.message; }
      finally { button.disabled = false; }
    });
  }

  function textEntry(list, text) {
    const row = document.createElement("li");
    row.textContent = text;
    list.append(row);
    return row;
  }

  async function download(url, reason) {
    const secret = await authorize(reason);
    if (!secret) return;
    const {download} = await request(url, {method: "POST", headers: {"X-Htool-Password": encodeURIComponent(secret)}});
    const link = document.createElement("a");
    link.href = download;
    link.download = "";
    document.body.append(link);
    link.click();
    link.remove();
    status.textContent = "下载已发起。请在浏览器确认下载结果。";
  }

  const here = window.location.pathname;
  if (here === "/firmware") {
    const candidate = byId("firmware-candidate");
    const feedback = byId("ota-status");
    const detail = byId("ota-detail");
    const root = "/api/v1/firmware/ota";
    let provisioned = false;
    let busy = false;

    function updateButtons() {
      const hasVersion = Boolean(candidate.dataset.otaVersion);
      for (const action of ["preflight", "stage", "discard"]) {
        byId("ota-" + action).disabled = busy || !provisioned || (action !== "discard" && !hasVersion);
      }
    }

    async function operate(action, passwordPrompt, done) {
      const version = candidate.dataset.otaVersion;
      if (busy || !provisioned || (action !== "discard" && !version)) return;
      busy = true;
      updateButtons();
      try {
        const password = passwordPrompt ? await authorize(passwordPrompt) : "";
        if (passwordPrompt && !password) return;
        detail.hidden = true;
        feedback.textContent = action === "stage" ? "正在下载和校验固件，请保持页面打开。中断后可以续传。" : "正在处理…";
        const endpoint = root + "/" + action + (action === "discard" ? "" : "?version=" + encodeURIComponent(version));
        const result = await request(endpoint, {
          method: "POST",
          headers: password ? {"X-Htool-Password": encodeURIComponent(password)} : {},
        });
        feedback.textContent = done;
        detail.textContent = result.detail || "";
        detail.hidden = !detail.textContent;
      } catch (error) {
        feedback.textContent = error.message;
      } finally {
        busy = false;
        updateButtons();
      }
    }

    byId("ota-preflight").addEventListener("click", () =>
      operate("preflight", "", "OTA 空间预检通过。"));
    byId("ota-stage").addEventListener("click", () =>
      operate("stage", "授权下载和暂存所选固件。", "固件已下载并通过校验。在线安装尚未开放。"));
    byId("ota-discard").addEventListener("click", () =>
      operate("discard", "确认清理已经下载的 OTA 固件分卷。", "OTA 暂存已清理。"));
    candidate.addEventListener("firmware-candidate-changed", updateButtons);
    request(root).then((result) => {
      provisioned = result.provisioned;
      feedback.textContent = provisioned ? "发布包含 OTA 包时，可检查空间并下载。" :
        "当前固件尚未配置独立 Recovery OTA，可继续使用 USB 刷机。";
      updateButtons();
    }).catch((error) => { feedback.textContent = error.message; });
  }
  if (here === "/storage") {
    let uploaded = "";
    let restoreConfirmation = "";
    const profile = () => encodeURIComponent(byId("backup-profile").value);
    const sourceStatus = {ready:"可备份", skipped:"跳过", unavailable:"缺失"};

    handle("backup-preview", async () => {
      const manifest = await request("/api/v1/storage/inventory?profile=" + profile());
      const list = byId("backup-items");
      list.replaceChildren();
      for (const item of manifest.items) {
        textEntry(list, item.name + " · " + (sourceStatus[item.status] || item.status) + (item.note ? " · " + item.note : ""));
      }
    });

    handle("backup-download", () => download("/api/v1/storage/export?profile=" + profile(),
      byId("backup-profile").value === "full" ? "完整备份可能暂时停止业务容器。下载完成后请在电脑核验。" : "生成并下载当前配置备份。采集 1Panel 数据库时会短暂停止面板。"));

    async function showPlan(id) {
      const plan = await request("/api/v1/storage/plan?id=" + encodeURIComponent(id));
      const list = byId("restore-items");
      list.replaceChildren();
      const meta = plan.archive.manifest;
      byId("restore-platform").textContent = "来源：" + (meta.distribution || "未知系统") + " · " + (meta.architecture || "未知架构") + " → 目标：" + plan.targetPlatform;
      const actions = {restore:"可还原", conflict:"目标已有数据", skip:"跳过", "recover-files":"取回文件", "create-volume":"创建并还原本地卷"};
      for (const item of plan.options) {
        const label = document.createElement("label");
        const box = document.createElement("input");
        box.type = "checkbox";
        box.value = item.id;
        box.disabled = item.action === "skip";
        label.append(box, document.createTextNode(" " + item.name + " · " + (actions[item.action] || item.action) +
          (item.target ? " · " + item.target : "") + (item.reason ? " · " + item.reason : "") +
          (plan.archive.issues?.[item.id] ? " · " + plan.archive.issues[item.id] : "")));
        const row = document.createElement("p");
        row.append(label);
        list.append(row);
      }
      uploaded = id;
      restoreConfirmation = plan.confirmation;
      byId("restore-overwrite").checked = false;
      byId("restore-start").disabled = false;
    }

    handle("restore-upload", async () => {
      const file = byId("restore-file").files[0];
      if (!file) throw new Error("请先选择归档。");
      const secret = await authorize("上传并校验归档。预览完成后再选择要还原的数据。");
      if (!secret) return;
      const progress = byId("restore-progress");
      progress.value = 0;
      progress.max = file.size || 1;
      progress.hidden = false;
      try {
        const {id} = await new Promise((resolve, reject) => {
          const xhr = new XMLHttpRequest();
          xhr.open("POST", "/api/v1/storage/upload");
          xhr.setRequestHeader("X-Htool-Password", encodeURIComponent(secret));
          xhr.setRequestHeader("Content-Type", "application/gzip");
          xhr.upload.onprogress = (event) => { progress.value = event.loaded; };
          xhr.onload = () => {
            let data = {};
            try { data = JSON.parse(xhr.responseText); } catch {}
            if (xhr.status >= 200 && xhr.status < 300) resolve(data);
            else reject(new Error(data.error || "上传失败。"));
          };
          xhr.onerror = () => reject(new Error("连接中断，上传未完成。"));
          xhr.send(file);
        });
        await showPlan(id);
      } finally { progress.hidden = true; }
    });

    handle("restore-start", async () => {
      const selected = Array.from(byId("restore-items").querySelectorAll("input:checked"), (item) => item.value);
      if (!uploaded || !selected.length) throw new Error("请选择需要还原的条目。");
      const secret = await authorize("按预览还原 " + selected.length + " 个条目。必要时会暂停业务服务。");
      if (!secret) return;
      const job = await request("/api/v1/storage/restore", {
        method: "POST", headers: {"X-Htool-Password": encodeURIComponent(secret), "Content-Type": "application/json"},
        body: JSON.stringify({id: uploaded, confirmation: restoreConfirmation, selected, overwrite: byId("restore-overwrite").checked}),
      });
      status.textContent = "已提交还原任务 " + job.id + "。";
      await refreshTasks();
    });

    let resetConfirmation = "";
    handle("reset-preview", async () => {
      resetConfirmation = "";
      byId("reset-details").hidden = true;
      const {plan, confirmation} = await request("/api/v1/storage/reset-preview");
      const items = byId("reset-items");
      items.replaceChildren();
      for (const account of plan.accounts || []) textEntry(items, "本机账号 " + account.Name);
      for (const path of plan.paths || []) {
        const note = plan.manualBackup?.[path];
        textEntry(items, note ? path + " · " + note : path);
      }
      textEntry(items, "旧管理员密码、设备 SSH 与工作台登录状态");
      byId("reset-backup").checked = false;
      byId("reset-phrase").value = "";
      resetConfirmation = confirmation;
      byId("reset-details").hidden = false;
    });
    handle("reset-confirm", async () => {
      const phrase = byId("reset-phrase").value;
      const backupVerified = byId("reset-backup").checked;
      if (!resetConfirmation || !backupVerified || phrase !== "恢复出厂") {
        throw new Error("请确认外部备份并输入「恢复出厂」。");
      }
      const secret = await authorize("设备将重启并清除清单中的数据。请输入管理员密码确认。");
      if (!secret) return;
      const confirmation = resetConfirmation;
      resetConfirmation = "";
      byId("reset-details").hidden = true;
      try {
        await request("/api/v1/storage/reset", {
          method: "POST", headers: {"X-Htool-Password": encodeURIComponent(secret), "Content-Type": "application/json"},
          body: JSON.stringify({confirmation, phrase, backupVerified})
        });
        status.textContent = "已接受恢复出厂任务。设备重启后请重新打开工作台。如提示 HTTPS 证书变化，请确认设备地址。";
      } catch (error) {
        if (!(error instanceof TypeError)) throw error;
        status.textContent = "提交时连接中断，设备可能正在重启。请稍后重新打开工作台查看状态。";
      }
      const timer = window.setInterval(async () => {
        try {
          const response = await fetch("/api/v1/setup/status", {cache: "no-store"});
          if (response.ok && (await response.json()).state === "ready") {
            window.clearInterval(timer);
            window.location.replace("/welcome");
          }
        } catch {}
      }, 5000);
    });

    async function refreshTasks() {
      const list = byId("storage-tasks");
      try {
        const tasks = await request("/api/v1/storage/tasks");
        list.replaceChildren();
        const states = {ready:"可预览", queued:"等待", running:"正在执行", transferring:"正在传输", complete:"完成", "committed-warning":"数据已写入，服务待检查", "backup-warning":"归档已导出，服务待检查", discarded:"已清理", partial:"部分完成", failed:"失败", interrupted:"中断"};
        const types = {backup:"备份", upload:"归档上传", restore:"还原"};
        for (const task of tasks) {
          const row = textEntry(list, (types[task.kind] || task.kind) + " · " + (states[task.state] || task.state) +
            " · " + task.id + (task.detail ? " · " + task.detail : ""));
          if (task.kind === "upload" && task.state === "ready") {
            const button = document.createElement("button");
            button.type = "button";
            button.textContent = "预览归档";
            button.addEventListener("click", () => showPlan(task.id).catch((error) => { status.textContent = error.message; }));
            const remove = document.createElement("button");
            remove.type = "button";
            remove.textContent = "删除暂存归档";
            remove.addEventListener("click", async () => {
              try {
                const secret = await authorize("删除设备上的暂存归档。电脑上的备份会保留。");
                if (!secret) return;
                await request("/api/v1/storage/discard?id=" + encodeURIComponent(task.id),
                  {method:"POST", headers:{"X-Htool-Password": encodeURIComponent(secret)}});
                if (uploaded === task.id) {
                  uploaded = "";
                  byId("restore-start").disabled = true;
                  byId("restore-items").replaceChildren();
                }
                await refreshTasks();
              } catch (error) { status.textContent = error.message; }
            });
            row.append(" ", button, " ", remove);
          }
          if (task.kind === "restore" && ["complete", "committed-warning"].includes(task.state) &&
              Object.values(task.paths || {}).some((path) => path.split("/").at(-1).startsWith(".htool-old-" + task.id + "-"))) {
            const clean = document.createElement("button");
            clean.type = "button";
            clean.textContent = "清理还原旧副本";
            clean.addEventListener("click", async () => {
              try {
                const id = encodeURIComponent(task.id);
                const plan = await request("/api/v1/storage/cleanup-preview?id=" + id);
                const paths = plan.copies.map((copy) => copy.path);
                const note = paths.length ? "将永久清理以下旧副本，请先核验当前数据：" + paths.join("、") : "旧副本已不在设备上。确认移除任务中的旧副本记录。";
                const secret = await authorize(note);
                if (!secret) return;
                const result = await request("/api/v1/storage/cleanup?id=" + id + "&key=" + encodeURIComponent(plan.confirmation),
                  {method:"POST", headers:{"X-Htool-Password": encodeURIComponent(secret)}});
                status.textContent = "已清理 " + result.removed + " 个还原旧副本。";
                await refreshTasks();
              } catch (error) { status.textContent = error.message; }
            });
            row.append(" ", clean);
          }
          for (const value of Object.values(task.paths || {})) {
            const code = document.createElement("code");
            code.textContent = value;
            row.append(document.createElement("br"), code);
          }
        }
        if (!tasks.length) textEntry(list, "暂无维护任务。");
      } catch {
        list.replaceChildren();
        textEntry(list, "任务状态暂时无法读取。");
      }
    }

    refreshTasks();
    window.setInterval(refreshTasks, 5000);
  }

  if (here === "/logs") {
    let next = 0;
    const query = () => {
      const params = new URLSearchParams();
      for (const key of ["source", "level", "task", "boot", "start", "end"]) {
        const value = byId("log-" + key).value.trim();
        if (value) params.set(key, ["start", "end"].includes(key) ? new Date(value).toISOString() : value);
      }
      return params;
    };

    async function logPage(more) {
      const params = query();
      if (more) params.set("offset", next);
      const page = await request("/api/v1/logs?" + params);
      const body = byId("log-records");
      if (!more) body.textContent = "";
      next = page.next;
      for (const entry of page.entries || []) {
        const time = entry.time.startsWith("0001-") ? "" : new Date(entry.time).toLocaleString() + " ";
        body.append(document.createTextNode(time + "[" + entry.source + " / " + entry.level + "] " +
          (entry.boot ? "(" + entry.boot + ") " : "") + (entry.task ? "(" + entry.task + ") " : "") + entry.message + "\n"));
      }
      byId("log-more").hidden = !next;
      const notices = [];
      if (page.unavailable?.length) notices.push("部分来源无法读取：" + page.unavailable.join("、"));
      if (page.limited?.length) notices.push("以下来源只显示最近的记录：" + page.limited.join("、"));
      byId("log-status").textContent = notices.join("。") || (body.textContent ? "" : "该范围没有日志。");
    }

    handle("log-refresh", () => logPage(false));
    handle("log-more", () => logPage(true));
    handle("log-export", () => download("/api/v1/logs/export?" + query(), "生成未加密的诊断归档。"));
    handle("log-clear", async () => {
      const plan = await request("/api/v1/logs/clear-preview");
      if (!plan.count) { status.textContent = "没有可清除的受管日志。"; return; }
      const secret = await authorize("将清除 " + plan.count + " 条受管日志，约 " + plan.bytes +
        " 字节。可以先取消并备份日志。");
      if (!secret) return;
      const result = await request("/api/v1/logs/clear?key=" + encodeURIComponent(plan.key),
        {method: "POST", headers: {"X-Htool-Password": encodeURIComponent(secret)}});
      status.textContent = "已清除 " + result.count + " 条受管日志。";
      await logPage(false);
    });
    logPage(false).catch((error) => { status.textContent = error.message; });
  }
})();
