"use strict";

const files = document.getElementById("files");
const install = document.getElementById("install");
const progress = document.getElementById("progress");
const statusLine = document.getElementById("status");
const packageLine = document.getElementById("package");

async function selectedPackage() {
  const selected = new Map([...files.files].map((file) => [file.name, file]));
  const single = files.files.length === 1 ? files.files[0] : null;
  if (single?.name.endsWith(".recovery.tar")) return {archive: single, label: single.name};
  const manifest = selected.get("manifest.json");
  if (!manifest || manifest.size > 65536) throw new Error("请选择有效的 manifest.json。");
  const firmware = JSON.parse(await manifest.text());
  if (!Array.isArray(firmware.assets) || selected.size !== firmware.assets.length + 1 || selected.size !== files.files.length) {
    throw new Error("请选择清单和全部 OTA 文件。");
  }
  const parts = firmware.assets.map(({name, bytes}) => {
    const part = selected.get(name);
    if (!part || part.size !== bytes || name === manifest.name) throw new Error("缺少文件或大小不符：" + name);
    return part;
  });
  return {label: [firmware.flavor, firmware.version].join(" · "), files: [manifest, ...parts]};
}

files.addEventListener("change", async () => {
  try {
    const {label} = await selectedPackage();
    packageLine.textContent = label;
  } catch (error) {
    packageLine.textContent = error.message;
  }
});

document.getElementById("repair").addEventListener("submit", async (event) => {
  event.preventDefault();
  try {
    const selection = await selectedPackage();
    if (!window.confirm("安装 " + selection.label + " 并重启设备？")) return;
    const payload = selection.archive || new FormData();
    if (selection.files) for (const file of selection.files) payload.append("file", file);
    install.disabled = files.disabled = true;
    progress.hidden = false;
    progress.value = 0;
    statusLine.textContent = "正在上传";
    const request = new XMLHttpRequest();
    let poll;
    request.open("POST", "/repair");
    request.setRequestHeader("X-Houzzkit-Recovery", "repair");
    if (selection.archive) request.setRequestHeader("Content-Type", "application/x-tar");
    request.upload.onprogress = ({lengthComputable, loaded, total}) => {
      if (lengthComputable) progress.value = 100 * loaded / total;
    };
    request.upload.onload = () => {
      progress.removeAttribute("value");
      poll = setInterval(async () => {
        try {
          const response = await fetch("/status", {cache: "no-store"});
          if (response.ok) statusLine.textContent = (await response.text()).trim();
        } catch {}
      }, 2000);
    };
    request.onloadend = () => {
      clearInterval(poll);
      progress.hidden = true;
      statusLine.textContent = request.responseText.trim() || "连接中断，请重新打开恢复页面查看状态。";
      if (request.status !== 200) install.disabled = files.disabled = false;
    };
    request.send(payload);
  } catch (error) {
    statusLine.textContent = error.message;
  }
});
