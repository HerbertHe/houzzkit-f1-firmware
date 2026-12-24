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
  const buttons = ["enable", "login", "disable"];
  const errorText = (data) => data.error || "无法连接远程维护服务";

  function render() {
    for (const name of buttons) find(name).disabled = !status?.local || posting || status.busy;
    if (!status) return;
    find("enable").disabled ||= status.enabled || status.canRetryDisable;
    find("login").disabled ||= !status.enabled || status.state === "connected";
    find("disable").disabled = !status.local || posting ||
      (!status.canCancelLogin && (status.busy || (!status.enabled && !status.canRetryDisable)));
    find("disable").textContent = status.canRetryDisable && !status.busy ? "重试停用" : "停用";
    find("state").textContent = labels[status.state] || "状态未知";
    find("local-note").hidden = status.local;
    const auth = find("auth");
    auth.hidden = !status.loginURL;
    if (status.loginURL) auth.href = status.loginURL;
    else auth.removeAttribute("href");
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
    try {
      const response = await fetch("/api/v1/tailscale", {cache: "no-store"});
      const data = await response.json();
      if (!response.ok) throw new Error(errorText(data));
      if (!posting) {
        status = data;
        render();
        find("result").textContent = data.notice || "";
      }
    } catch (error) {
      status = undefined;
      render();
      find("result").textContent = error.message;
    } finally {
      poll = setTimeout(refresh, status?.busy ? 1500 : 6000);
    }
  }

  async function operate(action) {
    if (!status?.local || posting || (status.busy && !(action === "disable" && status.canCancelLogin))) return;
    posting = true;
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
    } catch (error) {
      find("result").textContent = error.message;
      return;
    } finally {
      posting = false;
      render();
    }
    await refresh();
  }

  for (const action of buttons) {
    find(action).addEventListener("click", () => operate(action));
  }
  refresh();
}
