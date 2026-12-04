"use strict";

const hardwareRoute = window.location.pathname;
const byID = (id) => document.getElementById(id);
const stateLabels = {
  unbound: "未绑定", missing: "未连接", conflict: "身份冲突", waiting: "等待设备就绪", blocked: "接口当前不可用",
  connected: "宿主机设备已就绪", error: "检查或应用失败", ready: "就绪",
  partial: "部分就绪", enumerated: "已枚举", timeout: "检查超时",
  unknown: "未确认", "optional-absent": "选装设备未检测到",
};

async function hardwareFetch(path, options) {
  const response = await fetch(path, options);
  if (response.status === 401) {
    window.location.replace("/login");
    throw new Error("请重新登录。");
  }
  const data = await response.json().catch((error) => {
    if (response.ok) throw error;
    return {};
  });
  if (!response.ok) {
    const error = new Error(data?.error || "设备信息暂时不可用。");
    error.status = response.status;
    throw error;
  }
  return data;
}

if (hardwareRoute === "/") {
  const status = byID("coordinator-status");
  const refresh = byID("coordinator-refresh");
  const stateBox = byID("coordinator-state");
  const detailBox = byID("coordinator-details");
  const detailLine = byID("coordinator-detail");
  const icon = byID("coordinator-icon");
  let loading = false;

  function display(state, label, detail) {
    if (stateBox.dataset.state !== state) {
      stateBox.dataset.state = state;
      icon.setAttribute("href", "/icons.svg#" + (state === "connected" ? "circle-check" :
        state === "waiting" ? "circle-help" : "circle-alert"));
    }
    if (status.textContent !== label) status.textContent = label;
    if (detailLine.textContent !== detail) detailLine.textContent = detail;
    if (detailBox.hidden !== !detail) detailBox.hidden = !detail;
  }

  async function load(manual = false) {
    if (loading) return;
    loading = true;
    if (manual) refresh.disabled = true;
    try {
      const {coordinator} = await hardwareFetch("/api/v1/hardware");
      const {state, device, detail} = coordinator;
      display(state, state === "connected" ? "就绪" : state === "waiting" ? "等待中" : stateLabels[state] || state,
        [device, detail].filter(Boolean).join(" · "));
    } catch (error) {
      display("error", "读取失败", error.message);
    } finally {
      loading = false;
      if (manual) refresh.disabled = false;
    }
  }

  refresh.addEventListener("click", () => load(true));
  byID("copy-compose").addEventListener("click", async (event) => {
    const button = event.currentTarget;
    try {
      await navigator.clipboard.writeText(byID("compose-devices").textContent);
      button.title = "已复制";
      byID("message").textContent = "已复制 Compose 配置。";
    } catch {
      byID("message").textContent = "无法访问剪贴板，可以手动选中并复制。";
    }
  });
  load();
  setInterval(() => {
    if (!document.hidden) load();
  }, 5000);
}

if (hardwareRoute === "/hardware/boot-checks") {
  const select = byID("boot-report");
  const status = byID("report-status");
  const actions = byID("report-actions");
  let reports = [];
  let retries = 0;

  function display() {
    const report = reports.find((item) => item.bootId === select.value);
    const list = byID("boot-check-list");
    list.replaceChildren();
    if (!report) return;
    for (const check of report.checks) {
      const name = document.createElement("dt");
      name.textContent = check.name + " · " + (stateLabels[check.state] || check.state);
      const detail = document.createElement("dd");
      detail.textContent = check.detail;
      list.append(name, detail);
    }
  }

  async function loadReports() {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 45000);
    try {
      const reply = await hardwareFetch("/api/v1/hardware/boot-reports", {signal: controller.signal});
      const previous = select.selectedIndex > 0 ? select.value : "";
      reports = reply.reports || [];
      select.replaceChildren();
      for (const [index, report] of reports.entries()) {
        select.add(new Option((index === 0 ? "最近一次 · " : "") +
          new Date(report.checked).toLocaleString(), report.bootId));
      }
      if (previous && reports.some((report) => report.bootId === previous)) select.value = previous;
      status.textContent = reply.error || (reply.checking ? "本次检查正在进行…" :
        reports.length ? "保留最近三次开机检查记录。" : "暂无完整的启动检查记录。");
      byID("report-history").hidden = reports.length === 0;
      display();
      retries = 0;
      if (reply.checking) setTimeout(loadReports, 2000);
    } catch (error) {
      const timedOut = error.name === "AbortError";
      status.textContent = timedOut ? "读取启动检查超时。" : error.message;
      if ((timedOut || error.status === 503 || error instanceof TypeError) && retries < 5) {
        retries += 1;
        setTimeout(loadReports, 2000);
      } else {
        actions.hidden = false;
      }
    } finally {
      clearTimeout(timeout);
    }
  }

  select.addEventListener("change", display);
  byID("report-refresh").addEventListener("click", () => {
    actions.hidden = true;
    retries = 0;
    status.textContent = "正在读取报告…";
    loadReports();
  });
  loadReports();
}
