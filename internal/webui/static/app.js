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
setInterval(loadStats, 5000);

/* ---------- claim by access key ---------- */

$("#claim-btn").addEventListener("click", claimToken);

async function claimToken() {
  const uid = $("#uid-input").value.trim();
  const key = $("#access-key-input").value.trim();
  if (!/^\d+$/.test(uid) || !key) {
    showResults([{ masked: "", ok: false, message: "请填写洛谷 UID 和 Access Key" }], $("#claim-results"));
    return;
  }
  const btn = $("#claim-btn");
  btn.disabled = true;
  btn.textContent = "申请中…";
  try {
    const r = await fetch("/api/claim", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ uid: Number(uid), access_key: key }),
    });
    const data = await r.json();
    if (!r.ok) {
      showResults([{ masked: "", ok: false, message: data.error || "申请失败" }], $("#claim-results"));
    } else {
      showResults([data.result || { masked: "", ok: false, message: "申请失败" }], $("#claim-results"));
      if (data.paint_token) {
        $("#log-token").value = data.paint_token;
      }
    }
  } catch (_) {
    showResults([{ masked: "", ok: false, message: "网络错误，请稍后重试" }], $("#claim-results"));
  }
  btn.disabled = false;
  btn.textContent = "申请并提交";
  loadStats();
}

/* ---------- submit ---------- */

$("#submit-btn").addEventListener("click", submitTokens);

async function submitTokens() {
  const input = $("#token-input").value;
  const list = input.split(/[\s,;，；]+/).map((s) => s.trim()).filter(Boolean);
  if (list.length === 0) {
    showResults([{ masked: "", ok: false, message: "请先填写 token" }]);
    return;
  }
  const btn = $("#submit-btn");
  btn.disabled = true;
  btn.textContent = "提交中…";
  try {
    const r = await fetch("/api/tokens", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ tokens: list }),
    });
    const data = await r.json();
    if (!r.ok) {
      showResults([{ masked: "", ok: false, message: data.error || "提交失败" }]);
    } else {
      showResults(data.results || []);
      const queued = (data.results || []).filter((x) => x.ok);
      if (queued.length > 0 && list.length === 1) {
        $("#log-token").value = list[0];
      }
    }
  } catch (_) {
    showResults([{ masked: "", ok: false, message: "网络错误，请稍后重试" }]);
  }
  btn.disabled = false;
  btn.textContent = "提交";
  loadStats();
}

function showResults(results, ul = $("#submit-results")) {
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
  if (on) logTimer = setInterval(refreshLog, 3000);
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
    setMeta("这个 token 还没有提交记录。先到「提交 Access Key」页申请一次。", true);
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
