const $ = (sel) => document.querySelector(sel);

const STATUS_TEXT = {
  0: "成功", 1: "冷却", 2: "无 token", 3: "token 无效",
  4: "被封禁", 5: "未开放", 6: "IP 限制",
};

function escapeHTML(s) {
  return String(s).replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

function fmtTime(ms) {
  if (!ms) return "—";
  return new Date(ms).toLocaleString("zh-CN", { hour12: false });
}

/* ---------- font scale ---------- */

/* The admin page carries its own text size so it can be made larger than the
   public page. --fs multiplies the 16px root size used by admin.css. */
const FONT_KEY = "pb_admin_font_scale";
const FONT_STEPS = [0.8, 0.9, 1, 1.1, 1.2, 1.3, 1.4, 1.6];
const FONT_DEFAULT = 1;

function currentFontScale() {
  const raw = parseFloat(localStorage.getItem(FONT_KEY));
  return FONT_STEPS.includes(raw) ? raw : FONT_DEFAULT;
}

function applyFontScale(scale) {
  document.documentElement.style.setProperty("--fs", String(scale));
  try { localStorage.setItem(FONT_KEY, String(scale)); } catch (_) {}
  const label = $("#font-scale-value");
  if (label) label.textContent = Math.round(scale * 100) + "%";
  const idx = FONT_STEPS.indexOf(scale);
  const smaller = $("#font-smaller");
  const larger = $("#font-larger");
  if (smaller) smaller.disabled = idx <= 0;
  if (larger) larger.disabled = idx >= FONT_STEPS.length - 1;
}

function stepFontScale(dir) {
  const idx = FONT_STEPS.indexOf(currentFontScale());
  const next = Math.min(Math.max(idx + dir, 0), FONT_STEPS.length - 1);
  applyFontScale(FONT_STEPS[next]);
}

applyFontScale(currentFontScale());
$("#font-smaller").addEventListener("click", () => stepFontScale(-1));
$("#font-larger").addEventListener("click", () => stepFontScale(1));
$("#font-reset").addEventListener("click", () => applyFontScale(FONT_DEFAULT));

function colorOf(v) {
  const r = (v & 255).toString(16).padStart(2, "0");
  const g = ((v >> 8) & 255).toString(16).padStart(2, "0");
  const b = ((v >> 16) & 255).toString(16).padStart(2, "0");
  return "#" + r + g + b;
}

async function api(path, opts = {}) {
  const r = await fetch(path, {
    cache: "no-store",
    headers: opts.body ? { "Content-Type": "application/json" } : undefined,
    ...opts,
  });
  let data = null;
  try { data = await r.json(); } catch (_) { data = null; }
  if (r.status === 401) {
    showLogin();
    throw new Error((data && data.error) || "登录已过期");
  }
  if (!r.ok) throw new Error((data && data.error) || `请求失败 (${r.status})`);
  return data;
}

/* ---------- auth ---------- */

function showLogin() {
  $("#login-screen").classList.remove("hidden");
  $("#admin-app").classList.add("hidden");
}

function showApp() {
  $("#login-screen").classList.add("hidden");
  $("#admin-app").classList.remove("hidden");
  loadAll();
}

async function checkSession() {
  try {
    const r = await fetch("/admin/api/session", { cache: "no-store" });
    const d = await r.json();
    if (d.authenticated) showApp();
    else showLogin();
  } catch (_) {
    showLogin();
  }
}

$("#login-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#login-btn");
  const err = $("#login-error");
  err.textContent = "";
  btn.disabled = true;
  btn.textContent = "登录中…";
  try {
    const r = await fetch("/admin/api/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ password: $("#login-password").value }),
    });
    const d = await r.json();
    if (!r.ok) {
      err.textContent = d.error || "登录失败";
    } else {
      $("#login-password").value = "";
      showApp();
    }
  } catch (_) {
    err.textContent = "网络错误，请稍后重试";
  }
  btn.disabled = false;
  btn.textContent = "登录";
});

$("#logout-btn").addEventListener("click", async () => {
  try { await fetch("/admin/api/logout", { method: "POST" }); } catch (_) {}
  showLogin();
});

/* ---------- password confirmation ---------- */

let passwordResolve = null;

function askPassword(desc) {
  return new Promise((resolve) => {
    passwordResolve = resolve;
    $("#confirm-desc").textContent = desc;
    $("#confirm-error").textContent = "";
    $("#confirm-password").value = "";
    $("#confirm-modal").classList.remove("hidden");
    setTimeout(() => $("#confirm-password").focus(), 0);
  });
}

