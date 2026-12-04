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
  function setText(node, value) {
    if (node.textContent !== value) node.textContent = value;
  }

  function summaryList(id, rows) {
    const list = el(id);
    const signature = JSON.stringify(rows);
    if (list.dataset.snapshot === signature) return;
    list.dataset.snapshot = signature;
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

    function hardwareRow(name, icon, status, addresses) {
      const row = document.createElement("div");
      const label = document.createElement("dt");
      const reading = document.createElement("dd");
      const value = document.createElement("span");
      value.dataset.reading = "";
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
      if (status?.state === "up") {
        const details = document.createElement("dd");
        details.className = "port-addresses";
        const traffic = document.createElement("span");
        traffic.dataset.traffic = "";
        details.append(traffic);
        for (const address of addresses || []) {
          const line = document.createElement("span");
          line.textContent = address;
          details.append(line);
        }
        row.append(details);
      }
      return row;
    }

    function hardwareRows(id, rows) {
      const list = el(id);
      for (const [index, {name, icon, value, status, addresses, traffic}] of rows.entries()) {
        const layout = JSON.stringify([name, icon, status, addresses]);
        let row = list.children[index];
        if (row?.dataset.layout !== layout) {
          const replacement = hardwareRow(name, icon, status, addresses);
          replacement.dataset.layout = layout;
          if (row) row.replaceWith(replacement);
          else list.append(replacement);
          row = replacement;
        }
        setText(row.querySelector("[data-reading]"), value);
        if (traffic) setText(row.querySelector("[data-traffic]"), traffic);
      }
      while (list.children.length > rows.length) list.lastElementChild.remove();
    }

    function formatBitRate(bits) {
      const units = ["b/s", "kb/s", "Mb/s", "Gb/s"];
      let unit = 0;
      while (bits >= 1000 && unit < units.length - 1) {
        bits /= 1000;
        unit++;
      }
      return bits.toLocaleString(undefined, {maximumFractionDigits: unit === 0 ? 0 : 1}) + " " + units[unit];
    }

    subscribeWorkspace("hardware", (data) => {
      const {cpu, soc, memory, mounts = [], disks = [], network = []} = data;
      const ports = network || [];
      const volumes = mounts || [];
      const drives = disks || [];
      const root = volumes.find(({path}) => path === "/");
      const separateVolumes = volumes.filter((mount) =>
        mount.path !== "/userdata" || !root?.source || mount.source !== root.source || mount.format !== root.format);
      hardwareRows("live-system", [
        {name: "CPU", icon: "cpu", value: cpu == null ? unavailable : cpu.toFixed(1) + "%"},
        {name: "SoC 温度", icon: "thermometer", value: soc == null ? unavailable : soc.toFixed(1) + " °C"},
        {name: "可用内存", icon: "memory-stick", value: memory ?
          formatByteSize(memory.available) + " / " + formatByteSize(memory.total) : unavailable}
      ]);

      const link = {
        up: {label: "已连接", icon: "link"},
        down: {label: "无链路", icon: "unlink"},
        unknown: {label: "状态未知", icon: "circle-help"}
      };
      hardwareRows("live-network", ports.length ? ports.map((port) => ({
        name: port.name,
        icon: "ethernet-port",
        value: port.state === "up" && port.speed ? "协商 " + formatBitRate(port.speed * 1e6) : unavailable,
        status: {...(link[port.state] || link.unknown), state: port.state},
        addresses: port.state === "up" ? port.addresses : undefined,
        traffic: port.state === "up" ? (port.traffic ?
          "接收 " + formatBitRate(port.traffic.rxBytesPerSecond * 8) + " · 发送 " + formatBitRate(port.traffic.txBytesPerSecond * 8) :
          "等待流量采样") : ""
      })) : [{name: "物理网口", icon: "ethernet-port", value: unavailable}]);
      hardwareRows("live-disks", [
        ...(drives.length ? drives.map((disk) => ({
          name: disk.name.startsWith("mmcblk") ? "eMMC" : disk.name.startsWith("nvme") ? "NVMe" : disk.name,
          icon: disk.name.startsWith("mmcblk") ? "emmc-chip" : "hard-drive", value: formatByteSize(disk.size)
        })) : [{name: "磁盘", icon: "hard-drive", value: unavailable}]),
        ...separateVolumes.map((mount) => ({name: mount.path === "/" ? "根分区可用" : mount.path,
          icon: "database", value: formatByteSize(mount.available) + " / " + formatByteSize(mount.total)}))
      ]);
      const hideDetails = !drives.length && !volumes.length;
      if (el("storage-details").hidden !== hideDetails) el("storage-details").hidden = hideDetails;
      summaryList("live-disk-details", [
        ...drives.map((disk) => [disk.name, [disk.model, formatByteSize(disk.size)].filter(Boolean).join(" · ")]),
        ...volumes.map((mount) => [mount.path, [mount.source, mount.format].filter(Boolean).join(" · ")])
      ]);
      setText(el("live-hardware-status"), "实时");
      el("live-hardware-status").title = "最近采样 " + new Date(data.checked).toLocaleTimeString();
    }, (error) => {
      if (!error) return;
      setText(el("live-hardware-status"), error);
      el("live-hardware-status").removeAttribute("title");
    });
  }

  if (location.pathname !== "/apps") return;
  const list = el("container-list");
  const template = el("container-card");
  const dialog = el("container-log-dialog");
  const refresh = el("container-log-read");
  const records = el("container-log-records");
  const logStatus = el("container-log-status");
  const cards = new Map();
  const states = {running: "运行中", exited: "已停止", paused: "已暂停", created: "已创建",
    restarting: "重启中", removing: "删除中", dead: "异常"};
  let selected = "";
  let reading;

  function closeLogRequest() {
    reading?.abort();
    reading = undefined;
  }

  async function loadLogs() {
    if (!cards.has(selected) || reading) return;
    const controller = new AbortController();
    reading = controller;
    refresh.disabled = true;
    setText(logStatus, "正在读取容器日志…");
    try {
      const response = await fetch("/api/v1/containers/logs?id=" + encodeURIComponent(selected), {signal: controller.signal});
      if (response.status === 401) {
        location.replace("/login");
        return;
      }
      const reply = await response.json();
      if (!response.ok) throw new Error(reply.error || "容器日志暂时不可用。");
      if (reading !== controller) return;
      setText(records, reply.text);
      setText(logStatus, reply.truncated ? "仅显示最近的部分日志。" : reply.text ? "" : "该容器没有可读取的日志。");
    } catch (error) {
      if (reading === controller) setText(logStatus, error.message);
    } finally {
      if (reading === controller) {
        reading = undefined;
        refresh.disabled = !cards.has(selected);
      }
    }
  }

  function openLogs(id, name) {
    selected = id;
    setText(el("container-log-name"), name);
    setText(records, "");
    dialog.showModal();
    loadLogs();
  }

  subscribeWorkspace("containers", (containers) => {
    const present = new Set();
    for (const item of containers) {
      present.add(item.ID);
      let card = cards.get(item.ID);
      if (!card) {
        card = template.content.firstElementChild.cloneNode(true);
        card.querySelector("button").addEventListener("click", () => openLogs(item.ID, card.querySelector("h2").textContent));
        cards.set(item.ID, card);
        list.append(card);
      }
      const name = item.Names || item.ID.slice(0, 12);
      const state = card.querySelector(".container-state");
      setText(card.querySelector("h2"), name);
      setText(card.querySelector(".container-image"), item.Image || "—");
      setText(card.querySelector(".container-runtime"), item.Status || "");
      if (state.dataset.state !== item.State) state.dataset.state = item.State || "";
      setText(state, states[item.State] || item.State || "状态未知");
      card.querySelector("button").setAttribute("aria-label", "查看 " + name + " 的日志");
    }
    for (const [id, card] of cards) {
      if (present.has(id)) continue;
      card.remove();
      cards.delete(id);
    }
    if (dialog.open && !cards.has(selected)) {
      closeLogRequest();
      refresh.disabled = true;
      setText(logStatus, "容器已移除。");
    }
    setText(el("container-live-status"), containers.length ? "" : "暂无 Docker 容器。");
  }, (error) => { if (error) setText(el("container-live-status"), error); });

  refresh.addEventListener("click", loadLogs);
  dialog.addEventListener("close", () => {
    closeLogRequest();
    selected = "";
  });
})();
