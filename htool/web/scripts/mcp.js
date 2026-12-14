"use strict";

if (window.location.pathname === "/maintenance/mcp") {
  startMCPWorkbench();
}

function startMCPWorkbench() {
  const get = (id) => document.getElementById(id);
  const status = get("mcp-status");
  const editor = get("mcp-editor");
  let snapshot;
  let draft;
  let refreshInFlight;
  let changeInFlight = false;
  const labels = {
    enabled: "启用", paused: "暂停", revoked: "撤销", removed: "已删除", expired: "已过期",
    create: "添加客户端", rotate: "轮换公钥", "rotate-old-key": "轮换旧公钥", grant: "更新授权",
    enable: "启用客户端", pause: "暂停客户端", revoke: "撤销客户端", forget: "删除客户端记录",
    approve: "确认重试挂载", deny: "拒绝请求", invoke: "调用工具", request: "发起确认", "clear-audit": "清理审计",
    denied: "拒绝", failed: "失败", unavailable: "设备未就绪", started: "已开始",
    success: "成功", approved: "已确认", pending: "待确认",
  };
  const label = (value) => labels[value] || snapshot?.tools.find((tool) => tool.id === value)?.label || value;
  const time = (value) => new Date(value).toLocaleString();
  const element = (tag, text, className) => {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text) node.textContent = text;
    return node;
  };
  function button(text, handler) {
    const control = element("button", text, "action-button");
    control.type = "button";
    control.addEventListener("click", handler);
    return control;
  }
  function row(title, details) {
    const item = element("div", "", "mcp-row");
    const info = element("div");
    info.append(element("strong", title));
    for (const detail of details) info.append(element("span", detail, "note"));
    item.append(info);
    return item;
  }
  function download(name, value) {
    const url = URL.createObjectURL(new Blob([JSON.stringify(value, null, 2) + "\n"], {type: "application/json"}));
    const link = element("a");
    link.href = url;
    link.download = name;
    document.body.append(link);
    link.click();
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  async function readResponse(response) {
    if (response.status === 401) window.location.replace("/login");
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || "暂时无法访问 MCP 维护服务。");
    return data;
  }
  function refresh() {
    if (refreshInFlight) return refreshInFlight;
    refreshInFlight = (async () => {
      try {
        snapshot = await readResponse(await fetch("/api/v1/mcp"));
        render();
        return true;
      } catch (error) {
        status.textContent = error.message;
        return false;
      } finally {
        refreshInFlight = undefined;
      }
    })();
    return refreshInFlight;
  }
  async function change(value, description) {
    if (changeInFlight) return;
    changeInFlight = true;
    try {
      const password = await authorizeMaintenance(description);
      if (!password) return;
      status.textContent = "正在保存…";
      await readResponse(await fetch("/api/v1/mcp/operate", {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Htool-Password": encodeURIComponent(password)},
        body: JSON.stringify(value),
      }));
      // A poll that started before the mutation can return the old state.
      await refreshInFlight;
      if (await refresh()) status.textContent = "已保存。";
    } catch (error) {
      status.textContent = error.message;
    } finally {
      changeInFlight = false;
    }
  }
  function openEditor(action, client) {
    draft = {action, id: client?.id || ""};
    get("mcp-form").reset();
    get("mcp-editor-title").textContent = label(action);
    const show = action === "create" ? ["name", "key", "days"] : action === "rotate" ? ["key"] : ["tools"];
    for (const group of editor.querySelectorAll("[data-mcp-input]")) group.hidden = !show.includes(group.dataset.mcpInput);
    get("mcp-client-name").required = action === "create";
    get("mcp-public-key").required = show.includes("key");
    const tools = get("mcp-tools");
    tools.replaceChildren();
    for (const tool of snapshot.tools) {
      const checkbox = element("input");
      checkbox.type = "checkbox";
      checkbox.value = tool.id;
      checkbox.checked = client?.tools.includes(tool.id) ?? false;
      const option = element("label");
      option.append(checkbox, element("span", tool.label + (tool.approval ? "（每次人工确认）" : "")));
      tools.append(option);
    }
    editor.showModal();
  }
  get("mcp-add").addEventListener("click", () => openEditor("create"));
  get("mcp-cancel").addEventListener("click", () => editor.close());
  get("mcp-form").addEventListener("submit", (event) => {
    event.preventDefault();
    const value = {...draft};
    if (value.action === "create") {
      value.name = get("mcp-client-name").value;
      value.days = Number(get("mcp-days").value);
    }
    if (value.action === "create" || value.action === "rotate") value.public_key = get("mcp-public-key").value;
    if (value.action === "grant") value.tools = Array.from(get("mcp-tools").querySelectorAll(":checked"), (item) => item.value);
    editor.close();
    if (value.action === "rotate") {
      change(value, "保存新公钥并立即撤销旧公钥。");
    } else {
      change(value, label(value.action) + "。");
    }
  });
  function renderClients() {
    const list = get("mcp-clients");
    list.replaceChildren();
    for (const client of snapshot.clients) {
      const expired = Date.parse(client.expires) <= Date.parse(snapshot.server_time);
      const state = expired && client.state !== "revoked" ? "expired" : client.state;
      const item = row(client.name + " · " + label(state), [
        client.fingerprint,
        "有效期至 " + time(client.expires),
        client.tools.length ? client.tools.map(label).join("、") : "尚未授权工具",
      ]);
      const actions = element("div", "", "mcp-actions");
      const operation = (action, note) => button(label(action), () => change({action, id: client.id}, note));
      if (state === "expired" || state === "revoked") {
        actions.append(operation("forget", "删除「" + client.name + "」的客户端记录。"));
      } else {
        actions.append(button("工具授权", () => openEditor("grant", client)));
        actions.append(button("轮换公钥", () => openEditor("rotate", client)));
        actions.append(state === "paused" ?
          operation("enable", "重新启用「" + client.name + "」及其工具授权。") :
          operation("pause", "暂停「" + client.name + "」及其当前会话的后续调用。"));
        actions.append(operation("revoke", "永久撤销「" + client.name + "」及其当前会话的后续调用。"));
      }
      item.append(actions);
      list.append(item);
    }
    if (!list.childElementCount) list.append(element("p", "还没有 SSH 客户端。", "note"));
  }
  function renderApprovals() {
    const list = get("mcp-approvals");
    const count = get("mcp-pending-count");
    list.replaceChildren();
    count.hidden = snapshot.approvals.length === 0;
    count.textContent = snapshot.approvals.length;
    for (const request of snapshot.approvals) {
      const item = row(label(request.tool), [
        "客户端 " + request.name, request.fingerprint, "确认编号 " + request.id,
        "SSD UUID " + request.uuid, "有效期至 " + time(request.expires),
        "挂载当前绑定的 SSD 可能恢复依赖它的容器。",
      ]);
      const actions = element("div", "", "mcp-actions");
      actions.append(
        button("拒绝", () => change({action: "deny", id: request.id}, "拒绝「" + request.name + "」的 SSD 挂载请求。")),
        button("确认", () => change({action: "approve", id: request.id},
          "允许「" + request.name + "」使用公钥 " + request.fingerprint + " 重试挂载 SSD（" + request.uuid + "）一次。依赖该盘的容器可能自动恢复。"))
      );
      item.append(actions);
      list.append(item);
    }
    if (!list.childElementCount) list.append(element("p", "没有待确认请求。", "note"));
  }
  function renderAudit() {
    if (!snapshot) return;
    const list = get("mcp-audit");
    get("mcp-audit-clear").disabled = !snapshot.audit.some((event) => event.action !== "clear-audit");
    const query = get("mcp-audit-filter").value.trim().toLowerCase();
    list.replaceChildren();
    for (const event of snapshot.audit) {
      const credential = snapshot.clients.find((client) => client.id === event.actor);
      const actor = event.client_id === event.actor ? (event.client_name || event.actor) : (credential?.name || event.actor);
      const target = event.client_id === event.target ? (event.client_name || event.target) : label(event.target);
      const details = ["发起方 " + actor];
      if (target) details.push("对象 " + target);
      if (event.cleared_count) details.push("已清理 " + event.cleared_count + " 条记录");
      if (event.client_name && event.client_id !== event.actor && event.client_id !== event.target) details.push("客户端 " + event.client_name);
      if (event.fingerprint) details.push(event.fingerprint);
      if (Array.isArray(event.tools)) details.push("授权 " + (event.tools.map(label).join("、") || "无"));
      if (event.approval_id) details.push("确认编号 " + event.approval_id);
      if (event.ssd_uuid) details.push("SSD UUID " + event.ssd_uuid);
      details.push(time(event.at));
      const heading = label(event.action) + " · " + label(event.state);
      if (![heading, ...details, event.actor, event.target, event.request_id].join(" ").toLowerCase().includes(query)) continue;
      list.append(row(heading, details));
    }
    if (!list.childElementCount) list.append(element("p", "没有匹配的记录。", "note"));
  }
  function connection() {
    const name = get("mcp-server-name");
    const port = get("mcp-port");
    const identity = get("mcp-identity").value.trim();
    if (!name.value || !name.checkValidity() || !port.value || !port.checkValidity() || !identity ||
        /[\u0000-\u001f\u007f]/.test(identity) || !snapshot?.host_fingerprint) return null;
    const host = window.location.hostname.replace(/^\[|\]$/g, "");
    return {name: name.value, host, port: port.value, identity, fingerprint: snapshot.host_fingerprint,
      args: ["-F", "none", "-S", "none", "-T", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "IdentityFile=none", "-o", "StrictHostKeyChecking=yes",
        "-o", "HostKeyAlgorithms=ssh-ed25519", "-p", port.value, "-i", identity, "htool-mcp@" + host]};
  }
  function importPrompt(options) {
    const quote = (value) => "'" + value.replaceAll("'", "'\\''") + "'";
    const command = ["codex", "mcp", "add", options.name, "--", "ssh", ...options.args].map(quote).join(" ");
    return "请在本机导入我的 Houzzkit Force1 维护环境，先核对 " + options.host + ":" + options.port +
      " 的 Ed25519 SSH 主机指纹为 " + options.fingerprint + " 并在核对后保存到本机默认 known_hosts，确认 MCP 名称未被其他设备使用后再执行 `" + command +
      "`（其他客户端可合并下载的 MCP 配置），重连后从 MCP 资源 houzzkit://maintenance/skill 读取技能（也可使用我下载的 SKILL.md），将其安装到 ~/.agents/skills/houzzkit-maintenance/SKILL.md 或客户端技能目录，保留原有配置和技能，完成后报告连接结果。";
  }
  function renderImport() {
    get("mcp-host-fingerprint").textContent = snapshot?.host_fingerprint || "设备暂未报告 Ed25519 主机指纹";
    const options = connection();
    get("mcp-copy-prompt").disabled = !options;
    get("mcp-download-config").disabled = !options;
    get("mcp-prompt").value = options ? importPrompt(options) : "";
  }
  function render() {
    get("mcp-add").disabled = false;
    renderClients();
    renderApprovals();
    renderAudit();
    renderImport();
  }
  for (const control of document.querySelectorAll("[data-mcp-tab]")) {
    control.addEventListener("click", () => {
      for (const tab of document.querySelectorAll("[data-mcp-tab]")) tab.setAttribute("aria-pressed", String(tab === control));
      for (const panel of document.querySelectorAll("[data-mcp-section]")) panel.hidden = panel.dataset.mcpSection !== control.dataset.mcpTab;
      refresh();
    });
  }
  for (const control of document.querySelectorAll("[data-mcp-refresh]")) control.addEventListener("click", refresh);
  for (const id of ["mcp-server-name", "mcp-port", "mcp-identity"]) get(id).addEventListener("input", renderImport);
  get("mcp-audit-filter").addEventListener("input", renderAudit);
  get("mcp-audit-clear").addEventListener("click", () => change({action: "clear-audit"},
    "清理确认时的全部 MCP 审计记录。需要留存时，请先下载记录。客户端授权和审批继续有效。"));
  get("mcp-audit-download").addEventListener("click", () => snapshot && download("houzzkit-mcp-audit.json", snapshot.audit));
  get("mcp-download-config").addEventListener("click", () => {
    const options = connection();
    if (options) download("houzzkit-mcp.json", {mcpServers: {[options.name]: {command: "ssh", args: options.args}}});
  });
  get("mcp-copy-prompt").addEventListener("click", async () => {
    const prompt = get("mcp-prompt");
    try {
      await navigator.clipboard.writeText(prompt.value);
      status.textContent = "已复制导入提示词。";
    } catch {
      prompt.select();
      status.textContent = "请手动复制选中的提示词。";
    }
  });
  window.setInterval(() => {
    if (document.visibilityState === "visible" &&
        document.querySelector('[data-mcp-tab="approvals"]').getAttribute("aria-pressed") === "true") refresh();
  }, 8000);
  refresh();
}
