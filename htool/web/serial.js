"use strict";

if (location.pathname === "/hardware/serial") {
  const byID = (id) => document.getElementById("serial-" + id);
  const status = byID("status");
  const sendResult = byID("send-result");
  const log = byID("log");
  const entries = [];
  let socket = null;
  let connected = false;
  let closing = false;
  let pendingBytes = 0;
  let lost = 0;
  const controls = ["port", "baud", "bits", "parity", "stop"];
  const stateText = {ready: "可连接", busy: "已连接", reserved: "已保留", missing: "未识别", ambiguous: "身份冲突"};

  const clock = new Intl.DateTimeFormat(undefined, {hour: "2-digit", minute: "2-digit",
    second: "2-digit", fractionalSecondDigits: 3, hourCycle: "h23"});

  function syncControls() {
    const locked = socket !== null;
    for (const field of controls) byID(field).disabled = locked;
    byID("refresh").disabled = locked;
    byID("open").disabled = locked || !byID("port").value;
    byID("close").disabled = !locked || closing || pendingBytes > 0;
    byID("send").disabled = !connected || closing || pendingBytes > 0;
    byID("ending").disabled = byID("format").value === "hex";
    byID("export").disabled = entries.length === 0;
  }

  async function refresh(resetStatus = true) {
    try {
      const response = await fetch("/api/v1/serial/ports");
      if (response.status === 401) {
        location.replace("/login");
        return;
      }
      const data = await response.json();
      if (!response.ok) throw new Error(data.error || "串口服务暂时不可用。");
      if (socket) return;
      const previous = byID("port").value || data.config.defaultPort;
      const options = (data.ports || []).map((port) => {
        const details = port.node ? " · " + port.node : "";
        const opt = new Option(port.label + details + " · " + (stateText[port.state] || port.state), port.id);
        opt.disabled = port.state !== "ready";
        return opt;
      });
      byID("port").replaceChildren(new Option("请选择板载串口", ""), ...options);
      byID("port").value = options.some((opt) => opt.value === previous && !opt.disabled) ? previous : "";
      const optionLists = {baud: "baud", bits: "dataBits", parity: "parity", stop: "stopBits"};
      const parityNames = {none: "无", odd: "奇", even: "偶", mark: "标记 (Mark)", space: "空格 (Space)"};
      for (const [field, key] of Object.entries(optionLists)) {
        const input = byID(field);
        const old = input.value;
        const choices = data.config[key].map(String);
        input.replaceChildren(...choices.map((value) => new Option(parityNames[value] || value, value)));
        input.value = choices.includes(old) ? old : String(data.config.defaults[key]);
      }
      if (resetStatus) status.textContent = options.some((opt) => !opt.disabled) ? "请选择串口并连接。" : "暂无可连接的板载串口。";
    } catch (error) {
      status.textContent = error.message;
    }
    syncControls();
  }

  function updateCounts(message) {
    byID("tx-count").textContent = (message.txBytes || 0).toLocaleString();
    byID("rx-count").textContent = (message.rxBytes || 0).toLocaleString();
  }

  function record(message) {
    entries.push(...(message.events || []));
    lost += message.missed || 0;
    if (entries.length > 256) {
      lost += entries.length - 256;
      entries.splice(0, entries.length - 256);
    }
    updateCounts(message);
    render();
  }

  function recordedText() {
    const hex = byID("view").value === "hex";
    const decoders = {RX: new TextDecoder(), TX: new TextDecoder()};
    const lines = entries.map((entry) => {
      const bytes = Uint8Array.from(atob(entry.data), (b) => b.charCodeAt(0));
      const text = hex ? Array.from(bytes, (b) => b.toString(16).padStart(2, "0").toUpperCase()).join(" ") :
        decoders[entry.direction].decode(bytes, {stream: true});
      const time = byID("time").checked ? clock.format(entry.at) + " " : "";
      return time + entry.direction + "  " + text;
    });
    if (lost) lines.unshift("已有 " + lost + " 条较早记录不在当前缓冲区。");
    return lines.join("\n");
  }

  function render() {
    const scroll = log.scrollTop;
    log.textContent = recordedText();
    log.scrollTop = byID("pause").checked ? scroll : log.scrollHeight;
    syncControls();
  }

  function disconnectView(connection, message) {
    if (socket !== connection) return;
    socket = null;
    connected = false;
    closing = false;
    if (pendingBytes) sendResult.textContent = "连接已断开，无法确认这次发送结果。";
    pendingBytes = 0;
    connection.close();
    status.textContent = message;
    syncControls();
    refresh(false);
  }

  byID("open").addEventListener("click", () => {
    const port = byID("port").value;
    if (socket || !port) return;
    const url = new URL("/api/v1/serial/socket", location.href);
    url.protocol = "wss:";
    url.search = new URLSearchParams({port, baud: byID("baud").value, dataBits: byID("bits").value,
      parity: byID("parity").value, stopBits: byID("stop").value});
    const connection = new WebSocket(url);
    socket = connection;
    status.textContent = "正在打开串口…";
    syncControls();

    connection.onmessage = (event) => {
      if (socket !== connection) return;
      const message = JSON.parse(event.data);
      switch (message.type) {
        case "ready":
          if (closing) break;
          connected = true;
          entries.length = 0;
          lost = 0;
          sendResult.textContent = "";
          status.textContent = "串口已连接。";
          record(message);
          break;
        case "events":
          record(message);
          break;
        case "sent": {
          const written = message.written || 0;
          sendResult.textContent = message.error || (written === pendingBytes ? "已写入 " + written + " 字节。" :
            "仅写入 " + written + "/" + pendingBytes + " 字节。请核对后发送剩余部分。");
          pendingBytes = 0;
          syncControls();
          break;
        }
        case "closed":
          if (!message.error) record(message);
          disconnectView(connection, message.error || message.closeWarning || "串口已断开。");
          break;
        case "expired":
          connection.close();
          location.replace("/login");
          break;
      }
    };
    connection.onclose = () => disconnectView(connection, connected ?
      "WebSocket 已断开，请重新连接串口。" : "无法建立串口 WebSocket 连接。");
  });

  byID("close").addEventListener("click", () => {
    if (!socket || closing || pendingBytes) return;
    if (!connected || socket.readyState !== WebSocket.OPEN) {
      disconnectView(socket, connected ? "WebSocket 已断开，请重新连接串口。" : "已取消连接。");
      return;
    }
    closing = true;
    syncControls();
    status.textContent = "正在等待发送完成并断开串口…";
    socket.send("close");
  });

  function inputBytes() {
    const value = byID("input").value;
    if (byID("format").value === "hex") {
      const hex = value.replace(/\s+/g, "");
      if (!/^(?:[0-9a-fA-F]{2})+$/.test(hex)) throw new Error("HEX 需要完整的两位字节，可用空格或换行分隔。");
      return Uint8Array.from(hex.match(/../g), (part) => parseInt(part, 16));
    }
    const suffix = {none: "", cr: "\r", lf: "\n", crlf: "\r\n", lfcr: "\n\r"}[byID("ending").value];
    return new TextEncoder().encode(value + suffix);
  }

  byID("send").addEventListener("click", () => {
    if (!connected || closing || pendingBytes || socket?.readyState !== WebSocket.OPEN) return;
    try {
      const bytes = inputBytes();
      if (!bytes.length || bytes.length > 1024) throw new Error("每次发送须为 1 至 1024 字节。");
      socket.send(bytes);
      pendingBytes = bytes.length;
      syncControls();
    } catch (error) {
      sendResult.textContent = error.message;
    }
  });

  byID("refresh").addEventListener("click", () => refresh());
  for (const id of ["port", "format"]) byID(id).addEventListener("change", syncControls);
  for (const id of ["view", "time"]) byID(id).addEventListener("change", render);
  byID("clear").addEventListener("click", () => { entries.length = 0; lost = 0; render(); });
  byID("export").addEventListener("click", () => {
    const url = URL.createObjectURL(new Blob([recordedText()], {type: "text/plain;charset=utf-8"}));
    const link = document.createElement("a");
    link.href = url;
    link.download = "houzzkit-serial.txt";
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  });
  addEventListener("pagehide", () => {
    const connection = socket;
    socket = null;
    connected = closing = false;
    pendingBytes = 0;
    connection?.close();
  });
  addEventListener("pageshow", (event) => { if (event.persisted) refresh(); });
  refresh();
}
