"use strict";

function subscribeWorkspace(topic, receive, report) {
  let conn;
  let retry;
  let delay = 1000;
  let leaving = false;

  function stop() {
    clearTimeout(retry);
    const old = conn;
    conn = null;
    old?.close();
  }

  function connect() {
    if (leaving || document.hidden || conn) return;
    const url = new URL("/api/v1/workspace/socket", location.href);
    url.protocol = "wss:";
    url.searchParams.set("topic", topic);
    const socket = new WebSocket(url);
    conn = socket;
    let received = false;
    socket.onmessage = ({data}) => {
      if (conn !== socket) return;
      received = true;
      delay = 1000;
      const event = JSON.parse(data);
      if (event.error) report(event.error);
      else {
        report("");
        receive(event.data);
      }
    };
    socket.onclose = (event) => {
      if (conn !== socket) return;
      conn = null;
      if (event.code === 4001) {
        location.replace("/login");
        return;
      }
      if (!received) {
        fetch("/api/v1/workbench").then((response) => {
          if (response.status === 401 && !leaving && !document.hidden) location.replace("/login");
        }).catch(() => {});
      }
      report("实时连接中断，正在重连…");
      retry = setTimeout(connect, delay);
      delay = Math.min(delay * 2, 10000);
    };
  }

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) stop();
    else connect();
  });
  window.addEventListener("pagehide", () => { leaving = true; stop(); });
  window.addEventListener("pageshow", () => { leaving = false; connect(); });
  connect();
}

(() => {
  const el = (id) => document.getElementById(id);
  const storageSize = (value) => {
    const units = ["B", "KiB", "MiB", "GiB", "TiB"];
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) {
      value /= 1024;
      unit++;
    }
    return value.toLocaleString(undefined, {maximumFractionDigits: 1}) + " " + units[unit];
  };

  function summaryList(id, rows) {
    const list = el(id);
    list.replaceChildren();
    for (const [title, value] of rows) {
      const term = document.createElement("dt");
      const description = document.createElement("dd");
      term.textContent = title;
      description.textContent = value;
      list.append(term, description);
    }
  }

  if (location.pathname === "/") {
    subscribeWorkspace("hardware", (data) => {
      const {cpu, soc, memory, mounts, disks, network} = data;
      summaryList("live-system", [
        ["CPU", cpu == null ? "等待采样" : cpu.toFixed(1) + "%"],
        ["SoC 温度", soc == null ? "不可用" : soc.toFixed(1) + " °C"],
        ["内存可用 / 总量", memory ? storageSize(memory.available) + " / " + storageSize(memory.total) : "不可用"]
      ]);
      summaryList("live-disks", [
        ...(disks || []).map((d) => [d.name, [d.model, storageSize(d.size)].filter(Boolean).join(" · ")]),
        ...(mounts || []).map((m) => [m.path, [m.source, m.format,
          "可用 " + storageSize(m.available) + " / " + storageSize(m.total)].filter(Boolean).join(" · ")])
      ]);
      const links = {up: "已连接", down: "无链路", unknown: "状态未知"};
      summaryList("live-network", (network || []).map((port) => [
        port.name, [links[port.state], port.speed ? port.speed + " Mb/s" : "", ...(port.addresses || [])].filter(Boolean).join(" · ")
      ]));
      el("live-hardware-status").textContent = "最近采样 " + new Date(data.checked).toLocaleTimeString();
    }, (error) => { if (error) el("live-hardware-status").textContent = error; });
  }

  if (location.pathname !== "/apps") return;
  const select = el("container-list");
  const refresh = el("container-log-read");
  const records = el("container-log-records");
  const logStatus = el("container-log-status");
  let reading = false;

  function syncButton() {
    refresh.disabled = reading || !select.value;
  }
  subscribeWorkspace("containers", (containers) => {
    const selected = select.value;
    const options = containers.map((item) => new Option(
      [item.Names, item.Image, item.Status || item.State].filter(Boolean).join(" · "), item.ID));
    select.replaceChildren(new Option("选择容器", ""), ...options);
    select.value = options.some((option) => option.value === selected) ? selected : "";
    if (selected && !select.value) {
      records.textContent = "";
      logStatus.textContent = "容器已移除。";
    }
    if (!containers.length) el("container-live-status").textContent = "暂无 Docker 容器。";
    syncButton();
  }, (error) => { el("container-live-status").textContent = error; });

  select.addEventListener("change", () => {
    records.textContent = "";
    logStatus.textContent = "";
    syncButton();
  });
  refresh.addEventListener("click", async () => {
    const id = select.value;
    if (reading || !id) return;
    reading = true;
    syncButton();
    logStatus.textContent = "正在读取容器日志…";
    try {
      const response = await fetch("/api/v1/containers/logs?id=" + encodeURIComponent(id));
      if (response.status === 401) {
        location.replace("/login");
        return;
      }
      const reply = await response.json();
      if (!response.ok) throw new Error(reply.error || "容器日志暂时不可用。");
      if (select.value !== id) return;
      records.textContent = reply.text;
      logStatus.textContent = reply.truncated ? "仅显示最近的部分日志。" : reply.text ? "" : "该容器没有可读取的日志。";
    } catch (error) {
      if (select.value === id) logStatus.textContent = error.message;
    } finally {
      reading = false;
      syncButton();
    }
  });
})();
