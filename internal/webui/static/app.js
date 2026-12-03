const $ = (sel) => document.querySelector(sel);

const STATUS_TEXT = {
  0: "成功",
  1: "冷却",
  2: "无 token",
  3: "token 无效",
  4: "被封禁",
  5: "未开放",
  6: "IP 限制",
};

function escapeHTML(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function colorOf(v) {
  const r = (v & 255).toString(16).padStart(2, "0");
  const g = ((v >> 8) & 255).toString(16).padStart(2, "0");
  const b = ((v >> 16) & 255).toString(16).padStart(2, "0");
  return "#" + r + g + b;
}

function fmtTime(ms) {
  const d = new Date(ms);
  return d.toLocaleTimeString("zh-CN", { hour12: false });
}

/* ---------- tabs ---------- */

document.querySelectorAll(".tab").forEach((btn) => {
  btn.addEventListener("click", () => {
    document.querySelectorAll(".tab").forEach((b) => b.classList.toggle("active", b === btn));
    const panel = btn.dataset.panel;
    $("#panel-submit").classList.toggle("hidden", panel !== "submit");
    $("#panel-logs").classList.toggle("hidden", panel !== "logs");
    if (panel === "logs") refreshLog();
    syncTimer();
  });
});

/* ---------- global stats ---------- */

async function loadStats() {
  try {
    const r = await fetch("/api/stats", { cache: "no-store" });
    if (!r.ok) return;
    const s = await r.json();
    $("#stat-bound").textContent = `${s.bound}/${s.tokens}`;
    $("#stat-ok").textContent = s.paints_ok.toLocaleString("zh-CN");
    $("#stat-version").textContent = s.version ? s.version.toLocaleString("zh-CN") : "–";
    $("#stat-target").textContent = (s.target_px || 0).toLocaleString("zh-CN");
  } catch (_) { /* ignore */ }
}

loadStats();
setInterval(() => {
  if (!document.hidden) loadStats();
}, 5000);

/* ---------- submit tokens / access keys ---------- */

const TOKEN_RE = /^[0-9a-fA-F]{32}$/;

function isToken(s) {
  return TOKEN_RE.test(s.replace(/-/g, ""));
}

$("#claim-btn").addEventListener("click", submitCredentials);

// Ctrl/Cmd+Enter submits from the textarea, plain Enter from the UID field.
$("#credential-input").addEventListener("keydown", (e) => {
  if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
    e.preventDefault();
    submitCredentials();
  }
});
$("#uid-input").addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    submitCredentials();
  }
});
$("#log-token").addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    currentToken = $("#log-token").value.trim();
    refreshLog();
  }
});

async function submitCredentials() {
  const raw = $("#credential-input").value;
  const items = raw.split(/[\s,;，；]+/).map((s) => s.trim()).filter(Boolean);
  if (items.length === 0) {
    showResults([{ masked: "", ok: false, message: "请先粘贴 token 或 Access Key" }]);
    return;
  }
  const tokens = items.filter(isToken);
  const keys = items.filter((s) => !isToken(s));
  const uid = $("#uid-input").value.trim();
  if (keys.length > 0 && !/^\d+$/.test(uid)) {
    showResults([{ masked: "", ok: false, message: "提交 Access Key 需要填写洛谷 UID" }]);
    return;
  }

  const btn = $("#claim-btn");
  btn.disabled = true;
  btn.textContent = "提交中…";
  const results = new Map();
  try {
    if (tokens.length > 0) {
      const r = await fetch("/api/tokens", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ tokens }),
      });
      const data = await r.json();
      if (!r.ok) {
        const msg = data.error || "提交失败";
        tokens.forEach((t) => results.set(t, { masked: "", ok: false, message: msg }));
      } else {
        tokens.forEach((t, i) => results.set(t, (data.results || [])[i] || { masked: "", ok: false, message: "未处理" }));
      }
    }
    for (const key of keys) {
      const r = await fetch("/api/claim", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ uid: Number(uid), access_key: key }),
      });
      const data = await r.json();
      if (!r.ok) {
        results.set(key, { masked: "", ok: false, message: data.error || "申请失败" });
      } else {
        results.set(key, data.result || { masked: "", ok: false, message: "申请失败" });
        if (data.paint_token) {
          $("#log-token").value = data.paint_token;
        }
      }
    }
  } catch (_) {
    items.forEach((it) => {
      if (!results.has(it)) results.set(it, { masked: "", ok: false, message: "网络错误，请稍后重试" });
    });
  }
  showResults(items.map((it) => results.get(it) || { masked: "", ok: false, message: "未处理" }));
  btn.disabled = false;
  btn.textContent = "提交";
  loadStats();
}

