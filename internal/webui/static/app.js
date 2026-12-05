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

let accessMode = "";

/* The submission form follows the upstream issuance mode: the test phase only
   accepts Access Keys, the official phase accepts pasted paint tokens too. */
function applyAccessMode(mode) {
  mode = mode || "";
  if (mode === accessMode) return;
  accessMode = mode;
  const test = mode === "none";
  const setHTML = (sel, html) => {
    const el = $(sel);
    if (el) el.innerHTML = html;
  };
  setHTML("#credential-badge", test ? "测试阶段 · 仅 Access Key" : "自动识别");
  setHTML("#credential-label", test ? "Access Key" : "Token / Access Key");
  setHTML("#submit-hint", test
    ? "当前为测试阶段，只支持提交 Access Key：填写洛谷 UID，由服务器换取 paint token 后加入绘制队列。正式阶段开始后可提交 paint token。"
    : "直接粘贴 paint token 或 Access Key，页面会自动识别类型。token 立即入队；Access Key 会先向服务器申请 token，再加入绘制队列。");
  setHTML("#credential-hint", test
    ? "测试阶段仅接受 Access Key（paint token 会被拒绝）。Access Key 会单独保存，正式开始时可用它重新申请 token。"
    : '粘贴 paint token（32 位十六进制）或 <a href="https://pbk.ikale.io" target="_blank" rel="noreferrer">Access Key</a>，多个用逗号或换行分隔。Access Key 会单独保存，正式开始时可用它重新申请 token。');
  setHTML("#submit-note", test
    ? "测试阶段：Access Key 由服务器申请 token 后入队"
    : "token 直接入队；Access Key 由服务器申请 token 后入队");
  const input = $("#credential-input");
  if (input) {
    input.placeholder = test ? "测试阶段：粘贴 Access Key…" : "粘贴 paint token 或 Access Key…";
  }
}

async function loadStats() {
  try {
    const r = await fetch("/api/stats", { cache: "no-store" });
    if (!r.ok) return;
    const s = await r.json();
    applyAccessMode(s.access_mode);
    if (s.board_url) $("#board-link").href = s.board_url;
    $("#stat-bound").textContent = `${s.bound}/${s.tokens}`;
    $("#stat-keys").textContent = (s.access_keys || 0).toLocaleString("zh-CN");
    $("#stat-ok").textContent = s.paints_ok.toLocaleString("zh-CN");
    $("#stat-version").textContent = s.version ? s.version.toLocaleString("zh-CN") : "–";
    $("#stat-target").textContent = (s.target_px || 0).toLocaleString("zh-CN");
    renderPosition(s);
  } catch (_) { /* ignore */ }
}

let lastShape = null;
let adjustKind = "";
let adjustStart = 0;
let adjustHidden = false;

/* How long the repaint bar stays around after the picture is moved or resized.
   A contested area may never reach 100%, so the bar cannot rely on that alone. */
const ADJUST_MAX_MS = 15 * 60 * 1000;

/* The bot reports the picture's position and size. When either changes the bot
   has just moved or resized the picture and every pixel has to be painted
   again, so show how far the new layout has progressed. */
function noteAdjustment(s) {
  const first = lastShape === null;
  const prev = lastShape;
  const moved = !first && (s.pos_x !== prev.x || s.pos_y !== prev.y);
  const resized = !first && (s.img_w !== prev.w || s.img_h !== prev.h || s.scale !== prev.scale);
  lastShape = { x: s.pos_x, y: s.pos_y, w: s.img_w, h: s.img_h, scale: s.scale };
  if (moved || resized) {
    adjustKind = resized ? "大小" : "位置";
    adjustStart = Date.now();
    adjustHidden = false;
  }
  const box = $("#adjust-progress");
  if (first || !(s.fg_total > 0)) {
    box.classList.add("hidden");
    return;
  }
  const pct = Math.min(100, Math.round((s.fg_done / s.fg_total) * 100));
  if (pct >= 100 || Date.now() - adjustStart > ADJUST_MAX_MS) adjustHidden = true;
  if (adjustHidden || !adjustKind) {
    box.classList.add("hidden");
    return;
  }
  box.classList.remove("hidden");
  $("#adjust-progress-label").textContent = `画面已调整${adjustKind}，正在按新布局重新绘制`;
  $("#adjust-progress-value").textContent = `${pct}%`;
  $("#adjust-progress-bar").style.width = `${pct}%`;
}

function renderPosition(s) {
  const has = s.img_w > 0 && s.img_h > 0;
  $("#stat-pos").textContent = has ? `${s.pos_x}, ${s.pos_y}` : "–";
  $("#map-origin").textContent = has ? `${s.pos_x}, ${s.pos_y}` : "–";
  $("#map-size").textContent = has ? `${s.img_w} × ${s.img_h}` : "–";
  noteAdjustment(s);

  const box = $("#board-box");
  const canvas = $("#board-canvas");
  const bw = s.board_w || 0;
  const bh = s.board_h || 0;
  if (bw && bh) {
    // Keep the mini map at the board's aspect ratio even when the CSS
    // max-height clamps it, so the marker is not stretched.
    canvas.style.aspectRatio = `${bw} / ${bh}`;
    canvas.style.maxWidth = `calc(340px * ${bw / bh})`;
  }
  if (!has || !bw || !bh) {
    box.classList.add("no-pos");
  } else {
    box.classList.remove("no-pos");
    box.style.left = `${(s.pos_x / bw) * 100}%`;
    box.style.top = `${(s.pos_y / bh) * 100}%`;
    box.style.width = `${(s.img_w / bw) * 100}%`;
    box.style.height = `${(s.img_h / bh) * 100}%`;
  }

  if (s.fg_total > 0) {
    const pct = Math.min(100, Math.round((s.fg_done / s.fg_total) * 100));
    $("#map-progress").textContent = `${pct}%`;
    $("#board-map-hint").textContent =
      `前景 ${s.fg_done.toLocaleString("zh-CN")} / ${s.fg_total.toLocaleString("zh-CN")} 像素已完成` +
      (bw ? ` · 画板 ${bw}×${bh}` : "");
  } else {
    $("#map-progress").textContent = "–";
    $("#board-map-hint").textContent = bw ? `画板 ${bw}×${bh}，等待前景数据…` : "正在等待机器人上报位置…";
  }
  $("#map-layer").textContent = s.layer === 1 ? "背景层" : "前景层";
}

