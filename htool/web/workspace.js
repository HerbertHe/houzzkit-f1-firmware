"use strict";

const route = window.location.pathname;
const message = document.querySelector("#message");
for (const page of document.querySelectorAll("[data-route]")) {
  page.hidden = page.dataset.route !== route;
}
for (const link of document.querySelectorAll("nav a")) {
  if (link.pathname === route) link.setAttribute("aria-current", "page");
}

const menuToggle = document.querySelector("#menu-toggle");
const navigation = document.querySelector("#workspace-nav");
const menuIcon = menuToggle.querySelector("use");
menuToggle.hidden = false;

function setNavigationOpen(open) {
  menuToggle.setAttribute("aria-expanded", String(open));
  menuToggle.setAttribute("aria-label", open ? "收起导航" : "展开导航");
  menuIcon.setAttribute("href", "/icons.svg#" + (open ? "x" : "menu"));
}

menuToggle.addEventListener("click", () => {
  setNavigationOpen(menuToggle.getAttribute("aria-expanded") !== "true");
});
document.addEventListener("keydown", (event) => {
  if (event.key !== "Escape" || event.defaultPrevented || !menuToggle.offsetWidth ||
      menuToggle.getAttribute("aria-expanded") !== "true" ||
      (!navigation.contains(document.activeElement) && document.activeElement !== menuToggle)) return;
  setNavigationOpen(false);
  menuToggle.focus();
});

const byteUnits = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
const byteFormatter = new Intl.NumberFormat(undefined, {maximumFractionDigits: 1});

function formatByteSize(bytes) {
  if (!Number.isFinite(bytes) || bytes < 0) return "—";
  let unit = 0;
  while (bytes >= 1024 && unit < byteUnits.length - 1) {
    bytes /= 1024;
    unit++;
  }
  return byteFormatter.format(bytes) + " " + byteUnits[unit];
}

async function loadDevice() {
  try {
    const response = await fetch("/api/v1/workbench");
    if (response.status === 401) {
      window.location.replace("/login");
      return;
    }
    if (!response.ok) throw new Error();
    const {hostname, firmware} = await response.json();
    if (hostname) document.querySelector("#hostname").textContent = hostname;
    document.querySelector("#firmware").textContent = firmware || "固件版本未知";
  } catch {
    message.textContent = "设备信息暂时不可用。";
  }
}

const signOutButtons = document.querySelectorAll("[data-sign-out]");
async function signOut() {
  for (const button of signOutButtons) button.disabled = true;
  try {
    const response = await fetch("/api/v1/logout", {method: "POST"});
    if (!response.ok) throw new Error();
    window.location.replace("/login");
  } catch {
    message.textContent = "退出失败，请重试。";
    for (const button of signOutButtons) button.disabled = false;
  }
}

for (const button of signOutButtons) button.addEventListener("click", signOut);

loadDevice();
