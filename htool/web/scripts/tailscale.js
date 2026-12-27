"use strict";

if (location.pathname === "/maintenance/tailscale") {
  const find = (name) => document.getElementById("tailscale-" + name);
  const labels = {
    disabled: "已停用",
    disabling: "正在停用",
    disable_failed: "停用未完成，请重试",
    connecting: "正在连接或等待服务就绪",
    login: "等待登录",
    approval: "等待 Tailscale 管理员批准设备",
    connected: "已连接",
  };
  let status;
  let posting = false;
  let poll;
  let refreshVersion = 0;
  const buttons = ["enable", "login", "disable"];
  const errorText = (data) => data.error || "无法连接远程维护服务";

  function render() {
    for (const name of buttons) find(name).disabled = !status?.local || posting || status.busy;
    const auth = find("auth");
    if (!status) {
      auth.hidden = true;
      auth.removeAttribute("href");
      find("addresses").replaceChildren();
      find("state").textContent = "无法读取状态";
      find("login-note").hidden = true;
      return;
    }
    find("enable").disabled ||= status.enabled || status.canRetryDisable;
    find("login").disabled ||= !status.enabled || status.state === "connected";
    find("disable").disabled = !status.local || posting ||
      (!status.canCancelLogin && (status.busy || (!status.enabled && !status.canRetryDisable)));
    find("disable").textContent = status.canRetryDisable && !status.busy ? "重试停用" : "停用";
    find("state").textContent = labels[status.state] || "状态未知";
    find("local-note").hidden = status.local;
    auth.hidden = !status.loginURL || posting;
    if (status.loginURL && !posting) auth.href = status.loginURL;
    else auth.removeAttribute("href");
    const note = find("login-note");
    note.hidden = !status.local || !status.enabled || !["login", "connecting"].includes(status.state);
    if (!note.hidden) {
      note.textContent = status.loginURL
        ? "请打开授权页完成 Tailscale 登录；本页将自动更新连接状态。"
        : status.busy
          ? "正在获取授权地址，请在发起登录的本地浏览器等待。"
          : "尚无可用授权地址。请点击登录或重试，并查看下方连接诊断。";
    }
    const addresses = find("addresses");
    addresses.replaceChildren();
    for (const ip of status.addresses || []) {
      const row = document.createElement("li");
      const link = document.createElement("a");
      link.href = "https://" + (ip.includes(":") ? "[" + ip + "]" : ip);
      link.textContent = "通过 " + ip + " 访问工作台";
      row.append(link);
      addresses.append(row);
    }
  }

  async function refresh() {
    clearTimeout(poll);
    const version = ++refreshVersion;
    try {
      const response = await fetch("/api/v1/tailscale", {cache: "no-store"});
      const data = await response.json();
      if (!response.ok) throw new Error(errorText(data));
      if (!posting && version === refreshVersion) {
        status = data;
        render();
        find("result").textContent = [...new Set([data.notice, data.diagnostic].filter(Boolean))].join(" ");
      }
    } catch (error) {
      if (version === refreshVersion && !posting) {
        status = undefined;
        render();
        find("result").textContent = error.message;
      }
    } finally {
      if (version === refreshVersion && !posting) {
        poll = setTimeout(refresh, status?.busy || status?.loginURL ? 1500 : 6000);
      }
    }
  }

  async function operate(action) {
    if (!status?.local || posting || (status.busy && !(action === "disable" && status.canCancelLogin))) return;
    posting = true;
    ++refreshVersion;
    clearTimeout(poll);
    render();
    try {
      const password = await authorizeMaintenance(find(action).textContent);
      if (!password) return;
      const response = await fetch("/api/v1/tailscale/operate", {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(password)},
        body: JSON.stringify({action}),
      });
      if (!response.ok) {
        const data = await response.json();
        throw new Error(errorText(data));
      }
      // A successful submission invalidates the previous operation's authorization URL.
      status = {...status, loginURL: undefined, busy: true, enabled: action !== "disable" || status.enabled,
        state: action === "disable" ? "disabling" : "connecting", canCancelLogin: action !== "disable"};
    } catch (error) {
      find("result").textContent = error.message;
      return;
    } finally {
      posting = false;
      render();
      // Re-arm the status poll even if password verification was cancelled or failed.
      poll = setTimeout(refresh, 1500);
    }
    await refresh();
  }

  for (const action of buttons) {
    find(action).addEventListener("click", () => operate(action));
  }
  refresh();
}
