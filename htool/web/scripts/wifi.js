"use strict";

if (window.location.pathname === "/network") {
  const get = (id) => document.getElementById("wifi-" + id);
  const endpoint = "/api/v1/network";
  const form = get("form");
  const pause = get("pause");
  const forget = get("forget");
  const scan = get("scan");
  let busy = false;
  let state = {};
  const interfaceNames = {eno2: "主网口（eno2）", eno1: "管理口（eno1）", "wl-houzzkit": "Wi-Fi"};

  async function wifiAPI(path, options) {
    const response = await fetch(endpoint + path, options);
    if (response.status === 401) window.location.replace("/login");
    const body = await response.json();
    if (!response.ok || body.error) throw new Error(body.error || "暂时无法访问网络配置");
    return body;
  }

  function canRestoreManagement() {
    return state.released || state.managementPending;
  }

  function buttons() {
    const restoring = canRestoreManagement();
    const unavailable = busy || !state.available || restoring;
    scan.disabled = unavailable;
    form.querySelector('button[type="submit"]').disabled = unavailable;
    pause.disabled = unavailable || !state.ssid;
    forget.disabled = unavailable || !state.ssid;
    get("failover").disabled = busy || restoring;
    get("management").disabled = busy || !state.available || !restoring &&
      (state.state === "COMPLETED" || (state.links?.["wl-houzzkit"] || []).length > 0);
    get("management-label").textContent = restoring ? "恢复管理" : "临时释放";
    get("management").querySelector("use").setAttribute("href", "/icons.svg#" + (restoring ? "plug" : "unplug"));
    get("management-note").textContent = state.managementPending
      ? "Wi-Fi 操作尚未收尾，请点击恢复管理。"
      : state.released
      ? "板载 Wi-Fi 已临时释放。恢复前请结束其他程序对网卡的使用。"
      : "请通过有线 IP 打开工作台，并先断开 Wi-Fi。";
    get("failover").textContent = state.failover ? "关闭主动探测" : "开启主动探测";
    get("failover").setAttribute("aria-pressed", String(Boolean(state.failover)));
    const pauseLabel = state.paused ? "重新连接" : "断开";
    pause.title = pauseLabel;
    pause.setAttribute("aria-label", pauseLabel);
    pause.querySelector("use").setAttribute("href", "/icons.svg#" + (state.paused ? "plug" : "unplug"));
  }

  function setRows(list, rows) {
    const signature = JSON.stringify(rows);
    if (list.dataset.snapshot === signature) return;
    list.dataset.snapshot = signature;
    const fragment = document.createDocumentFragment();
    for (const [label, value, icon] of rows) {
      const row = document.createElement("div");
      const term = document.createElement("dt");
      const description = document.createElement("dd");
      if (icon) {
        const ns = "http://www.w3.org/2000/svg";
        const svg = document.createElementNS(ns, "svg");
        svg.classList.add("action-icon");
        svg.setAttribute("aria-hidden", "true");
        const use = document.createElementNS(ns, "use");
        use.setAttribute("href", "/icons.svg#" + icon);
        svg.append(use);
        term.append(svg);
      }
      term.append(label);
      description.textContent = value;
      row.append(term, description);
      fragment.append(row);
    }
    list.replaceChildren(fragment);
  }

  function render(snapshot) {
    state = snapshot;
    const devices = ["eno2", "eno1", "wl-houzzkit"];
    setRows(get("links"), devices.map((name) => [
      interfaceNames[name], (state.links[name] || []).join(" · ") || "无 IP",
      name === "wl-houzzkit" ? "radio" : "ethernet-port",
    ]));
    setRows(get("routes"), [["IPv4 出口", state.ipv4], ["IPv6 出口", state.ipv6]].map(([label, name]) => [
      label, interfaceNames[name] || name || "无路由",
    ]));
    const states = {COMPLETED: "已关联", SCANNING: "正在扫描", ASSOCIATING: "正在关联", DISCONNECTED: "未连接", INACTIVE: "未连接"};
    const status = state.managementPending ? "管理状态待恢复" : state.released ? "已临时释放" :
      state.available ? state.paused ? "已暂停" : states[state.state] || "正在等待连接" : "未发现板载 Wi-Fi";
    get("status").textContent = [status, state.ssid && state.ssid, state.signal && state.signal + " dBm", state.operation].filter(Boolean).join(" · ");

    get("diagnostics").hidden = !state.failover;
    if (state.failover) {
      const labels = {reachable: "可达", no_route: "无路由", checking: "检测中", unconfirmed: "未确认连通"};
      const report = state.diagnostics || {};
      setRows(get("probes"), devices.map((name) => [
        interfaceNames[name], [4, 6].map((family) => {
          const details = report[family];
          return "IPv" + family + " " + (details?.error ? "读取失败" : labels[details?.links?.[name]] || "检测中");
        }).join(" · "),
      ]));
      const changes = Object.values(report).filter((item) => item.last_change)
        .sort((a, b) => b.last_change.localeCompare(a.last_change));
      const latest = changes[0];
      const reasons = {preferred_failed: "首选出口探测失败", preferred_restored: "首选出口已恢复", route_lost: "备用出口路由已撤销"};
      get("last-change").textContent = latest
        ? "上次切换 · " + new Date(latest.last_change).toLocaleTimeString() + " · " + (reasons[latest.reason] || "路由变化") +
          (latest.selected ? " · " + (interfaceNames[latest.selected] || latest.selected) : "")
        : "暂无切换记录";
    }
    buttons();
  }

  async function action(operation) {
    if (busy) return;
    busy = true;
    buttons();
    get("action-status").textContent = "正在处理…";
    try {
      await operation();
      get("action-status").textContent = "操作完成";
    } catch (err) {
      get("action-status").textContent = err.message;
    } finally {
      busy = false;
      buttons();
    }
  }

  scan.addEventListener("click", () => action(async () => {
    const {networks} = await wifiAPI("/scan", {method: "POST"});
    const options = new Map();
    for (const {ssid, security, signal} of networks.sort((a, b) => b.signal - a.signal)) {
      const key = JSON.stringify([ssid, security]);
      const mode = security === "wpa3" ? "WPA3" : "WPA2";
      if (!options.has(key)) options.set(key, new Option(ssid + " · " + mode + " · " + signal + " dBm", key));
    }
    get("networks").replaceChildren(new Option("手动输入", ""), ...options.values());
  }));

  get("networks").addEventListener("change", ({target}) => {
    if (target.value) {
      [get("ssid").value, get("security").value] = JSON.parse(target.value);
      get("hidden").checked = false;
    }
  });

  async function configure(payload, after) {
    if (busy || document.getElementById("maintenance-auth").open) return;
    const prompts = {
      connect: "保存并连接 Wi-Fi。切换无线网络可能结束当前会话。",
      pause: "断开 Wi-Fi 可能结束当前会话。",
      resume: "重新连接已保存的 Wi-Fi。",
      forget: "删除已保存的 Wi-Fi 网络和密码。",
      failover: "更改外网故障切换策略。",
      "release-management": "临时释放板载 Wi-Fi。释放期间暂停无线配网与备用连接。",
      "restore-management": "恢复固件对板载 Wi-Fi 的管理。",
      export: payload.enabled ? "导出含明文 Wi-Fi 密码的配置。" : "导出 Wi-Fi 配置。",
    };
    const secret = await authorizeMaintenance(prompts[payload.action]);
    if (!secret) return;
    if (payload.action === "connect") get("password").value = "";
    action(async () => {
      try {
        const reply = await wifiAPI("/configure", {
          method: "POST",
          headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(secret)},
          body: JSON.stringify(payload),
        });
        if (after) await after(reply);
      } finally {
        if (payload.action === "release-management" || payload.action === "restore-management") {
          try { render(await wifiAPI("")); } catch { /* keep the last known state until the next update */ }
        }
      }
    });
  }

  form.addEventListener("submit", (event) => {
    event.preventDefault();
    configure({action: "connect", ssid: get("ssid").value, security: get("security").value, password: get("password").value, hidden: get("hidden").checked});
  });
  pause.addEventListener("click", () => {
    configure({action: state.paused ? "resume" : "pause"});
  });
  forget.addEventListener("click", () => {
    configure({action: "forget"});
  });
  get("export").addEventListener("click", () => {
    const enabled = get("include-password").checked;
    configure({action: "export", enabled}, (backup) => {
      const url = URL.createObjectURL(new Blob([JSON.stringify(backup, null, 2)], {type: "application/json"}));
      const link = document.createElement("a");
      link.href = url;
      link.download = "houzzkit-wifi.json";
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    });
  });
  get("import").addEventListener("change", async ({target}) => {
    const [file] = target.files;
    target.value = "";
    if (!file) return;
    try {
      if (file.size > 8192) throw new Error();
      const backup = JSON.parse(await file.text());
      const wifi = backup.wifi;
      if (backup.version !== 1 || !wifi || typeof wifi.ssid !== "string" || !wifi.ssid ||
          !["wpa2", "wpa3"].includes(wifi.security)) throw new Error();
      get("ssid").value = wifi.ssid;
      get("security").value = wifi.security;
      get("hidden").checked = wifi.hidden === true;
      get("password").value = typeof wifi.password === "string" ? wifi.password : "";
      get("action-status").textContent = "备份已读入。检查配置后，输入管理员密码并保存连接。";
    } catch {
      get("action-status").textContent = "无法读取此 Wi-Fi 配置备份";
    }
  });
  get("failover").addEventListener("click", () => configure({action: "failover", enabled: !state.failover}));
  get("management").addEventListener("click", () => {
    configure({action: canRestoreManagement() ? "restore-management" : "release-management"});
  });
  buttons();
  subscribeWorkspace("network", render, (error) => { if (error) get("status").textContent = error; });
}