function showResults(results, ul = $("#claim-results")) {
  ul.innerHTML = "";
  for (const res of results) {
    const li = document.createElement("li");
    const cls = res.ok ? (res.status === "duplicate" ? "warn" : "ok") : "err";
    li.innerHTML = `<span class="dot ${cls}"></span>` +
      `<span class="mono">${escapeHTML(res.masked || "—")}</span>` +
      `<span>${escapeHTML(res.message || "")}</span>`;
    ul.appendChild(li);
  }
}

/* ---------- painting log ---------- */

let currentToken = "";
let logTimer = null;

$("#log-btn").addEventListener("click", () => {
  currentToken = $("#log-token").value.trim();
  refreshLog();
});

$("#auto-refresh").addEventListener("change", syncTimer);
syncTimer();

function syncTimer() {
  if (logTimer) { clearInterval(logTimer); logTimer = null; }
  const on = $("#auto-refresh").checked && !$("#panel-logs").classList.contains("hidden");
  if (on) logTimer = setInterval(() => { if (!document.hidden) refreshLog(); }, 3000);
}

async function refreshLog() {
  const raw = $("#log-token").value.trim();
  if (!raw) {
    $("#log-empty").classList.remove("hidden");
    $("#log-empty").textContent = "输入 token 查询它的落笔记录。";
    return;
  }
  currentToken = raw;
  let data;
  try {
    const r = await fetch("/api/log?token=" + encodeURIComponent(raw), { cache: "no-store" });
    data = await r.json();
    if (!r.ok) {
      setMeta(`查询失败：${data.error || r.status}`, true);
      return;
    }
  } catch (_) {
    setMeta("网络错误，请稍后重试", true);
    return;
  }

  const table = $("#log-table");
  const tbody = table.querySelector("tbody");
  tbody.innerHTML = "";
  const badge = $("#log-badge");

  if (!data.found) {
    badge.textContent = "未找到";
    badge.className = "badge";
    setMeta("这个 token 还没有提交记录。先到「提交 Token」页提交一次。", true);
    table.classList.add("hidden");
    return;
  }

  const t = data.token;
  badge.textContent = t.status === "bound" ? "已绑定" : t.status === "invalid" ? "绑定失败" : "等待绑定";
  badge.className = "badge " + (t.status === "bound" ? "bound" : t.status === "invalid" ? "invalid" : "");

  const parts = [`token ${t.masked}`, `提交于 ${fmtTime(t.added)}`, `槽位记录 ${t.entries.length} 条`];
  if (data.stats) parts.push(`全局已落笔 ${Number(data.stats.paints_ok).toLocaleString("zh-CN")}`);
  setMeta(parts.join(" · "), false);

  table.classList.remove("hidden");
  $("#log-empty").classList.add("hidden");

  for (const e of t.entries) {
    const tr = document.createElement("tr");
    let coord = "—";
    let colorCell = "—";
    let detail = "";
    let event = "绘制";
    if (e.k === "bind") {
      event = "绑定";
      detail = `槽位 ${e.s}`;
    } else {
      const x = e.i % t.w;
      const y = Math.floor(e.i / t.w);
      coord = `<span class="mono">${x}, ${y}</span>`;
      const hex = colorOf(e.c);
      colorCell = `<span class="swatch" style="background:${hex}"></span><span class="mono">${hex}</span>`;
      if (e.r === 0) detail = `tick ${e.n}`;
      else if (e.r === 1) detail = `约 ${(e.v / 1e6).toFixed(2)}s 后重试`;
      else detail = `槽位 ${e.s}`;
    }
    const pillCls = e.r === 0 ? "ok" : e.r === 1 ? "warn" : "err";
    const label = e.k === "bind" ? (e.r === 0 ? "绑定成功" : "绑定失败") : (STATUS_TEXT[e.r] || `结果 ${e.r}`);
    tr.innerHTML =
      `<td class="mono">${fmtTime(e.t)}</td>` +
      `<td>${event}</td>` +
      `<td>${coord}</td>` +
      `<td>${colorCell}</td>` +
      `<td><span class="pill ${pillCls}">${escapeHTML(label)}</span></td>` +
      `<td class="mono">${escapeHTML(detail)}</td>`;
    tbody.appendChild(tr);
  }
  if (t.entries.length === 0) {
    $("#log-empty").classList.remove("hidden");
    $("#log-empty").textContent = "已收到 token，等待绑定和第一次落笔…";
  }
}

function setMeta(text, isError) {
  const meta = $("#log-meta");
  meta.textContent = text;
  meta.style.color = isError ? "var(--err)" : "";
  if (isError) {
    $("#log-table").classList.add("hidden");
    $("#log-empty").classList.remove("hidden");
    $("#log-empty").textContent = text;
  }
}