function answerPassword(value) {
  $("#confirm-modal").classList.add("hidden");
  $("#confirm-password").value = "";
  const resolve = passwordResolve;
  passwordResolve = null;
  if (resolve) resolve(value);
}

function submitPassword() {
  const v = $("#confirm-password").value;
  if (!v) {
    $("#confirm-error").textContent = "请输入管理员密码";
    return;
  }
  answerPassword(v);
}

$("#confirm-ok").addEventListener("click", submitPassword);
$("#confirm-cancel").addEventListener("click", () => answerPassword(null));
$("#confirm-password").addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    submitPassword();
  } else if (e.key === "Escape") {
    e.preventDefault();
    answerPassword(null);
  }
});

/* ---------- overview ---------- */

async function loadOverview() {
  let d;
  try {
    d = await api("/admin/api/overview");
  } catch (_) { return; }
  $("#overview-server").textContent = d.server || "";
  $("#ov-tokens").innerHTML = `${d.bound} / ${d.tokens}`;
  $("#ov-all-tokens").textContent = d.all_tokens ?? d.tokens ?? 0;
  $("#ov-keys").textContent = d.access_keys ?? 0;
  $("#ov-ok").textContent = Number(d.paints_ok || 0).toLocaleString("zh-CN");
  $("#ov-reject").textContent = Number(d.paints_reject || 0).toLocaleString("zh-CN");
  if (d.img_w) {
    $("#ov-pos").innerHTML = `${d.pos_x}, ${d.pos_y} <small>${d.img_w}×${d.img_h}</small>`;
  } else {
    $("#ov-pos").textContent = "–";
  }
  if (d.fg_total) {
    const pct = Math.round((d.fg_done / d.fg_total) * 100);
    $("#ov-progress").innerHTML = `${pct}% <small>${d.fg_done}/${d.fg_total}</small>`;
  } else {
    $("#ov-progress").textContent = "–";
  }
  fillPolicy(d.policy || {});
}

$("#overview-refresh").addEventListener("click", loadOverview);

async function forceAction(path, desc) {
  const msg = $("#overview-action-msg");
  msg.className = "policy-msg";
  msg.textContent = "";
  const pass = await askPassword(desc);
  if (pass === null) return;
  try {
    const d = await api(path, { method: "POST", body: JSON.stringify({ password: pass }) });
    msg.textContent = d.message || "已完成";
    loadOverview();
  } catch (e) {
    msg.className = "policy-msg err";
    msg.textContent = e.message;
  }
}

$("#force-relocate").addEventListener("click", () =>
  forceAction("/admin/api/relocate", "立即更新位置会重建画面并清零当前进度，请输入管理员密码确认。"));
$("#force-resize").addEventListener("click", () =>
  forceAction("/admin/api/resize", "立即更新大小会重建画面并清零当前进度，请输入管理员密码确认。"));

/* ---------- policy ---------- */

let policyDirty = false;
["p-max-tokens", "p-scale", "p-max-scale", "p-px-token", "p-move-every",
 "p-move-bad", "p-move-step", "p-move-margin", "p-caption-scale"].forEach((id) => {
  const el = document.getElementById(id);
  el.addEventListener("input", () => { policyDirty = true; });
});

function fillPolicy(p) {
  if (policyDirty) return;
  $("#p-max-tokens").value = p.max_tokens ?? 0;
  $("#p-scale").value = p.scale ?? 1;
  $("#p-max-scale").value = p.max_scale ?? 4;
  $("#p-px-token").value = p.px_per_token ?? 0;
  $("#p-move-every").value = p.move_every_sec ?? 0;
  $("#p-move-bad").value = p.move_bad_ratio ?? 0.5;
  $("#p-move-step").value = p.move_step ?? 20;
  $("#p-move-margin").value = p.move_margin ?? 8;
  $("#p-caption-scale").value = p.caption_scale ?? 1;
}

async function loadPolicy() {
  try {
    const p = await api("/admin/api/policy");
    policyDirty = false;
    fillPolicy(p);
  } catch (_) {}
}

$("#policy-reload").addEventListener("click", () => { policyDirty = false; loadPolicy(); });