loadStats();
setInterval(loadStats, 5000);

/* ---------- submit tokens / access keys ---------- */

const TOKEN_RE = /^[0-9a-fA-F]{32}$/;
const ACCESS_KEY_RE = /^[A-Za-z0-9_+/-]{43}$/;

function isToken(s) {
  return TOKEN_RE.test(s.replace(/-/g, ""));
}

$("#claim-btn").addEventListener("click", submitCredentials);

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
  if (accessMode === "none" && tokens.length > 0) {
    showResults(items.map(() => ({
      masked: "—",
      ok: false,
      message: "当前为测试阶段，只支持提交 Access Key",
    })));
    return;
  }
  const badKeys = keys.filter((k) => !ACCESS_KEY_RE.test(k));
  if (badKeys.length > 0) {
    const bad = new Set(badKeys);
    showResults(items.map((it) => bad.has(it)
      ? { masked: "—", ok: false, message: "Access Key 格式不正确：应为 43 位字母、数字、-、_、+ 或 /" }
      : { masked: "—", ok: false, message: "未提交：请先修正格式不正确的 Access Key" }));
    return;
  }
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
    if (keys.length > 0) {
      const r = await fetch("/api/claim", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ uid: Number(uid), access_keys: keys }),
      });
      const data = await r.json();
      if (!r.ok) {
        const msg = data.error || "申请失败";
        keys.forEach((k) => results.set(k, { masked: "", ok: false, message: msg }));
      } else {
        const list = data.results || [];
        keys.forEach((k, i) => {
          const res = list[i] || { masked: "", ok: false, message: "未处理" };
          if (res.stored && res.message && !res.message.includes("单独保存")) {
            res.message += "；Access Key 已单独保存";
          }
          results.set(k, res);
          if (res.paint_token) {
            $("#log-token").value = res.paint_token;
          }
        });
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
  loadKeys();
}

function showResults(results, ul = $("#claim-results")) {
  ul.innerHTML = "";
  for (const res of results) {
    const li = document.createElement("li");
    const cls = res.ok ? (res.status === "queued" ? "ok" : "warn") : "err";
    li.innerHTML = `<span class="dot ${cls}"></span>` +
      `<span class="mono">${escapeHTML(res.masked || "—")}</span>` +
      `<span>${escapeHTML(res.message || "")}</span>`;
    ul.appendChild(li);
  }
}

/* ---------- stored access keys ---------- */

async function loadKeys() {
  let data;
  try {
    const r = await fetch("/api/keys", { cache: "no-store" });
    if (!r.ok) return;
    data = await r.json();
  } catch (_) {
    return;
  }
  const keys = data.keys || [];
  $("#stat-keys").textContent = (data.count || 0).toLocaleString("zh-CN");
  const ul = $("#key-list");
  const empty = $("#key-empty");
  ul.innerHTML = "";
  if (keys.length === 0) {
    empty.classList.remove("hidden");
    return;
  }
  empty.classList.add("hidden");
  for (const k of keys) {
    const li = document.createElement("li");
    let state = k.has_token ? "已换取 token" : (k.claimed ? "待重新申请" : "待申请");
    let cls = k.has_token ? "ok" : (k.claimed ? "warn" : "");
    if (k.invalid) {
      state = "无效，请重新申领";
      cls = "err";
    }
    li.innerHTML =
      `<span class="mono">${escapeHTML(k.masked)}</span>` +
      `<span class="key-uid">UID ${escapeHTML(String(k.uid))}</span>` +
      `<span class="pill ${cls}">${escapeHTML(state)}</span>` +
      `<span class="key-time mono">${fmtTime(k.added)}</span>`;
    ul.appendChild(li);
  }
}

$("#keys-refresh").addEventListener("click", loadKeys);

$("#reclaim-btn").addEventListener("click", async () => {
  const btn = $("#reclaim-btn");
  btn.disabled = true;
  const old = btn.textContent;
  btn.textContent = "申请中…";
  try {
    const r = await fetch("/api/reclaim", { method: "POST" });
    const data = await r.json();
    if (!r.ok) {
      showResults([{ masked: "", ok: false, message: data.error || "申请失败" }]);
    } else {
      const list = data.results || [];
      if (list.length === 0) {
        showResults([{ masked: "", ok: true, status: "queued", message: "所有 Access Key 都已换过 token，无需重新申请" }]);
      } else {
        showResults(list.map((x) => ({
          masked: x.masked,
          ok: x.ok,
          status: x.ok ? "queued" : "",
          message: `UID ${x.uid} · ${x.message}`,
        })));
      }
    }
  } catch (_) {
    showResults([{ masked: "", ok: false, message: "网络错误，请稍后重试" }]);
  }
  btn.disabled = false;
  btn.textContent = old;
  loadKeys();
  loadStats();
});

loadKeys();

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
