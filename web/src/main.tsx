import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import "./styles.css";
import { App } from "./App";
import { getLang } from "./i18n";

// Apply the persisted theme and language before first paint to avoid a flash.
try {
  document.documentElement.dataset.theme = localStorage.getItem("mb-theme") === "light" ? "light" : "dark";
} catch {
  document.documentElement.dataset.theme = "dark";
}
document.documentElement.lang = getLang() === "zh" ? "zh-CN" : "en";
document.documentElement.dataset.lang = getLang();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);

if ("serviceWorker" in navigator) {
  window.addEventListener("load", () => {
    navigator.serviceWorker.register("/sw.js").catch(() => {
      /* PWA is optional */
    });
  });
}