$("#policy-save").addEventListener("click", async () => {
  const msg = $("#policy-msg");
  msg.textContent = "";
  msg.className = "policy-msg";
  const body = {
    max_tokens: Number($("#p-max-tokens").value) || 0,
    scale: Number($("#p-scale").value) || 1,
    max_scale: Number($("#p-max-scale").value) || 1,
    px_per_token: Number($("#p-px-token").value) || 0,
    move_every_sec: Number($("#p-move-every").value) || 0,
    move_bad_ratio: Number($("#p-move-bad").value) || 0,
    move_step: Number($("#p-move-step").value) || 0,
    move_margin: Number($("#p-move-margin").value) || 0,
    caption_scale: Number($("#p-caption-scale").value) || 0,
  };
  const pass = await askPassword("保存绘制策略会立即影响当前机器人，请输入管理员密码确认。");
  if (pass === null) return;
  body.password = pass;
  try {
    const d = await api("/admin/api/policy", { method: "POST", body: JSON.stringify(body) });
    msg.textContent = "已保存并生效";
    policyDirty = false;
    fillPolicy(d.policy || body);
  } catch (e) {
    msg.textContent = e.message;
    msg.className = "policy-msg err";
  }
});

/* ---------- tokens ---------- */

async function loadTokens() {
  let d;
  try { d = await api("/admin/api/tokens"); } catch (_) { return; }
  const list = d.tokens || [];
  const body = $("#token-body");
  body.innerHTML = "";
  $("#token-empty").classList.toggle("hidden", list.length > 0);
  for (const t of list) {
    const tr = document.createElement("tr");
    const cls = t.status === "bound" ? "ok" : t.status === "invalid" ? "err" : "warn";
    const source = t.from_key
      ? '<span class="pill ok">Access Key</span>'
      : '<span class="pill">手动/申请</span>';
    tr.innerHTML =
      `<td class="mono">${escapeHTML(t.masked)}</td>` +
      `<td>${source}</td>` +
      `<td><span class="pill ${cls}">${escapeHTML(t.status)}</span></td>` +
      `<td class="mono">${t.entries < 0 ? "—" : t.entries}</td>` +
      `<td class="mono">${fmtTime(t.added)}</td>` +
      `<td><button class="danger" data-id="${escapeHTML(t.id)}">删除</button></td>`;
    body.appendChild(tr);
  }
  body.querySelectorAll("button[data-id]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const pass = await askPassword("删除 token 会把它从绘制队列中移除，请输入管理员密码确认。");
      if (pass === null) return;
      try {
        await api("/admin/api/tokens/item?id=" + encodeURIComponent(btn.dataset.id), {
          method: "DELETE",
          body: JSON.stringify({ password: pass }),
        });
        loadTokens();
        loadOverview();
      } catch (e) { alert(e.message); }
    });
  });
}

$("#tokens-refresh").addEventListener("click", loadTokens);

$("#tokens-purge-invalid").addEventListener("click", async () => {
  const pass = await askPassword("将删除所有由 Access Key 换取、且已被服务器判定为无效的 token，并从绘制队列中移除。请输入管理员密码确认。");
  if (pass === null) return;
  try {
    const d = await api("/admin/api/tokens/purge-invalid", {
      method: "POST",
      body: JSON.stringify({ password: pass }),
    });
    alert(d.removed ? `已删除 ${d.removed} 个失效 token` : "没有失效的免验证 token");
    loadTokens();
    loadOverview();
  } catch (e) { alert(e.message); }
});

$("#token-add").addEventListener("click", async () => {
  const raw = $("#token-input").value;
  const tokens = raw.split(/[\s,;，；]+/).map((s) => s.trim()).filter(Boolean);
  if (tokens.length === 0) return;
  const ul = $("#token-results");
  ul.innerHTML = "";
  const pass = await askPassword("批量添加 token 会立即加入绘制队列，请输入管理员密码确认。");
  if (pass === null) return;
  try {
    const d = await api("/admin/api/tokens", { method: "POST", body: JSON.stringify({ tokens, password: pass }) });
    for (const res of d.results || []) {
      const li = document.createElement("li");
      const cls = res.ok ? (res.status === "queued" ? "ok" : "warn") : "err";
      li.innerHTML = `<span class="dot ${cls}"></span><span class="mono">${escapeHTML(res.masked || "—")}</span>` +
        `<span>${escapeHTML(res.message || "")}</span>`;
      ul.appendChild(li);
    }
    $("#token-input").value = "";
    loadTokens();
    loadOverview();
  } catch (e) {
    const li = document.createElement("li");
    li.innerHTML = `<span class="dot err"></span><span>${escapeHTML(e.message)}</span>`;
    ul.appendChild(li);
  }
});

/* ---------- access keys ---------- */

