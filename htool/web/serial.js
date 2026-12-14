"use strict";

if (location.pathname === "/hardware/serial") {
  const byID = (id) => document.getElementById("serial-" + id);
  const workspace = byID("workspace");
  const status = byID("status");
  const sendResult = byID("send-result");
  const recordStatus = byID("record-status");
  const log = byID("log");
  const logRows = byID("log-entries");
  const input = byID("input");
  const follow = byID("follow");
  const entries = [];
  const capacityKey = "houzzkit.serial.capacity";
  const historyKey = "houzzkit.serial.history";
  const endings = {none: "", cr: "\r", lf: "\n", crlf: "\r\n", lfcr: "\n\r"};
  const recordingLimit = 8 * 1024 * 1024;
  const portControls = ["port", "baud", "bits", "parity", "stop"];
  const stateText = {ready: "可连接", busy: "已连接", reserved: "已保留", missing: "未识别", ambiguous: "身份冲突"};
  const clock = new Intl.DateTimeFormat(undefined, {
    hour: "2-digit", minute: "2-digit", second: "2-digit", fractionalSecondDigits: 3, hourCycle: "h23",
  });
  const viewButtons = [...workspace.querySelectorAll("[data-serial-view]")];
  let capacity = 256;
  let history = [];
  let view = "text";
  let decoders = streamDecoders();
  let socket = null;
  let connected = false;
  let closing = false;
  let pending = null;
  let lost = 0;
  let logPort = "";
  let recording = null;
  let downloadedRecording = null;
  let fullscreenPending = false;
  let refreshRequest = 0;

  try {
    const saved = Number(localStorage.getItem(capacityKey));
    if (validCapacity(saved)) capacity = saved;
    const savedHistory = JSON.parse(localStorage.getItem(historyKey) || "[]");
    if (Array.isArray(savedHistory)) {
      history = savedHistory.filter((command) =>
        command && typeof command.value === "string" && command.value.length <= 4096 &&
        (command.format === "text" || command.format === "hex") &&
        Object.hasOwn(endings, command.ending) && typeof command.port === "string" &&
        command.port.length <= 100).slice(0, 10);
    }
  } catch {
    // Browser storage can be disabled. The current page still works.
  }
  byID("capacity").value = capacity;

  function save(key, value) {
    try { localStorage.setItem(key, value); } catch { /* Keep the in-memory value. */ }
  }

  function validCapacity(value) {
    return Number.isInteger(value) && value >= 100 && value <= 10000;
  }

  function streamDecoders() {
    return {RX: new TextDecoder(), TX: new TextDecoder()};
  }

  function updateParameters() {
    const speed = byID("baud").value;
    const parity = {none: "N", odd: "O", even: "E", mark: "M", space: "S"}[byID("parity").value];
    byID("parameters").textContent = speed && parity
      ? speed + " · " + byID("bits").value + parity + byID("stop").value : "连接参数";
  }

  function syncControls() {
    const locked = socket !== null;
    for (const field of portControls) byID(field).disabled = locked;
    byID("refresh").disabled = locked;
    byID("open").hidden = locked;
    byID("open").disabled = locked || !byID("port").value;
    byID("close").hidden = !locked;
    byID("close").disabled = closing || pending !== null;
    const hex = byID("format").value === "hex";
    byID("send").disabled = !connected || closing || pending !== null || (!input.value && (hex || byID("ending").value === "none"));
    byID("ending").hidden = hex;
    byID("ending").disabled = hex;
    byID("state").dataset.connected = String(connected && !closing);
    byID("state").textContent = closing ? "正在断开" : connected ? "已连接" : locked ? "正在连接" : "未连接";
    byID("export").disabled = entries.length === 0 && lost === 0;
    byID("latest").hidden = follow.checked || log.scrollHeight <= log.clientHeight;
    syncRecorder();
  }

  async function refresh(resetStatus = true) {
    const request = ++refreshRequest;
    try {
      const response = await fetch("/api/v1/serial/ports");
      if (request !== refreshRequest) return;
      if (response.status === 401) {
        location.replace("/login");
        return;
      }
      const data = await response.json();
      if (request !== refreshRequest || socket) return;
      if (!response.ok) throw new Error(data.error || "串口服务暂时不可用。");
      const previous = byID("port").value || data.config.defaultPort;
      const options = (data.ports || []).map((port) => {
        const details = port.node ? " · " + port.node : "";
        const suffix = port.state === "ready" ? "" : " · " + (stateText[port.state] || port.state);
        const option = new Option(port.label + details + suffix, port.id);
        option.dataset.label = port.label;
        option.disabled = port.state !== "ready";
        return option;
      });
      byID("port").replaceChildren(new Option("选择串口", ""), ...options);
      byID("port").value = options.some((option) => option.value === previous && !option.disabled) ? previous : "";
      const optionLists = {baud: "baud", bits: "dataBits", parity: "parity", stop: "stopBits"};
      const parityNames = {none: "无", odd: "奇", even: "偶", mark: "标记 (Mark)", space: "空格 (Space)"};
      for (const [field, key] of Object.entries(optionLists)) {
        const control = byID(field);
        const old = control.value;
        const choices = data.config[key].map(String);
        control.replaceChildren(...choices.map((value) => new Option(parityNames[value] || value, value)));
        control.value = choices.includes(old) ? old : String(data.config.defaults[key]);
      }
      updateParameters();
      if (resetStatus) status.textContent = options.some((option) => !option.disabled) ? "" : "暂无可连接的板载串口。";
    } catch (error) {
      if (request !== refreshRequest || socket) return;
      status.textContent = error.message;
    }
    syncControls();
  }

  function updateCounts(message) {
    byID("tx-count").textContent = (message.txBytes || 0).toLocaleString();
    byID("rx-count").textContent = (message.rxBytes || 0).toLocaleString();
  }

  function eventText(entry, mode, streams) {
    const bytes = Uint8Array.from(atob(entry.data), (byte) => byte.charCodeAt(0));
    return mode === "hex" ? Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0").toUpperCase()).join(" ") :
      streams[entry.direction].decode(bytes, {stream: true});
  }

  function logRow(entry) {
    const row = document.createElement("div");
    row.className = "serial-log-row";
    row.dataset.direction = entry.direction;
    if (entry.gapBefore) decoders = streamDecoders();
    const time = document.createElement("time");
    time.textContent = clock.format(entry.at);
    const direction = document.createElement("b");
    direction.textContent = entry.direction;
    const payload = document.createElement("code");
    payload.textContent = eventText(entry, view, decoders);
    row.append(time, direction, payload);
    return row;
  }

  function scrollLatest() {
    if (follow.checked) log.scrollTop = log.scrollHeight;
    syncControls();
  }

  function renderLogNote() {
    const note = byID("log-note");
    note.textContent = lost ? "已有 " + lost.toLocaleString() + " 条记录不在当前缓存中。" : "";
    note.hidden = !lost;
  }

  function trimCache() {
    const removed = entries.length - capacity;
    if (removed <= 0) return;
    const first = logRows.firstElementChild;
    const next = logRows.children[removed];
    const removedHeight = next.offsetTop - first.offsetTop;
    const scroll = log.scrollTop;
    lost += removed;
    entries.splice(0, removed);
    for (let i = 0; i < removed; i++) logRows.firstElementChild.remove();
    if (!follow.checked) log.scrollTop = Math.max(0, scroll - removedHeight);
  }

  function resetLog() {
    entries.length = 0;
    lost = 0;
    decoders = streamDecoders();
    logRows.replaceChildren();
    renderLogNote();
    scrollLatest();
  }

  function record(message) {
    const events = message.events || [];
    const missed = message.missed || 0;
    captureEvents(events, missed);
    if (missed) {
      lost += missed;
      decoders = streamDecoders();
      if (events.length) events[0] = {...events[0], gapBefore: missed};
    }
    entries.push(...events);
    const batch = document.createDocumentFragment();
    for (const entry of events) batch.append(logRow(entry));
    logRows.append(batch);
    trimCache();
    renderLogNote();
    updateCounts(message);
    scrollLatest();
  }

  function disconnectView(connection, message) {
    if (socket !== connection) return;
    socket = null;
    connected = false;
    closing = false;
    if (pending) sendResult.textContent = "连接已断开，无法确认这次发送结果。";
    pending = null;
    if (recording?.active) endRecording("连接已断开");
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
    status.textContent = "";
    byID("parameters").closest("details").open = false;
    syncControls();

    connection.onmessage = (event) => {
      if (socket !== connection) return;
      const message = JSON.parse(event.data);
      switch (message.type) {
        case "ready":
          if (closing) break;
          connected = true;
          logPort = currentPort();
          sendResult.textContent = "";
          resetLog();
          record(message);
          break;
        case "events":
          record(message);
          break;
        case "sent": {
          if (!pending) break;
          const written = message.written || 0;
          if (!message.error && written === pending.bytes) remember(pending.command);
          sendResult.textContent = message.error || (written === pending.bytes ? "已写入 " + written + " 字节。" :
            "仅写入 " + written + "/" + pending.bytes + " 字节。请核对后发送剩余部分。");
          pending = null;
          syncControls();
          break;
        }
        case "record-stopped": {
          const stopping = recording?.stopping;
          if (!message.error) record(message);
          if (stopping) {
            if (message.error) endRecording("未收到最后一批串口数据");
            else finishRecordingDownload();
          }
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
    if (!socket || closing || pending) return;
    if (!connected || socket.readyState !== WebSocket.OPEN) {
      disconnectView(socket, connected ? "WebSocket 已断开，请重新连接串口。" : "已取消连接。");
      return;
    }
    closing = true;
    syncControls();
    status.textContent = "正在等待串口发完数据。";
    socket.send("close");
  });

  function currentPort() {
    const option = byID("port").selectedOptions[0];
    return option?.dataset.label || byID("port").value;
  }

  function inputBytes(command) {
    if (command.format === "hex") {
      const hex = command.value.replace(/\s+/g, "");
      if (!/^(?:[0-9a-fA-F]{2})+$/.test(hex)) throw new Error("HEX 需要完整的两位字节，可用空格或换行分隔。");
      return Uint8Array.from(hex.match(/../g), (part) => parseInt(part, 16));
    }
    return new TextEncoder().encode(command.value + endings[command.ending]);
  }

  function send() {
    if (!connected || closing || pending || socket?.readyState !== WebSocket.OPEN) return;
    const format = byID("format").value;
    const command = {value: input.value, format, ending: format === "hex" ? "none" : byID("ending").value, port: currentPort()};
    try {
      const bytes = inputBytes(command);
      if (!bytes.length || bytes.length > 1024) throw new Error("每次发送须为 1 至 1024 字节。");
      socket.send(bytes);
      pending = {bytes: bytes.length, command};
      sendResult.textContent = "";
      syncControls();
    } catch (error) {
      sendResult.textContent = error.message;
    }
  }

  function remember(command) {
    const key = (item) => item.format === "hex" ? item.value.replace(/\s+/g, "").toUpperCase() : item.value;
    history = [command, ...history.filter((item) =>
      item.format !== command.format || item.ending !== command.ending || key(item) !== key(command))].slice(0, 10);
    save(historyKey, JSON.stringify(history));
    renderHistory();
  }

  function renderHistory() {
    const list = byID("history-items");
    byID("history-count").textContent = history.length + " / 10";
    byID("history-clear").disabled = history.length === 0;
    list.replaceChildren();
    if (!history.length) {
      const empty = document.createElement("p");
      empty.className = "note";
      empty.textContent = "暂无已发送指令。";
      list.append(empty);
      return;
    }
    for (const command of history) {
      const button = document.createElement("button");
      button.type = "button";
      button.className = "action-button serial-button";
      const value = document.createElement("code");
      value.textContent = command.value || "仅发送换行";
      const content = document.createElement("small");
      const format = command.format === "hex" ? "HEX" : "文本";
      content.textContent = [format, command.ending === "none" ? "" : command.ending.toUpperCase(), command.port].filter(Boolean).join(" · ");
      button.append(value, content);
      button.addEventListener("click", () => {
        input.value = command.value;
        byID("format").value = command.format;
        byID("ending").value = command.ending;
        list.closest("details").open = false;
        syncControls();
        input.focus({preventScroll: true});
      });
      list.append(button);
    }
  }

  function downloadLog(rows, missing, session, start, type, reason) {
    const display = view === "hex" ? "HEX" : "文本";
    const time = new Date(start).toISOString();
    const chunks = ["HOUZZkit 串口助手 · " + session + " · " + display + "\n" +
      (type === "recording" ? "录制开始：" : "导出时间：") + time + "\n"];
    if (reason) chunks.push("录制结束：" + reason + "\n");
    let streams = streamDecoders();
    if (missing) chunks.push("已有 " + missing + " 条记录不在当前缓存中。\n");
    for (const row of rows) {
      if (row.missed || row.gapBefore) {
        chunks.push("接收缓冲区中缺少 " + (row.missed || row.gapBefore) + " 条记录。\n");
        streams = streamDecoders();
      }
      if (row.data) chunks.push(clock.format(row.at) + " " + row.direction + "  " + eventText(row, view, streams) + "\n");
    }
    if (!rows.length && !missing) chunks.push("本次录制没有收发事件。\n");
    const file = URL.createObjectURL(new Blob(chunks, {type: "text/plain;charset=utf-8"}));
    const link = document.createElement("a");
    const portName = session.replace(/[^\p{L}\p{N}_-]+/gu, "-");
    link.href = file;
    link.download = "houzzkit-serial-" + portName + "-" + time.replace(/[:.]/g, "-") + "-" + type + ".txt";
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(file), 1000);
  }

  function syncRecorder() {
    const control = byID("record");
    const active = Boolean(recording?.active);
    const stopping = Boolean(recording?.stopping);
    const label = stopping ? "正在收集最后的记录" : active ? "停止并下载" : recording ? "下载录制" : "录制";
    control.disabled = stopping || (closing && active) || (!connected && !recording);
    byID("record-retry").hidden = !downloadedRecording;
    control.title = label;
    control.setAttribute("aria-label", label);
    control.setAttribute("aria-pressed", String(active));
    control.querySelector("use").setAttribute("href", "/icons.svg#" + (active ? "serial-stop-record" : recording ? "download" : "serial-record"));
    control.querySelector("span").textContent = label;
  }

  function endRecording(reason) {
    recording.active = false;
    recording.stopping = false;
    recording.reason = reason;
    recordStatus.textContent = reason + "，录制已停止，可下载。";
    syncRecorder();
  }

  function captureEvents(events, missed) {
    if (!recording?.active) return;
    if (missed) {
      if (recording.size + 32 > recordingLimit) {
        endRecording("已达到录制容量上限");
        return;
      }
      recording.rows.push({missed});
      recording.size += 32;
    }
    for (const entry of events) {
      const size = entry.data.length + 128;
      if (recording.size + size > recordingLimit) {
        endRecording("已达到录制容量上限");
        return;
      }
      recording.rows.push(entry);
      recording.size += size;
    }
  }

  function downloadRecording(item) {
    downloadLog(item.rows, 0, item.port, item.start, "recording", item.reason);
  }

  function finishRecordingDownload() {
    recording.active = false;
    recording.stopping = false;
    downloadedRecording = recording;
    recording = null;
    downloadRecording(downloadedRecording);
    recordStatus.textContent = "已请求下载录制日志。";
    syncRecorder();
  }

  byID("record").addEventListener("click", () => {
    if (recording?.active) {
      if (recording.stopping || closing) return;
      if (socket?.readyState !== WebSocket.OPEN) {
        endRecording("连接已断开");
        return;
      }
      recording.stopping = true;
      recordStatus.textContent = "正在收集最后的串口记录。";
      syncRecorder();
      socket.send("record-stop");
    } else if (recording) {
      finishRecordingDownload();
    } else if (connected) {
      downloadedRecording = null;
      recording = {active: true, rows: [], size: 0, start: Date.now(), port: currentPort()};
      recordStatus.textContent = "正在录制收发记录。";
      syncRecorder();
    }
  });
  byID("record-retry").addEventListener("click", () => {
    if (downloadedRecording) downloadRecording(downloadedRecording);
  });
  byID("export").addEventListener("click", () => downloadLog(entries, lost, logPort || "serial", Date.now(), "buffer"));

  byID("capacity").addEventListener("change", () => {
    const field = byID("capacity");
    if (!validCapacity(field.valueAsNumber)) {
      field.value = capacity;
      byID("capacity-note").textContent = "请输入 100–10,000 之间的整数，当前保留 " + capacity + " 条。";
      return;
    }
    capacity = field.valueAsNumber;
    save(capacityKey, String(capacity));
    byID("capacity-note").textContent = "100–10,000 条，缓存满时移除最早的记录。";
    trimCache();
    renderLogNote();
    scrollLatest();
  });

  viewButtons.forEach((button) => button.addEventListener("click", () => {
    if (view === button.dataset.serialView) return;
    view = button.dataset.serialView;
    for (const item of viewButtons) item.setAttribute("aria-pressed", String(item === button));
    const scroll = log.scrollTop;
    decoders = streamDecoders();
    logRows.replaceChildren(...entries.map(logRow));
    log.scrollTop = scroll;
    scrollLatest();
  }));

  function syncFullscreen() {
    const active = document.fullscreenElement === workspace || workspace.classList.contains("serial-expanded");
    const button = byID("fullscreen");
    const label = active ? "退出全屏" : "全屏";
    button.title = label;
    button.setAttribute("aria-label", label);
    button.setAttribute("aria-pressed", String(active));
    button.querySelector("span").textContent = label;
    button.querySelector("use").setAttribute("href", "/icons.svg#" + (active ? "minimize" : "maximize"));
  }

  byID("fullscreen").addEventListener("click", async () => {
    if (fullscreenPending) return;
    for (const panel of workspace.querySelectorAll("details[open]")) panel.open = false;
    fullscreenPending = true;
    try {
      if (document.fullscreenElement === workspace) {
        await document.exitFullscreen();
      } else if (!workspace.classList.contains("serial-expanded")) {
        if (workspace.requestFullscreen) await workspace.requestFullscreen();
        else workspace.classList.add("serial-expanded");
      } else {
        workspace.classList.remove("serial-expanded");
      }
    } catch {
      if (!document.fullscreenElement) workspace.classList.add("serial-expanded");
    } finally {
      fullscreenPending = false;
      syncFullscreen();
      scrollLatest();
    }
  });
  document.addEventListener("fullscreenchange", () => { syncFullscreen(); scrollLatest(); });
  document.addEventListener("click", (event) => {
    for (const panel of workspace.querySelectorAll("details[open]")) {
      if (!panel.contains(event.target)) panel.open = false;
    }
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape") return;
    const open = workspace.querySelector("details[open]");
    if (open) {
      open.open = false;
      open.querySelector("summary").focus();
    } else if (workspace.classList.contains("serial-expanded")) {
      workspace.classList.remove("serial-expanded");
      syncFullscreen();
      byID("fullscreen").focus();
    }
  });

  byID("send").addEventListener("click", send);
  input.addEventListener("input", syncControls);
  input.addEventListener("keydown", (event) => {
    if (event.key === "Enter" && (event.ctrlKey || event.metaKey) && !event.isComposing && !event.repeat) {
      event.preventDefault();
      send();
    }
  });
  byID("history-clear").addEventListener("click", () => {
    history = [];
    save(historyKey, "[]");
    renderHistory();
  });
  byID("refresh").addEventListener("click", () => refresh());
  for (const id of portControls) byID(id).addEventListener("change", () => {
    updateParameters();
    syncControls();
  });
  for (const id of ["format", "ending"]) byID(id).addEventListener("change", syncControls);
  function toggleTime() {
    log.classList.toggle("serial-with-time", byID("time").checked);
    scrollLatest();
  }
  byID("time").addEventListener("change", toggleTime);
  log.addEventListener("scroll", () => {
    const atEnd = log.scrollHeight - log.scrollTop - log.clientHeight < 8;
    // The browser can fire a scroll event for a clamped position after
    // older entries are removed. Keep a deliberate pause until resumed.
    if (!atEnd && follow.checked) follow.checked = false;
    syncControls();
  });
  follow.addEventListener("change", scrollLatest);
  byID("latest").addEventListener("click", () => {
    follow.checked = true;
    scrollLatest();
    log.focus({preventScroll: true});
  });
  for (const id of ["clear", "clear-mobile"]) byID(id).addEventListener("click", resetLog);
  addEventListener("pagehide", () => {
    const connection = socket;
    socket = null;
    connected = closing = false;
    pending = null;
    if (recording?.active) endRecording("串口会话已结束");
    connection?.close();
  });
  addEventListener("pageshow", (event) => {
    if (event.persisted) {
      syncControls();
      refresh();
    }
  });

  renderHistory();
  toggleTime();
  syncControls();
  refresh();
}
