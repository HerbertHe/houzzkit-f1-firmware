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
    const unavailable = "—";

    function hardwareIcon(name) {
      const ns = "http://www.w3.org/2000/svg";
      const icon = document.createElementNS(ns, "svg");
      const use = document.createElementNS(ns, "use");
      icon.classList.add("action-icon");
      icon.setAttribute("aria-hidden", "true");
      use.setAttribute("href", "/icons.svg#" + name);
      icon.append(use);
      return icon;
    }

    function hardwareRows(id, rows) {
      const list = el(id);
      list.replaceChildren();
      for (const {name, icon, value, status, addresses} of rows) {
        const row = document.createElement("div");
        const label = document.createElement("dt");
        const reading = document.createElement("dd");
        label.append(hardwareIcon(icon), name);
        reading.append(value);
        if (status) {
          const badge = document.createElement("span");
          badge.className = "link-icon";
          badge.dataset.state = status.state;
          badge.title = status.label;
          badge.setAttribute("role", "img");
          badge.setAttribute("aria-label", status.label);
          badge.append(hardwareIcon(status.icon));
          reading.append(badge);
        }
        row.append(label, reading);
        if (addresses?.length) {
          const details = document.createElement("dd");
          details.className = "port-addresses";
          for (const address of addresses) {
            const line = document.createElement("span");
            line.textContent = address;
            details.append(line);
          }
          row.append(details);
        }
        list.append(row);
      }
    }

    subscribeWorkspace("hardware", (data) => {
      const {cpu, soc, memory, mounts = [], disks = [], network = []} = data;
      const ports = network || [];
      const volumes = mounts || [];
      const drives = disks || [];
      hardwareRows("live-system", [
        {name: "CPU", icon: "cpu", value: cpu == null ? unavailable : cpu.toFixed(1) + "%"},
        {name: "温度", icon: "thermometer", value: soc == null ? unavailable : soc.toFixed(1) + " °C"},
        {name: "可用内存", icon: "memory-stick", value: memory ?
          storageSize(memory.available) + " / " + storageSize(memory.total) : unavailable}
      ]);

      const link = {
        up: {label: "已连接", icon: "link"},
        down: {label: "无链路", icon: "unlink"},
        unknown: {label: "状态未知", icon: "circle-help"}
      };
      hardwareRows("live-network", ports.length ? ports.map((port) => ({
        name: port.name,
        icon: "ethernet-port",
        value: port.state === "up" && port.speed ? port.speed.toLocaleString() + " Mb/s" : unavailable,
        status: {...(link[port.state] || link.unknown), state: port.state},
        addresses: port.state === "up" ? port.addresses : undefined
      })) : [{name: "物理网口", icon: "ethernet-port", value: unavailable}]);
      hardwareRows("live-disks", [
        ...(drives.length ? drives.map((disk) => ({
          name: disk.name.startsWith("mmcblk") ? "eMMC" : disk.name.startsWith("nvme") ? "NVMe" : disk.name,
          icon: "hard-drive", value: storageSize(disk.size)
        })) : [{name: "磁盘", icon: "hard-drive", value: unavailable}]),
        ...volumes.map((mount) => ({name: mount.path === "/" ? "根分区可用" : mount.path,
          icon: "database", value: storageSize(mount.available) + " / " + storageSize(mount.total)}))
      ]);
      el("storage-details").hidden = !drives.length && !volumes.length;
      summaryList("live-disk-details", [
        ...drives.map((disk) => [disk.name, [disk.model, storageSize(disk.size)].filter(Boolean).join(" · ")]),
        ...volumes.map((mount) => [mount.path, [mount.source, mount.format].filter(Boolean).join(" · ")])
      ]);
      el("live-hardware-status").textContent = new Date(data.checked).toLocaleTimeString();
      el("live-hardware-status").title = "最近采样";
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