async function loadKeys() {
  let d;
  try { d = await api("/admin/api/keys"); } catch (_) { return; }
  const list = d.keys || [];
  const body = $("#key-body");
  body.innerHTML = "";
  $("#key-empty").classList.toggle("hidden", list.length > 0);
  for (const k of list) {
    const tr = document.createElement("tr");
    const state = k.invalid ? "无效" : (k.token ? "已换取 token" : "待申请");
    const cls = k.invalid ? "err" : (k.token ? "ok" : "warn");
    const key = escapeHTML(k.key);
    tr.innerHTML =
      `<td class="mono">${key}</td>` +
      `<td class="mono">${k.uid}</td>` +
      `<td><span class="pill ${cls}">${state}</span></td>` +
      `<td class="mono">${fmtTime(k.added)}</td>` +
      `<td>` +
      `<button data-action="verify" data-key="${key}">校验</button> ` +
      `<button data-action="mark" data-key="${key}" data-invalid="${k.invalid ? 1 : 0}">${k.invalid ? "标记有效" : "标记无效"}</button> ` +
      `<button class="danger" data-action="delete" data-key="${key}">删除</button>` +
      `</td>`;
    body.appendChild(tr);
  }
  body.querySelectorAll("button[data-action]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const key = btn.dataset.key;
      const action = btn.dataset.action;
      if (action === "delete") {
        const pass = await askPassword("删除 Access Key 后将无法再凭它申请 token，请输入管理员密码确认。");
        if (pass === null) return;
        try {
          await api("/admin/api/keys?key=" + encodeURIComponent(key), {
            method: "DELETE",
            body: JSON.stringify({ password: pass }),
          });
          loadKeys();
          loadOverview();
        } catch (e) { alert(e.message); }
        return;
      }
      if (action === "verify") {
        const pass = await askPassword("校验会用该 Access Key 向官方服务器换取新 token，旧 token 可能失效；仅在正式阶段可用。请输入管理员密码确认。");
        if (pass === null) return;
        try {
          const d = await api("/admin/api/keys/verify", {
            method: "POST",
            body: JSON.stringify({ password: pass, key }),
          });
          const r = d.result || {};
          alert(r.ok ? "校验通过，已换取新 token" : (r.message || "校验失败"));
          loadKeys();
          loadTokens();
          loadOverview();
        } catch (e) { alert(e.message); }
        return;
      }
      if (action === "mark") {
        const invalid = btn.dataset.invalid !== "1";
        const pass = await askPassword(invalid
          ? "标记为无效后，自动重新申请会跳过该 Key；仍可手动校验恢复。请输入管理员密码确认。"
          : "将该 Key 标记为有效？请输入管理员密码确认。");
        if (pass === null) return;
        try {
          await api("/admin/api/keys/invalid", {
            method: "POST",
            body: JSON.stringify({ password: pass, key, invalid }),
          });
          loadKeys();
        } catch (e) { alert(e.message); }
      }
    });
  });
}

$("#keys-refresh").addEventListener("click", loadKeys);

$("#keys-purge-invalid").addEventListener("click", async () => {
  const pass = await askPassword("将删除所有标记为无效的 Access Key（已换到的 token 保留）。请输入管理员密码确认。");
  if (pass === null) return;
  try {
    const d = await api("/admin/api/keys/purge-invalid", {
      method: "POST",
      body: JSON.stringify({ password: pass }),
    });
    alert(d.removed ? `已删除 ${d.removed} 个无效 Access Key` : "没有无效 Access Key");
    loadKeys();
    loadOverview();
  } catch (e) { alert(e.message); }
});

$("#keys-reclaim").addEventListener("click", async () => {
  const btn = $("#keys-reclaim");
  const pass = await askPassword("重新申请会为每个 Access Key 换取新 token，旧 token 可能失效，请输入管理员密码确认。");
  if (pass === null) return;
  btn.disabled = true;
  try {
    const d = await api("/admin/api/reclaim", {
      method: "POST",
      body: JSON.stringify({ password: pass }),
    });
    const list = d.results || [];
    alert(list.length === 0 ? "所有 Access Key 都已换过 token" : `已处理 ${list.length} 个 Access Key`);
    loadKeys();
    loadTokens();
    loadOverview();
  } catch (e) {
    alert(e.message);
  }
  btn.disabled = false;
});

/* ---------- test-phase bulk claim ---------- */

let testClaimTimer = null;
let testClaimWasRunning = false;

function stopTestClaimPolling() {
  if (testClaimTimer) {
    clearInterval(testClaimTimer);
    testClaimTimer = null;
  }
}

