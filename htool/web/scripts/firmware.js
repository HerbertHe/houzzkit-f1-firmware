"use strict";

if (window.location.pathname === "/firmware") {
  const byId = (id) => document.getElementById(id);
  const button = byId("firmware-check");
  const feedback = byId("firmware-status");
  const candidateBox = byId("firmware-candidate");
  const states = {
    available: "找到可用的正式固件。",
    current: "已安装当前最新的正式版本。",
    ahead: "本机版本高于已找到的最新正式版本。",
    "no-match": "未找到同发行版的正式发布。",
    unknown: "无法识别本机发行版或板型。",
    "not-comparable": "本机固件元数据不足，无法比较版本。",
    unverified: "无法核对候选版本的资产或适用布局。请在正式发布页核对。",
  };

  function showTime(value) {
    const date = new Date(value);
    return value && !Number.isNaN(date.getTime()) ? date.toLocaleString() : "暂无";
  }

  let proxyPrefix = byId("firmware-proxy-prefix").value;
  let downloadFiles = [];

  function renderDownloads() {
    const downloads = byId("firmware-downloads");
    const downloadLink = byId("firmware-download-link").content.firstElementChild;
    downloads.replaceChildren();
    for (const file of downloadFiles) {
      const row = document.createElement("li");
      const link = downloadLink.cloneNode(true);
      link.href = proxyPrefix + file.url;
      link.querySelector("span").textContent = file.name;
      row.append(link);
      downloads.append(row);
    }
    downloads.hidden = !downloads.children.length;
  }

  window.addEventListener("firmware-proxy-changed", (event) => {
    proxyPrefix = event.detail;
    renderDownloads();
  });

  function render(data) {
    const local = data.installed || {};
    byId("firmware-local-version").textContent = local.version || "未知";
    byId("firmware-local-distro").textContent = [local.flavor, local.distribution_version].filter(Boolean).join(" ") || "未知";
    byId("firmware-local-kernel").textContent = local.kernel_release || "未知";
    byId("firmware-local-layout").textContent = local.partition_layout_id || "未知";
    byId("firmware-last-check").textContent = showTime(data.checkedAt);
    const report = data.report;
    const message = report ? (states[report.state] || "暂时无法确认版本。") : "尚未检查新版本。";
    feedback.textContent = data.error ? [data.error, report && "下面显示上次成功查询的结果。", report && message].filter(Boolean).join(" ") :
      (data.checking ? "正在检查正式发布…" : message);
    const candidate = report?.candidate;
    candidateBox.hidden = !candidate;
    candidateBox.dataset.otaVersion = data.error || report?.state !== "available" || !candidate?.ota ? "" : candidate.version;
    candidateBox.dispatchEvent(new Event("firmware-candidate-changed"));
    downloadFiles = candidate?.downloads || [];
    renderDownloads();
    if (!candidate) return;
    const release = byId("firmware-release");
    release.href = candidate.url;
    byId("firmware-release-name").textContent = candidate.version;
    const size = candidate.bytes ? " · " + formatByteSize(candidate.bytes) : "";
    byId("firmware-release-meta").textContent = showTime(candidate.published) + size + (candidate.parts ? " · " + candidate.parts + " 个分卷" : "");
    const notes = byId("firmware-release-notes");
    notes.hidden = !candidate.notes;
    notes.textContent = candidate.notes || "";
  }

  async function fetchStatus(refresh) {
    try {
      const response = await fetch(refresh ? "/api/v1/firmware/check" : "/api/v1/firmware", {
        method: refresh ? "POST" : "GET",
      });
      if (response.status === 401) {
        window.location.replace("/login");
        return;
      }
      if (!response.ok) throw new Error();
      render(await response.json());
    } catch {
      feedback.textContent = "固件检查服务暂时不可用，请稍后再试。";
    } finally {
      button.disabled = false;
    }
  }

  button.addEventListener("click", () => {
    button.disabled = true;
    feedback.textContent = "正在检查正式发布…";
    fetchStatus(true);
  });
  fetchStatus(false);
}
