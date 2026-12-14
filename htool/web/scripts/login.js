"use strict";

const form = document.querySelector("#login");
const password = document.querySelector("#admin-password");
const button = document.querySelector("#login-submit");
const visibility = document.querySelector("#password-visibility");
const message = document.querySelector("#message");

function showPassword(show) {
  password.type = show ? "text" : "password";
  visibility.setAttribute("aria-pressed", String(show));
  visibility.title = show ? "隐藏密码" : "显示密码";
}

visibility.hidden = false;
visibility.addEventListener("click", () => showPassword(password.type === "password"));
button.disabled = false;
form.addEventListener("submit", async (event) => {
  event.preventDefault();
  button.disabled = true;
  message.textContent = "";
  try {
    const response = await fetch("/api/v1/login", {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({password: password.value}),
    });
    if (response.ok) {
      window.location.replace("/");
      return;
    }
    const result = await response.json();
    message.textContent = result.error || "登录失败。";
    password.focus();
  } catch {
    message.textContent = "无法连接设备，请重试。";
  } finally {
    password.value = "";
    showPassword(false);
    button.disabled = false;
  }
});