async function loadTestClaim() {
  let d;
  try { d = await api("/admin/api/test-claim"); } catch (_) { return; }
  const msg = $("#test-claim-msg");
  const btn = $("#test-claim-btn");
  if (d.running) {
    testClaimWasRunning = true;
    btn.disabled = true;
    msg.className = "policy-msg";
    msg.textContent = `申请中 ${d.done}/${d.count}（成功 ${d.ok}，失败 ${d.failed}）… ${d.message || ""}`;
    if (!testClaimTimer) testClaimTimer = setInterval(loadTestClaim, 2000);
    return;
  }
  btn.disabled = false;
  stopTestClaimPolling();
  if (testClaimWasRunning) {
    testClaimWasRunning = false;
    msg.className = d.failed > 0 ? "policy-msg err" : "policy-msg";
    msg.textContent = `已完成：成功 ${d.ok}，失败 ${d.failed}。${d.message || ""}`;
    loadTokens();
    loadOverview();
  } else if (d.message) {
    msg.textContent = d.message;
  }
}

$("#test-claim-btn").addEventListener("click", async () => {
  const msg = $("#test-claim-msg");
  const count = Number($("#test-claim-count").value) || 0;
  const uid = Number($("#test-claim-uid").value) || 0;
  msg.className = "policy-msg";
  msg.textContent = "";
  if (count < 1 || uid < 1) {
    msg.className = "policy-msg err";
    msg.textContent = "请填写数量与起始 UID";
    return;
  }
  const pass = await askPassword(`将从 UID ${uid} 起连续申请 ${count} 个 token，请输入管理员密码确认。`);
  if (pass === null) return;
  try {
    const d = await api("/admin/api/test-claim", {
      method: "POST",
      body: JSON.stringify({ count, uid, password: pass }),
    });
    msg.textContent = `已开始，共 ${d.count} 个，后台申请中…`;
    loadTestClaim();
  } catch (e) {
    msg.className = "policy-msg err";
    msg.textContent = e.message;
  }
});

$("#test-claim-refresh").addEventListener("click", loadTestClaim);

/* ---------- credential lookup ---------- */

const LOOKUP_STATUS = {
  bound: ["已绑定", "ok"],
  invalid: ["无效", "err"],
  queued: ["排队中", "warn"],
};

function lookupStatus(status) {
  const s = LOOKUP_STATUS[status] || [status || "未知", "warn"];
  return `<span class="pill ${s[1]}">${escapeHTML(s[0])}</span>`;
}

function lookupField(label, value) {
  return `<div><dt>${label}</dt><dd>${value}</dd></div>`;
}

async function doLookup() {
  const raw = $("#lookup-input").value.trim();
  const box = $("#lookup-result");
  const meta = $("#lookup-meta");
  meta.textContent = "";
  box.classList.remove("hidden");
  if (!raw) {
    box.innerHTML = '<p class="empty" style="margin:0">请输入 token 或 Access Key。</p>';
    return;
  }
  let d;
  try {
    d = await api("/admin/api/lookup?q=" + encodeURIComponent(raw));
  } catch (e) {
    box.innerHTML = `<p class="empty" style="margin:0">${escapeHTML(e.message)}</p>`;
    return;
  }
  if (!d.found) {
    const msg = d.kind === "token"
      ? "token 格式正确，但还没有提交过。"
      : "没有找到匹配的 token 或 Access Key。";
    box.innerHTML = `<p class="empty" style="margin:0">${msg}</p>`;
    return;
  }
  const t = d.token;
  const k = d.key;
  let html = '<div class="lookup-head">' +
    `<span class="pill ${d.kind === "key" ? "warn" : "ok"}">${d.kind === "key" ? "Access Key" : "Token"}</span>` +
    '<span class="hint" style="margin:0">自动识别结果</span></div><dl class="lookup-grid">';
  if (k) {
    html += lookupField("Access Key", `<span class="mono">${escapeHTML(k.key)}</span>`);
    html += lookupField("洛谷 UID", `<span class="mono">${k.uid || "—"}</span>`);
    html += lookupField("Key 添加时间", `<span class="mono">${fmtTime(k.added)}</span>`);
    html += lookupField("换取 token 时间", `<span class="mono">${fmtTime(k.claimed)}</span>`);
  }
  if (t) {
    html += lookupField("Token", `<span class="mono">${escapeHTML(t.token || t.masked)}</span>`);
    html += lookupField("状态", lookupStatus(t.status));
    html += lookupField("Token 添加时间", `<span class="mono">${fmtTime(t.added)}</span>`);
    html += lookupField("日志条数", `<span class="mono">${t.entries}</span>`);
  } else if (k) {
    html += lookupField("Token", k.token
      ? `<span class="mono">${escapeHTML(k.token)}</span> <span class="pill err">未入库</span>`
      : "尚未换取");
  }
  html += "</dl>";
  if (t && t.token) {
    html += '<div class="lookup-actions"><button class="link-btn" id="lookup-log">查看该 token 的落笔日志</button></div>';
  }
  box.innerHTML = html;
  const logBtn = $("#lookup-log");
  if (logBtn) {
    logBtn.addEventListener("click", () => {
      $("#log-token").value = t.token;
      loadLog();
      $("#log-token").scrollIntoView({ behavior: "smooth", block: "center" });
    });
  }
}

