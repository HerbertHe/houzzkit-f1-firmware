"use strict";

function authorizeMaintenance(description) {
  const dialog = document.getElementById("maintenance-auth");
  const password = document.getElementById("maintenance-password");
  document.getElementById("maintenance-prompt").textContent = description;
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

(() => {
  const byId = (id) => document.getElementById(id);
  const status = byId("message");
  const dialog = byId("maintenance-auth");
  const password = byId("maintenance-password");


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
    const secret = await authorizeMaintenance(reason);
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

  const otaProgressURL = "/api/v1/firmware/ota/progress";
  const otaProgressBanner = byId("ota-progress-banner");
  const otaProgressStatus = byId("ota-progress-status");
  const otaProgressMeter = byId("ota-progress-meter");
  const otaProgressCount = byId("ota-progress-count");
  const otaProgressLogin = byId("ota-progress-login");
  const otaProgressDiscovery = byId("ota-progress-discovery");
  const otaWatchKey = "htool-ota-watch";
  const otaActive = new Set([
    "checking", "downloading", "verifying", "unpacking", "install-check", "shutting-down", "pending",
    "recovery-check", "backing-up", "writing", "rebooting", "validating",
    "rolling-back", "rebooting-rollback", "cleaning",
  ]);
  const otaMessages = {
    checking: "正在检查固件、设备和可用空间。",
    downloading: "设备正在下载固件，可以离开此页。",
    verifying: "下载已完成，正在校验固件。",
    unpacking: "正在解包候选系统，当前系统可继续使用。",
    checked: "升级预检已通过。",
    staged: "固件已下载并校验，可以安装。",
    "check-failed": "升级预检未通过。",
    "download-failed": "下载或校验中断，可以重新下载并复用已验证的分卷。",
    "install-check": "正在检查安装条件。",
    "install-failed": "未能提交安装，请查看固件更新页。",
    "shutting-down": "设备正在关闭服务并将自动重启，请保持设备通电。",
    pending: "正在准备安装，设备将自动重启。",
    "recovery-check": "Recovery 正在检查更新包，请保持设备通电。",
    "backing-up": "正在保存旧系统，请保持设备通电。",
    writing: "正在写入固件，请保持设备通电。",
    rebooting: "固件已写入，设备正在自动重启。",
    validating: "设备已启动，正在验证网络和服务。",
    "rolling-back": "正在恢复上一版本，请保持设备通电。",
    "rebooting-rollback": "正在重启旧系统，请等待设备上线。",
    cleaning: "正在清理升级临时文件。",
    installed: "固件更新成功，设备已上线。",
    "trial-failed": "试启动未通过，已恢复上一版本。",
    "write-interrupted": "写盘中断，已恢复上一版本。",
    "control-interrupted": "启动记录写入中断，已恢复上一版本。",
    "pre-write-check": "写盘前检查未通过，原系统已启动。",
    "handoff-interrupted": "安装交接中断，可以重新发起安装。",
  };
  let watchedVersion = "";
  try { watchedVersion = sessionStorage.getItem(otaWatchKey) || ""; } catch {}
  let otaStream;
  let reconnectTimer;
  let lastOTA = {phase: "idle"};
  let otaListener = () => {};

  function renderOTA(progress) {
    const active = otaActive.has(progress.phase);
    const watching = watchedVersion && watchedVersion === progress.version;
    if (active && progress.version) {
      watchedVersion = progress.version;
      try { sessionStorage.setItem(otaWatchKey, watchedVersion); } catch {}
    } else if (watching) {
      watchedVersion = "";
      try { sessionStorage.removeItem(otaWatchKey); } catch {}
    }
    const same = lastOTA.phase === progress.phase && lastOTA.version === progress.version;
    const show = Boolean(otaMessages[progress.phase] && (active || watching ||
      (same && !otaProgressBanner.hidden)));
    lastOTA = progress;
    otaProgressLogin.hidden = otaProgressDiscovery.hidden = true;
    otaProgressBanner.hidden = !show;
    if (show) {
      const message = [progress.version, otaMessages[progress.phase], progress.detail].filter(Boolean).join(" · ");
      if (otaProgressStatus.textContent !== message) otaProgressStatus.textContent = message;
    }
    const showBytes = show && progress.phase === "downloading" && progress.total > 0;
    otaProgressMeter.hidden = otaProgressCount.hidden = !showBytes;
    if (showBytes) {
      const done = Math.min(progress.bytes || 0, progress.total);
      otaProgressMeter.max = progress.total;
      otaProgressMeter.value = done;
      otaProgressCount.textContent = formatByteSize(done) + " / " + formatByteSize(progress.total);
    }
    if (!same) otaListener(progress, active);
  }

  function connectOTA() {
    if (otaStream) otaStream.close();
    const stream = new EventSource(otaProgressURL);
    otaStream = stream;
    stream.onmessage = (event) => renderOTA(JSON.parse(event.data));
    stream.onerror = () => {
      if (otaStream !== stream) return;
      stream.close();
      scheduleOTAReconnect(1000);
    };
  }

  function scheduleOTAReconnect(delay) {
    clearTimeout(reconnectTimer);
    reconnectTimer = setTimeout(reconnectOTA, delay);
  }

  async function reconnectOTA() {
    try {
      const response = await fetch(otaProgressURL, {cache: "no-store", signal: AbortSignal.timeout(4000)});
      if (response.status === 401) {
        if (watchedVersion) {
          otaProgressBanner.hidden = false;
          otaProgressStatus.textContent = "设备已上线。请重新登录，查看更新或回滚结果。";
          otaProgressMeter.hidden = otaProgressCount.hidden = true;
          otaProgressLogin.hidden = false;
          otaProgressDiscovery.hidden = true;
        }
        return;
      }
      if (!response.ok) throw new Error();
      renderOTA(await response.json());
      connectOTA();
    } catch {
      if (watchedVersion) {
        otaProgressBanner.hidden = false;
        const stage = otaMessages[lastOTA.phase] || "固件更新正在进行。";
        otaProgressStatus.textContent = stage + " 当前连接已断开。设备可能正在离线安装或重启，页面会自动重连。";
        otaProgressMeter.hidden = otaProgressCount.hidden = true;
        otaProgressLogin.hidden = true;
        otaProgressDiscovery.hidden = window.location.hostname === "houzzkit.local";
      }
      scheduleOTAReconnect(2500);
    }
  }

  const here = window.location.pathname;
  if (here === "/firmware") {
    const candidate = byId("firmware-candidate");
    const feedback = byId("ota-status");
    const detail = byId("ota-detail");
    const root = "/api/v1/firmware/ota";
    const planButton = byId("ota-repair-plan");
    const planSummary = byId("ota-repair-summary");
    const planItems = byId("ota-repair-items");
    const planStates = {
      protected: "受管数据", supported: "面板支持自动恢复", runtime: "宿主运行时", running: "运行中", stopped: "已停止",
      review: "需核对", manual: "面板可能需手动恢复"
    };
    const runtimeRepair = byId("ota-runtime-repair-state");
    const copyForm = byId("ota-copy-retained");
    const copyDeployment = byId("ota-copy-deployment");
    const resumeRuntime = byId("ota-resume-runtime");
    const confirmRecreated = byId("ota-confirm-recreated");
    const cleanupRetained = byId("ota-clean-retained");
    const resumeCleanupApps = byId("ota-resume-cleanup-apps");
    const repairDefaults = byId("ota-fix-docker-defaults");
    let repairState;
    let repairInFlight = false;
    async function applyRepair(action, message, fields = {}) {
      if (repairInFlight) return;
      repairInFlight = true;
      try {
        const password = await authorizeMaintenance(message);
        if (!password) return;
        runtimeRepair.textContent = "正在提交受管修复…";
        const response = await request(root + "/repair-plan/operate", {
          method: "POST",
          headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(password)},
          body: JSON.stringify({action, ...fields})
        });
        runtimeRepair.textContent = response.state === "queued" ? "任务已提交，可刷新查看进度。" : "操作已受理，可刷新检查结果。";
        planButton.click();
      } catch (error) {
        runtimeRepair.textContent = error.message;
      } finally {
        repairInFlight = false;
      }
    }
    repairDefaults.addEventListener("click", () => applyRepair("repair-config", "确认备份当前 Docker 配置并补齐日志默认项？"));
    byId("ota-register-ssd-apps").addEventListener("click", () =>
      applyRepair("register-ssd-apps", "确认登记当前已绑定的 SSD？以后该盘缺失时，容器服务会暂停，防止写入 eMMC 上的空目录。"));
    byId("ota-copy-docker-root").addEventListener("click", () => applyRepair("copy-docker-root",
      "确认从已识别的旧部署复制 Docker 数据至空的受管目录？已有数据的目标不会被覆盖。",
      {deployment: repairState?.dataSource}));
    resumeRuntime.addEventListener("click", () => applyRepair("resume-runtime",
      "请确认数据已落在受管存储，旧容器的绑定和卷也已核对。恢复后容器可能立即写入数据。",
      {deployment: repairState?.deployment}));
    confirmRecreated.addEventListener("click", () => applyRepair("resume-recreated",
      "确认缺失的旧容器已重建，数据、挂载和服务均已核对？仍存在的旧容器会继续尝试启动。",
      {deployment: repairState?.deployment}));
    resumeCleanupApps.addEventListener("click", () => applyRepair("resume-cleanup-apps", "重试恢复旧部署清理前运行的 Docker 应用？"));
    cleanupRetained.addEventListener("click", () => applyRepair("cleanup",
      "永久清理旧部署 " + (repairState?.retained || []).join("、") +
        "。操作会暂时停止 Docker。请先确认这些部署中的应用数据已迁出并验证。",
      {deployment: repairState?.deployment, revision: repairState?.revision}));
    copyForm.addEventListener("submit", (event) => {
      event.preventDefault();
      applyRepair("copy-project", "确认提取保留部署中的目录？原部署和原数据继续保留。", {
        deployment: copyDeployment.value, source: byId("ota-copy-source").value, project: byId("ota-copy-project").value
      });
    });
    function renderRuntimeRepair(plan) {
      repairState = plan.runtimeHold || plan.runtimeCleanup;
      repairDefaults.hidden = !plan.candidateDefaults?.length;
      resumeRuntime.hidden = !repairState || repairState.recovered;
      confirmRecreated.hidden = !plan.runtimeCleanup || plan.runtimeCleanup.recovered;
      byId("ota-copy-docker-root").hidden = !plan.runtimeHold?.dataSource;
      cleanupRetained.hidden = !plan.runtimeCleanup?.recovered;
      const pruning = (plan.copyJobs || []).some(job => job.kind === "ota-repair-prune" && job.state === "running");
      cleanupRetained.disabled = pruning || plan.dockerResume;
      resumeCleanupApps.hidden = !plan.dockerResume || pruning;
      copyForm.hidden = !repairState;
      copyDeployment.replaceChildren();
      for (const id of repairState?.retained || []) {
        const option = document.createElement("option");
        option.value = option.textContent = id;
        copyDeployment.append(option);
      }
      if (plan.runtimeHold) {
        runtimeRepair.textContent = "固件与容器分别恢复。容器服务已暂停，保留部署 " + plan.runtimeHold.retained.join("、") +
          (plan.runtimeHold.manual ? "。先人工核对应用数据、编排和挂载，再恢复运行。" : "。请确认原存储已经接回后恢复运行。");
      } else if (plan.runtimeCleanup) {
        if (plan.runtimeCleanup.reason === "mount") {
          runtimeRepair.textContent = "旧部署曾被挂载而保留。解除相关挂载后，在 Docker 运行时核对容器和卷，再重试清理。";
        } else {
          runtimeRepair.textContent = plan.runtimeCleanup.recovered
            ? "容器恢复已核对。旧部署继续保留，检查所有应用数据后可清理。"
            : "容器恢复尚未核对完成，旧部署继续保留。可重试恢复。若原容器已重建，请核对数据后确认。";
        }
      }
      const jobs = byId("ota-repair-jobs");
      jobs.replaceChildren();
      for (const job of plan.copyJobs || []) {
        const row = document.createElement("li");
        row.textContent = job.detail;
        if (job.state === "cleanup-pending") {
          const retry = document.createElement("button");
          retry.type = "button";
          retry.className = "action-button";
          retry.textContent = "重试清理暂存";
          retry.addEventListener("click", () => applyRepair("cleanup-copy", "确认清理此任务的暂存副本？", {project: job.id}));
          row.append(retry);
        }
        jobs.append(row);
      }
    }
    planButton.addEventListener("click", async () => {
      planButton.disabled = true;
      planSummary.textContent = "正在盘点本机数据…";
      planItems.replaceChildren();
      try {
        const plan = await request(root + "/repair-plan", {cache: "no-store"});
        renderRuntimeRepair(plan);
        const text = ["Docker " + (plan.dockerRoot || "未确认"), "containerd " + (plan.containerdRoot || "未确认")];
        text.push(plan.reviewCount ? "待核对 " + plan.reviewCount + " 项" : "本次盘点未发现待核对项");
        if (plan.candidateDefaults?.length) text.push("候选固件将补齐 " + plan.candidateDefaults.join("、"));
        if (plan.truncated) text.push("明细已达显示上限");
        planSummary.textContent = text.join(" · ");
        for (const item of [...plan.items].sort((a, b) =>
          Number(b.state === "review" || b.state === "manual") - Number(a.state === "review" || a.state === "manual"))) {
          const row = document.createElement("li");
          row.textContent = [planStates[item.state], item.name, item.path, item.detail].filter(Boolean).join(" · ");
          planItems.append(row);
        }
      } catch (error) {
        planSummary.textContent = error.message;
      } finally {
        planButton.disabled = false;
      }
    });
    let provisioned = false;
    let stagedVersion = "";
    let pending = false;
    let busy = false;
    let progressActive = false;
    let panelNotice = "";
    const panelStatus = byId("ota-panel-status");
    const retryPanel = byId("ota-retry-panel");
    const aptNotice = byId("ota-manual-packages");
    const proxyForm = byId("firmware-proxy");
    const proxyInput = byId("firmware-proxy-prefix");
    const proxySave = byId("firmware-proxy-save");
    const proxyStatus = byId("firmware-proxy-status");
    let proxyLoaded = false;
    function applyProxy(prefix) {
      proxyInput.value = prefix;
      window.dispatchEvent(new CustomEvent("firmware-proxy-changed", {detail: prefix}));
    }

    proxyForm.addEventListener("submit", async (event) => {
      event.preventDefault();
      proxySave.disabled = true;
      proxyStatus.textContent = "";
      try {
        const secret = await authorizeMaintenance("修改固件更新使用的连接。");
        if (!secret) return;
        const saved = await request(root + "/proxy", {
          method: "POST",
          headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(secret)},
          body: JSON.stringify({prefix: proxyInput.value.trim()})
        });
        applyProxy(saved.prefix);
        proxyStatus.textContent = saved.prefix ? "已保存 ghproxy。" : "已恢复直连。";
      } catch (error) {
        proxyStatus.textContent = error.message;
      } finally {
        proxySave.disabled = false;
      }
    });

    function updateButtons() {
      const hasVersion = Boolean(candidate.dataset.otaVersion);
      for (const action of ["preflight", "stage", "install", "discard"]) {
        byId("ota-" + action).disabled = busy || pending || progressActive || !provisioned ||
          (action !== "discard" && !hasVersion) ||
          (action === "install" && stagedVersion !== candidate.dataset.otaVersion);
      }
    }

    async function operate(action, passwordPrompt, done) {
      const version = candidate.dataset.otaVersion;
      if (busy || pending || progressActive || !provisioned || (action !== "discard" && !version)) return;
      busy = true;
      updateButtons();
      try {
        const password = passwordPrompt ? await authorizeMaintenance(passwordPrompt) : "";
        if (passwordPrompt && !password) return;
        detail.hidden = true;
        if (action === "preflight" || action === "stage") renderOTA({version, phase: "checking"});
        if (action === "install") renderOTA({version, phase: "install-check"});
        feedback.textContent = action === "stage" ? "正在向设备提交下载请求。" : "正在处理…";
        const endpoint = root + "/" + action + (action === "discard" ? "" : "?version=" + encodeURIComponent(version));
        const result = await request(endpoint, {
          method: "POST",
          headers: password ? {"X-Htool-Password": encodeURIComponent(password)} : {},
        });
        if (action === "preflight" && lastOTA.phase === "checking") renderOTA({version, phase: "checked"});
        if (action === "install" && !result.queued && (lastOTA.version !== version ||
            ["idle", "staged", "checked", "install-check", "install-failed"].includes(lastOTA.phase))) {
          pending = true;
          renderOTA({version, phase: "shutting-down"});
        }
        if (action === "discard") stagedVersion = "";
        feedback.textContent = result.queued ? "安装请求已提交。" : done;
        detail.textContent = result.detail || "";
        detail.hidden = !detail.textContent;
      } catch (error) {
        if (action === "install" && error instanceof TypeError) {
          renderOTA({version, phase: "pending"});
          scheduleOTAReconnect(1000);
        } else {
          if (lastOTA.version === version && (lastOTA.phase === "checking" || lastOTA.phase === "install-check")) {
            const phase = {"stage": "download-failed", "preflight": "check-failed", "install": "install-failed"}[action];
            if (phase) renderOTA({version, phase, detail: error.message});
          }
          feedback.textContent = error.message;
        }
      } finally {
        busy = false;
        updateButtons();
      }
    }

    byId("ota-preflight").addEventListener("click", () =>
      operate("preflight", "", "OTA 空间预检通过。"));
    byId("ota-stage").addEventListener("click", () =>
      operate("stage", "授权设备在后台下载和暂存所选固件。", "设备已开始处理下载请求。"));
    byId("ota-install").addEventListener("click", () =>
      operate("install", ["确认安装。设备将重启并暂时中断服务。", panelNotice].filter(Boolean).join(" "), "已申请安装，设备正在重启。"));
    byId("ota-discard").addEventListener("click", () =>
      operate("discard", "确认清理已经下载的 OTA 固件分卷。", "OTA 暂存已清理。"));
    candidate.addEventListener("firmware-candidate-changed", updateButtons);
    retryPanel.addEventListener("click", async () => {
      try {
        const password = await authorizeMaintenance("授权重试恢复 1Panel 服务。");
        if (!password) return;
        retryPanel.disabled = true;
        const result = await request(root + "/retry-panel", {method: "POST",
          headers: {"X-Htool-Password": encodeURIComponent(password)}});
        panelStatus.textContent = result.detail;
        setTimeout(loadOTAStatus, 3000);
      } catch (error) {
        panelStatus.textContent = error.message;
        retryPanel.disabled = false;
      }
    });
    function loadOTAStatus() {
      return request(root).then((result) => {
        if (!proxyLoaded) {
          applyProxy(result.proxyPrefix || "");
          proxyStatus.textContent = result.proxyError || "";
          proxySave.disabled = false;
          proxyLoaded = true;
        }
        provisioned = result.provisioned;
        const runtimeNotice = byId("ota-runtime-notice");
        runtimeNotice.hidden = !result.runtimeHeld && !result.runtimeCleanup;
        runtimeNotice.textContent = result.runtimeHeld
          ? "固件状态与容器恢复分别处理。容器服务已暂停，请打开 OTA 数据兼容性查看修复动作。"
          : result.runtimeCleanup ? "旧部署仍保留，确认应用数据后可从 OTA 数据兼容性清理。" : "";
        const packages = result.manualPackages || [];
        aptNotice.hidden = !packages.length && !result.manualPackagesUnavailable;
        aptNotice.textContent = result.manualPackagesUnavailable ?
          "暂时无法列出用户自行安装的 APT 软件。更新后可能需要重新安装。" :
          (packages.length ? "更新后需要重新安装的 APT 软件：" + packages.join("、") : "");
        stagedVersion = result.stagedVersion || "";
        pending = Boolean(result.pending);
        feedback.textContent = provisioned ? "发布包含 OTA 包时，可检查空间并下载。" :
          "当前固件尚未配置独立 Recovery OTA，可继续使用 USB 刷机。";
        if (pending) {
          feedback.textContent = "固件更新正在处理，请等待设备重启和确认。";
        } else if (result.last?.version) {
          const messages = {
            "installed": "更新成功",
            "trial-failed": "试启动未通过，已恢复上一版本",
            "write-interrupted": "写盘中断，已恢复上一版本",
            "control-interrupted": "启动控制记录写入中断，已恢复上一版本",
            "pre-write-check": "Recovery 写盘前检查未通过，原系统已启动",
            "handoff-interrupted": "安装交接中断，可以重新发起安装",
          };
          const message = messages[result.last.result];
          if (result.last.reinstallApps) {
            feedback.textContent = result.last.version + " · 网页恢复成功。请重新安装此前自行安装的程序，并沿用原数据路径。";
          } else if (message) {
            feedback.textContent = result.last.version + " · " + message;
          }
        }
        const panel = result.panel || {};
        const last = result.panelLast || {};
        const version = panel.version ? " " + panel.version : "";
        panelNotice = panel.state === "manual" ? "1Panel 需要手动恢复。 " + (panel.detail || "") : "";
        if (result.last?.reinstallApps && panel.dataOnly) {
          panelNotice = "1Panel 数据已保留。用兼容的 1Panel v2 安装包重新安装，安装位置选 /opt，以复用原有数据库。";
        }
        const resultText = {
          starting: "正在恢复 1Panel 服务。",
          restored: "1Panel 服务已恢复。",
          disabled: "1Panel 已恢复，原服务保持禁用。",
          failed: "1Panel 恢复失败。 " + (last.detail || ""),
        };
        panelStatus.textContent = panelNotice || (last.version === panel.version && resultText[last.state]) ||
          (panel.state === "supported" ? "1Panel" + version + " 可在升级后恢复。" : "");
        panelStatus.hidden = !panelStatus.textContent;
        retryPanel.hidden = !result.retryPanel;
        retryPanel.disabled = last.state === "starting";
        if (result.retryPanel && last.state === "starting") setTimeout(loadOTAStatus, 3000);
        updateButtons();
      }).catch((error) => { feedback.textContent = error.message; });
    }
    otaListener = (progress, active) => {
      progressActive = active;
      if (progress.phase === "staged") stagedVersion = progress.version;
      if (!active) {
        pending = false;
        if (progress.phase !== "idle") loadOTAStatus();
      }
      updateButtons();
    };
    loadOTAStatus();
    if (window.location.hash === "#ota-compatibility") {
      byId("ota-compatibility").open = true;
      planButton.click();
    }
  }
  connectOTA();
  if (here === "/storage") {
    const usageButton = byId("storage-usage-refresh");
    const usage = byId("storage-usage");
    const usageStatus = byId("storage-usage-status");
    const partitionLabels = {
      uboot: "引导程序", boot: "启动分区", recovery: "恢复分区", rootfs: "共享 ext4",
      backup: "备用分区", misc: "启动标记", "ota-control": "OTA 控制"
    };

    function renderUsage(data) {
      const bar = byId("storage-emmc-bar");
      const partitions = byId("storage-emmc-partitions");
      const ext4 = byId("storage-ext4-usage");
      ext4.replaceChildren();
      byId("storage-emmc-capacity").textContent = formatByteSize(data.emmc.bytes);
      renderStorageCapacity(bar, partitions, data.emmc.bytes, data.emmc.partitions, (name) => partitionLabels[name] || name);
      for (const [label, bytes] of [["可用", data.free], ["系统部署", data.deployments],
        ["用户数据", data.userdata], ["OTA 暂存", data.stage]]) {
        appendStorageCapacityRow(ext4, label, bytes);
      }
    }

    async function loadUsage() {
      usageButton.disabled = true;
      usageStatus.hidden = false;
      usageStatus.textContent = "正在统计空间…";
      try {
        renderUsage(await request("/api/v1/storage/usage"));
        usage.hidden = false;
        usageStatus.hidden = true;
      } catch (error) {
        usageStatus.textContent = error.message;
      } finally {
        usageButton.disabled = false;
      }
    }

    usageButton.addEventListener("click", loadUsage);
    loadUsage();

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
      byId("backup-profile").value === "full" ? "完整备份会暂停运行中的 Docker 和相关服务。下载完成后请在电脑核验。" : "导出配置期间会暂停运行中的 Docker 和相关面板服务。"));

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
      const secret = await authorizeMaintenance("上传并校验归档。预览完成后再选择要还原的数据。");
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
      const secret = await authorizeMaintenance("按预览还原 " + selected.length + " 个条目。必要时会暂停业务服务。");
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
      const secret = await authorizeMaintenance("设备将重启并清除清单中的数据。请输入管理员密码确认。");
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

    function archiveTimestamp(updated) {
      if (!updated) return "";
      const time = new Date(updated);
      return Number.isNaN(time.getTime()) ? "" : time.toLocaleString();
    }

    async function discardUpload(id, updated) {
      const time = archiveTimestamp(updated);
      const secret = await authorizeMaintenance("删除设备上的暂存归档 " + id +
        (time ? "（" + time + "）" : "") + "。电脑上的备份会保留。");
      if (!secret) return false;
      await request("/api/v1/storage/discard?id=" + encodeURIComponent(id),
        {method:"POST", headers:{"X-Htool-Password": encodeURIComponent(secret)}});
      if (uploaded === id) {
        uploaded = "";
        byId("restore-start").disabled = true;
        byId("restore-items").replaceChildren();
      }
      return true;
    }

    async function clearRestoreCopies(id, kind = "restore") {
      const query = encodeURIComponent(id) + "&kind=" + encodeURIComponent(kind);
      const plan = await request("/api/v1/storage/cleanup-preview?id=" + query);
      const paths = plan.copies.map((copy) => copy.path);
      const recovered = kind === "recovered";
      const note = paths.length ? (recovered ? "确认取回文件已转存或导入后，永久删除：" :
        "确认当前数据可用后，永久清理以下旧副本：") + paths.join("、") :
        "这些文件已不在设备上。确认移除任务中的对应记录。";
      const warning = plan.pausesDocker ? " 清理期间会暂时停止 Docker，完成后恢复原先运行的容器。" : "";
      const secret = await authorizeMaintenance(note + warning);
      if (!secret) return false;
      const result = await request("/api/v1/storage/cleanup?id=" + query + "&key=" + encodeURIComponent(plan.confirmation),
        {method:"POST", headers:{"X-Htool-Password": encodeURIComponent(secret)}});
      status.textContent = "已清理 " + result.removed + (recovered ? " 个取回目录。" : " 个还原旧副本。");
      return true;
    }

    const cleanupActions = {upload: discardUpload, restore: (id) => clearRestoreCopies(id),
      recovered: (id) => clearRestoreCopies(id, "recovered"), logs: clearManagedLogs};
    const cleanupDestinations = {
      "ota-stage": ["/firmware#ota-discard", "查看 OTA 暂存"],
      "ota-repair": ["/firmware#ota-compatibility", "查看修复计划"],
      "ssd-old": ["/storage/ssd#ssd-migration-card", "打开 SSD 管理"]
    };
    const cleanupLabels = {ready: "可清理", review: "需核对", protected: "保留"};
    const cleanupStatus = byId("storage-cleanup-status");
    const cleanupList = byId("storage-cleanup-items");
    const cleanupRefresh = byId("storage-cleanup-refresh");
    let cleanupLoading = false;
    let cleanupWorking = false;

    function renderCleanup(plan) {
      const totals = byId("storage-cleanup-totals");
      totals.replaceChildren();
      appendStorageCapacityRow(totals, "eMMC", plan.totals.emmc);
      appendStorageCapacityRow(totals, "SSD", plan.totals.ssd);
      byId("storage-cleanup-notices").textContent = plan.notices.join(" ") ||
        "待核对项、保留数据和大小未知的项目不计入估算。未能核对的存储显示为 —。";
      byId("storage-cleanup-summary").hidden = false;
      cleanupList.replaceChildren();
      cleanupStatus.textContent = plan.items.length ? "已读取 " + plan.items.length + " 项。" : "当前没有已登记的可清理项或保留副本。";
      for (const item of plan.items) {
        const row = document.createElement("li");
        const heading = document.createElement("strong");
        heading.textContent = item.title;
        const detail = document.createElement("p");
        detail.className = "note";
        const location = {emmc: "eMMC", ssd: "SSD"}[item.device];
        detail.textContent = [cleanupLabels[item.state], location, item.bytes === undefined ? "占用待核对" :
          formatByteSize(item.bytes), item.detail].filter(Boolean).join(" · ");
        row.append(heading, detail);
        if (item.kind === "upload" && item.id) {
          const metadata = document.createElement("p");
          metadata.className = "note";
          metadata.textContent = [archiveTimestamp(item.updated), "归档编号 " + item.id].filter(Boolean).join(" · ");
          row.append(metadata);
        }
        if (cleanupDestinations[item.kind]) {
          const [href, label] = cleanupDestinations[item.kind];
          const link = document.createElement("a");
          link.className = "button";
          link.href = href;
          link.textContent = label;
          row.append(link);
        } else if (cleanupActions[item.kind] && item.state !== "protected") {
          const action = document.createElement("button");
          action.type = "button";
          action.className = "action-button";
          action.textContent = item.kind === "restore" ? "预览旧副本" :
            item.kind === "recovered" ? "预览取回文件" : "预览清理";
          action.addEventListener("click", async () => {
            if (cleanupWorking || cleanupLoading) return;
            cleanupWorking = true;
            cleanupRefresh.disabled = true;
            action.disabled = true;
            try {
              if (await cleanupActions[item.kind](item.id, item.updated)) {
                await refreshCleanup();
                await refreshTasks();
                loadUsage();
              }
            } catch (error) {
              // A multi-copy operation may have deleted part of its plan.
              await refreshCleanup();
              await refreshTasks();
              loadUsage();
              cleanupStatus.textContent = error.message;
            } finally {
              cleanupWorking = false;
              cleanupRefresh.disabled = false;
              action.disabled = false;
            }
          });
          row.append(action);
        }
        cleanupList.append(row);
      }
    }

    async function refreshCleanup() {
      if (cleanupLoading) return;
      cleanupLoading = true;
      cleanupRefresh.disabled = true;
      cleanupStatus.textContent = "正在核对可清理的数据…";
      try {
        renderCleanup(await request("/api/v1/storage/cleanup-inventory"));
        byId("storage-cleanup-refresh-label").textContent = "刷新清单";
      } catch (error) {
        cleanupList.replaceChildren();
        byId("storage-cleanup-summary").hidden = true;
        cleanupStatus.textContent = error.message;
      } finally {
        cleanupLoading = false;
        cleanupRefresh.disabled = false;
      }
    }

    cleanupRefresh.addEventListener("click", () => {
      if (!cleanupWorking) refreshCleanup();
    });
    handle("storage-docker-usage-refresh", async () => {
      const notice = byId("storage-docker-usage-status");
      const usage = byId("storage-docker-usage");
      usage.hidden = true;
      notice.hidden = false;
      notice.textContent = "正在读取 Docker 占用…";
      try {
        const rows = await request("/api/v1/storage/cleanup-inventory?docker=1");
        usage.replaceChildren();
        for (const item of rows) {
          const label = item.detail ? item.title + " · " + item.detail : item.title;
          appendStorageCapacityRow(usage, label, item.bytes);
        }
        usage.hidden = false;
        notice.textContent = "Docker 用量仅供盘点，不计入可清理空间。";
      } catch (error) {
        notice.textContent = error.message;
      }
    });

    function renderTasks(tasks) {
      const list = byId("storage-tasks");
      list.replaceChildren();
      const states = {ready:"可预览", queued:"等待", running:"正在执行", transferring:"正在传输", complete:"完成", "committed-warning":"数据已写入，服务待检查", "backup-warning":"归档已导出，服务待检查", discarded:"已清理", partial:"部分完成", failed:"失败", interrupted:"中断", "archive-review":"归档待核验", "recovery-pending":"待恢复"};
      const types = {"storage-format": "磁盘格式化", "ssd-setup": "SSD 管理", "ssd-migration": "Docker 数据迁移", backup:"备份", upload:"归档上传", restore:"还原"};
      for (const task of tasks) {
        const row = textEntry(list, (types[task.kind] || task.kind) + " · " + (states[task.state] || task.state) +
          " · " + task.id + (task.detail ? " · " + task.detail : ""));
        if (task.kind === "restore" && task.state === "recovery-pending") {
          const retry = document.createElement("button");
          retry.type = "button";
          retry.textContent = "重试还原收尾";
          retry.addEventListener("click", async () => {
            retry.disabled = true;
            try {
              const secret = await authorizeMaintenance("重试处理未完成的还原事务。");
              if (!secret) return;
              const response = await request("/api/v1/storage/restore/retry",
                {method: "POST", headers: {"X-Htool-Password": encodeURIComponent(secret)}});
              status.textContent = response.detail;
              await refreshTasks();
            } catch (error) {
              status.textContent = error.message;
            } finally {
              retry.disabled = false;
            }
          });
          row.append(" ", retry);
        }
        if (task.kind === "upload" && ["ready", "archive-review"].includes(task.state)) {
          const button = document.createElement("button");
          button.type = "button";
          button.textContent = "预览归档";
          button.addEventListener("click", () => showPlan(task.id).catch((error) => { status.textContent = error.message; }));
          const remove = document.createElement("button");
          remove.type = "button";
          remove.textContent = "删除暂存归档";
          remove.addEventListener("click", async () => {
            try {
              if (await discardUpload(task.id, task.updated)) await refreshTasks();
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
              if (await clearRestoreCopies(task.id)) await refreshTasks();
            } catch (error) { status.textContent = error.message; }
          });
          row.append(" ", clean);
        }
        if (task.recoveredFiles) {
          const clean = document.createElement("button");
          clean.type = "button";
          clean.textContent = "清理取回文件";
          clean.addEventListener("click", async () => {
            try {
              if (await clearRestoreCopies(task.id, "recovered")) await refreshTasks();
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
    }

    async function refreshTasks() {
      try {
        renderTasks(await request("/api/v1/storage/tasks"));
      } catch {
        byId("storage-task-status").textContent = "任务状态暂时无法读取。";
      }
    }

    subscribeWorkspace("tasks", renderTasks, (error) => { byId("storage-task-status").textContent = error; });
  }

  async function clearManagedLogs() {
    const plan = await request("/api/v1/logs/clear-preview");
    if (!plan.count) {
      status.textContent = "没有可清除的受管日志。";
      return false;
    }
    const secret = await authorizeMaintenance("将清除 " + plan.count + " 条受管日志，约 " +
      formatByteSize(plan.bytes) + "。可以先取消并备份日志。");
    if (!secret) return false;
    const result = await request("/api/v1/logs/clear?key=" + encodeURIComponent(plan.key),
      {method: "POST", headers: {"X-Htool-Password": encodeURIComponent(secret)}});
    status.textContent = "已清除 " + result.count + " 条受管日志。";
    return true;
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
      if (await clearManagedLogs()) await logPage(false);
    });
    logPage(false).catch((error) => { status.textContent = error.message; });
  }
})();