$("#lookup-btn").addEventListener("click", doLookup);
$("#lookup-input").addEventListener("keydown", (e) => {
  if (e.key === "Enter") { e.preventDefault(); doLookup(); }
});

/* ---------- paint log ---------- */

async function loadLog() {
  const raw = $("#log-token").value.trim();
  const table = $("#log-table");
  const tbody = table.querySelector("tbody");
  tbody.innerHTML = "";
  $("#log-empty").classList.remove("hidden");
  $("#log-meta").textContent = "";
  if (!raw) {
    $("#log-empty").textContent = "输入 token 或 Access Key 查看记录。";
    return;
  }
  let d;
  try {
    d = await api("/admin/api/logs?token=" + encodeURIComponent(raw));
  } catch (e) {
    $("#log-meta").textContent = e.message;
    return;
  }
  if (!d.found) {
    $("#log-empty").textContent = d.message || "没有这个 token 的记录。";
    return;
  }
  $("#log-empty").classList.add("hidden");
  $("#log-meta").textContent =
    `${d.key ? d.key + " · " : ""}${d.token.masked} · ${d.token.status} · ${d.token.entries.length} 条记录`;
  for (const e of d.token.entries) {
    const tr = document.createElement("tr");
    let coord = "—", colorCell = "—", detail = "", event = "绘制";
    if (e.k === "bind") {
      event = "绑定";
      detail = `槽位 ${e.s}`;
    } else {
      const x = e.i % d.token.w;
      const y = Math.floor(e.i / d.token.w);
      coord = `<span class="mono">${x}, ${y}</span>`;
      const hex = colorOf(e.c);
      colorCell = `<span class="swatch" style="background:${hex}"></span><span class="mono">${hex}</span>`;
      if (e.r === 0) detail = `tick ${e.n}`;
      else if (e.r === 1) detail = `约 ${(e.v / 1e6).toFixed(2)}s 后重试`;
      else detail = `槽位 ${e.s}`;
    }
    const cls = e.r === 0 ? "ok" : e.r === 1 ? "warn" : "err";
    const label = e.k === "bind" ? (e.r === 0 ? "绑定成功" : "绑定失败") : (STATUS_TEXT[e.r] || `结果 ${e.r}`);
    tr.innerHTML =
      `<td class="mono">${new Date(e.t).toLocaleTimeString("zh-CN", { hour12: false })}</td>` +
      `<td>${event}</td><td>${coord}</td><td>${colorCell}</td>` +
      `<td><span class="pill ${cls}">${escapeHTML(label)}</span></td>` +
      `<td class="mono">${escapeHTML(detail)}</td>`;
    tbody.appendChild(tr);
  }
}

$("#log-btn").addEventListener("click", loadLog);

/* ---------- password ---------- */

$("#pwd-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const msg = $("#pwd-msg");
  msg.textContent = "";
  msg.className = "policy-msg";
  try {
    await api("/admin/api/password", {
      method: "POST",
      body: JSON.stringify({ old: $("#pwd-old").value, new: $("#pwd-new").value }),
    });
    msg.textContent = "密码已修改，请重新登录";
    $("#pwd-old").value = "";
    $("#pwd-new").value = "";
    setTimeout(() => { showLogin(); }, 1200);
  } catch (err) {
    msg.textContent = err.message;
    msg.className = "policy-msg err";
  }
});

/* ---------- boot ---------- */

function loadAll() {
  loadOverview();
  loadPolicy();
  loadTokens();
  loadKeys();
  loadTestClaim();
}

checkSession();
setInterval(() => {
  if (!$("#admin-app").classList.contains("hidden")) loadOverview();
}, 8000);
