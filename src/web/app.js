'use strict';
const load = (k) => { try { return localStorage.getItem(k); } catch (_) { return null; } };
const save = (k, v) => { try { localStorage.setItem(k, v); } catch (_) { return false; } return true; };
const blankAdd = () => ({ existing: '', name: '', account: '', guarded: false, accept: '', tags: '', desks: true, others: [] });
const S = {
  info: null, agents: [], tasks: [], desks: {}, sessions: [], repos: new Map(), grave: [], live: false, loaded: false,
  view: 'floor', machine: null, openTask: null, addOpen: false, sel: null, repo: 'all', mfilter: 'all', working: false, dirty: false, q: '',
  sort: { key: 'cost', dir: -1 }, tfilter: '', raw: false, arm: null, note: null, menu: false, pickMenu: null, closing: null,
  toast: null, raising: null, copied: null, cancelArm: false, danger: false, add: blankAdd(), token: null,
  out: { id: null, chunks: [], seq: 0, ver: 0, loading: false, pending: [] }, full: null,
  card: load('hm_card') === 'a' ? 'a' : 'b', group: load('hm_group') === '1', cols: { a: 2, b: 2 }, open: new Set(), details: false, ccDetails: false,
};
try { for (const name of JSON.parse(sessionStorage.getItem('hm_open') || '[]')) S.open.add(String(name)); } catch (_) { S.open.clear(); }
try { S.details = sessionStorage.getItem('hm_details') === '1'; S.ccDetails = sessionStorage.getItem('hm_cc_details') === '1'; } catch (_) { S.details = false; }
const $ = (s) => document.querySelector(s);
const esc = (s) => String(s == null ? '' : s).replace(/[&<>"'`]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;', '`': '&#96;' }[c]));
const enc = encodeURIComponent;
const int = (v) => { const n = Number(v); return Number.isFinite(n) ? n : 0; };
const str = (v) => (v == null ? '' : String(v));
const arr = (v) => (Array.isArray(v) ? v : []);
const obj = (v) => (v && typeof v === 'object' ? v : {});
const RANK = { waiting: 0, working: 1, idle: 2 };
const LABEL = { waiting: 'Needs you', working: 'Working', idle: 'Idle' };
const DONE = ['succeeded', 'failed', 'timeout', 'cancelled'];

function tok(n) {
  if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B';
  if (n >= 1e6) return (n / 1e6).toFixed(1) + 'M';
  if (n >= 1e3) return Math.round(n / 1e3) + 'k';
  return String(n || 0);
}
function usd(n) { return '$' + (n >= 1000 ? Math.round(n).toLocaleString('en-US') : n.toFixed(2)); }
function dur(ms) {
  const m = Math.max(0, Math.floor(ms / 60000));
  if (m < 1) return 'under 1m';
  if (m < 60) return m + 'm';
  const h = Math.floor(m / 60);
  if (h < 48) return h + 'h ' + (m % 60) + 'm';
  return Math.floor(h / 24) + 'd ' + (h % 24) + 'h';
}
const ago = (t) => (t ? dur(Date.now() - t) + ' ago' : 'never');
function agoS(unix) {
  if (!unix) return '-';
  const s = Math.max(0, Math.floor(Date.now() / 1000 - unix));
  if (s < 60) return s + 's ago';
  if (s < 3600) return Math.floor(s / 60) + 'm ago';
  if (s < 86400) return Math.floor(s / 3600) + 'h ago';
  return Math.floor(s / 86400) + 'd ago';
}
function span(s) {
  if (s < 90) return Math.max(0, Math.round(s)) + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm';
  if (s < 86400) return Math.floor(s / 3600) + 'h ' + Math.floor((s % 3600) / 60) + 'm';
  return Math.floor(s / 86400) + 'd ' + Math.floor((s % 86400) / 3600) + 'h';
}
function fmtBytes(n) {
  if (!n) return '0';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (n >= 100 ? Math.round(n) : n.toFixed(1)) + ' ' + units[i];
}

const PRICES = [
  [/^claude-(fable|mythos)-5-2/, [8, 40, 0.2]],
  [/^claude-(fable|mythos)-5/, [10, 50, 0.25]],
  [/^claude-opus-5-5/, [4, 20, 0.2]],
  [/^claude-opus-(5|4-[5-8])/, [5, 25, 0.5]],
  [/^claude-sonnet-5-5/, [2, 10, 0.1]],
  [/^claude-sonnet-5/, [2, 10, 0.2]],
  [/^claude-sonnet-4/, [3, 15, 0.3]],
  [/^claude-haiku-5/, [0.1, 0.5, 0.01]],
  [/^claude-haiku-4/, [1, 5, 0.1]],
];
function costOf(model, u) {
  const hit = PRICES.find(([re]) => re.test(model));
  const p = hit ? hit[1] : [5, 25, 0.5];
  return { usd: (u.in * p[0] + u.out * p[1] + u.cacheRead * p[2] + u.cacheWrite5m * p[0] * 1.25 + u.cacheWrite1h * p[0] * 2) / 1e6, known: !!hit };
}
function prettyModel(id) {
  const m = /^claude-([a-z]+)-(\d+)(?:-(\d+))?/.exec(id || '');
  if (!m) return id || 'unknown';
  return m[1][0].toUpperCase() + m[1].slice(1) + ' ' + m[2] + (m[3] && m[3].length < 3 ? '.' + m[3] : '');
}
function priced(usage) {
  const t = { in: 0, fresh: 0, cacheRead: 0, cacheWrite: 0, out: 0, thinking: 0 };
  const by = [];
  let cost = 0;
  let known = true;
  for (const u of usage || []) {
    const c = costOf(u.model, u);
    cost += c.usd;
    known = known && c.known;
    by.push({ model: prettyModel(u.model), cost: c.usd });
    t.fresh += u.in; t.cacheRead += u.cacheRead; t.cacheWrite += u.cacheWrite5m + u.cacheWrite1h; t.out += u.out; t.thinking += u.thinking;
  }
  t.in = t.fresh + t.cacheRead + t.cacheWrite;
  by.sort((x, y) => y.cost - x.cost);
  return { tokens: t, cost, costPriced: known, costByModel: by };
}

const agent = (name) => S.agents.find((a) => a.name === name);
const hasDesks = (a) => a.modules.includes('desks');
const agentVersion = (a) => str(a.meta.version) || 'unknown';
const isStale = (a) => !!(S.info && S.info.version) && agentVersion(a) !== S.info.version;
const repoOf = (s) => S.repos.get(s.machine + '|' + s.repoKey);
const shq = (v) => "'" + String(v).replace(/'/g, "'\\''") + "'";
const since = (t) => (t ? dur(Date.now() - t) : 'an unknown time');

function normStats(v) {
  if (!v || typeof v !== 'object') return null;
  return {
    os_version: str(v.os_version), num_cpu: int(v.num_cpu), load: arr(v.load).map(int), mem_total: int(v.mem_total), mem_free: int(v.mem_free), host_uptime: int(v.host_uptime), collected_at: int(v.collected_at),
    disks: arr(v.disks).map((d) => ({ mount: str(obj(d).mount), total: int(obj(d).total), free: int(obj(d).free) })),
  };
}
function normAgent(v) {
  const a = obj(v);
  const meta = {};
  for (const [k, x] of Object.entries(obj(a.meta))) meta[k] = str(x);
  return {
    id: str(a.id), name: str(a.name), hostname: str(a.hostname), ip: str(a.ip), os: str(a.os), arch: str(a.arch), account: str(a.account),
    accept_accounts: arr(a.accept_accounts).map(str), tags: arr(a.tags).map(str), runners: arr(a.runners).map(str), modules: arr(a.modules).map(str), meta,
    stats: normStats(a.stats), max_parallel: int(a.max_parallel), registered_at: int(a.registered_at), last_seen: int(a.last_seen), online: !!a.online,
  };
}
function normTask(v) {
  const t = obj(v);
  return {
    id: str(t.id), prompt: str(t.prompt), runner: str(t.runner), target_name: str(t.target_name), target_account: str(t.target_account), target_tags: arr(t.target_tags).map(str),
    workdir: str(t.workdir), model: str(t.model), permission_mode: str(t.permission_mode), status: str(t.status), agent_name: str(t.agent_name), submitted_by: str(t.submitted_by),
    run_at: int(t.run_at), expires_at: int(t.expires_at), created_at: int(t.created_at), started_at: int(t.started_at), finished_at: int(t.finished_at),
    exit_code: t.exit_code == null ? null : int(t.exit_code), error: str(t.error),
  };
}
function normInfo(v) {
  const i = obj(v);
  const day = obj(i.tasks_24h);
  const counts = {};
  for (const [k, x] of Object.entries(obj(i.task_counts))) counts[k] = int(x);
  return {
    version: str(i.version), hostname: str(i.hostname), os: str(i.os), arch: str(i.arch), started_at: int(i.started_at), stats: normStats(i.stats) || normStats({}),
    task_counts: counts, tasks_total: int(i.tasks_total), streams: int(i.streams), db_bytes: int(i.db_bytes),
    tasks_24h: { total: int(day.total), succeeded: int(day.succeeded), failed: int(day.failed), avg_seconds: int(day.avg_seconds) },
  };
}
const normUsage = (v) => arr(v).map((u) => ({ model: str(obj(u).model), in: int(obj(u).in), out: int(obj(u).out), thinking: int(obj(u).thinking), cacheRead: int(obj(u).cacheRead), cacheWrite5m: int(obj(u).cacheWrite5m), cacheWrite1h: int(obj(u).cacheWrite1h) }));
function normSession(v) {
  const s = obj(v);
  const recap = obj(s.recap);
  const id = str(s.id);
  return {
    id, pid: int(s.pid), name: str(s.name) || id.slice(0, 8), cwd: str(s.cwd), configDir: str(s.configDir), repoKey: str(s.repoKey), repoName: str(s.repoName),
    status: Object.prototype.hasOwnProperty.call(RANK, s.status) ? s.status : 'idle', version: str(s.version), startedAt: int(s.startedAt), statusSince: int(s.statusSince), lastActivity: int(s.lastActivity),
    model: str(s.model), effort: str(s.effort), permissionMode: str(s.permissionMode), branch: str(s.branch), task: str(s.task), lastPrompt: str(s.lastPrompt), prompts: int(s.prompts),
    ctx: { tokens: int(obj(s.ctx).tokens), limit: int(obj(s.ctx).limit) }, usage: normUsage(s.usage), activity: str(s.activity),
    agents: { total: int(obj(s.agents).total), running: arr(obj(s.agents).running).map(str) }, tools: arr(s.tools).map((x) => ({ name: str(obj(x).name), n: int(obj(x).n) })),
    touched: arr(s.touched).map(str), touchedCount: int(s.touchedCount), touchedDirty: int(s.touchedDirty),
    recap: recap.text ? { text: str(recap.text), at: int(recap.at), stale: !!recap.stale } : null, transcript: str(s.transcript), control: !!s.control,
  };
}
function normRepo(v) {
  const r = obj(v);
  const lc = r.lastCommit && typeof r.lastCommit === 'object' ? r.lastCommit : null;
  return {
    key: str(r.key), name: str(r.name), path: str(r.path), isRepo: !!r.isRepo, sessions: arr(r.sessions).map(str), branch: str(r.branch), upstream: str(r.upstream),
    ahead: int(r.ahead), behind: int(r.behind), dirty: int(r.dirty), staged: int(r.staged), untracked: int(r.untracked), add: int(r.add), del: int(r.del),
    files: arr(r.files).map((f) => ({ st: str(obj(f).st), staged: !!obj(f).staged, path: str(obj(f).path) })), unpushed: arr(r.unpushed).map((c) => ({ hash: str(obj(c).hash), subject: str(obj(c).subject) })),
    lastCommit: lc ? { hash: str(lc.hash), subject: str(lc.subject), when: Number(lc.at) > 0 ? ago(Number(lc.at)) : str(lc.when) } : null,
  };
}
function normGrave(v) {
  const g = obj(v);
  return { id: str(g.id), name: str(g.name) || str(g.id).slice(0, 8), cwd: str(g.cwd), repoName: str(g.repoName), gone: !!g.gone, endedAt: int(g.endedAt), model: str(g.model), lastPrompt: str(g.lastPrompt), recap: str(g.recap), prompts: int(g.prompts), usage: normUsage(g.usage) };
}
function normSnap(v) {
  const d = obj(v);
  return { herdr: !!d.herdr, sessions: arr(d.sessions).map(normSession), repos: arr(d.repos).map(normRepo), grave: arr(d.grave).map(normGrave) };
}

function derive() {
  S.sessions = [];
  S.grave = [];
  S.repos = new Map();
  for (const a of S.agents) {
    const d = S.desks[a.name];
    if (!d || !hasDesks(a)) continue;
    for (const g of d.grave) S.grave.push(Object.assign({}, g, { machine: a.name, key: a.name + '/' + g.id, modelName: prettyModel(g.model), cost: priced(g.usage).cost }));
    if (!a.online) continue;
    for (const r of d.repos) S.repos.set(a.name + '|' + r.key, r);
    for (const s of d.sessions) {
      const x = Object.assign({}, s, priced(s.usage), { machine: a.name, key: a.name + '/' + s.id, modelName: s.model ? prettyModel(s.model) : 'unknown', herdr: d.herdr });
      x.ctx = { tokens: s.ctx.tokens, limit: s.ctx.limit, pct: s.ctx.limit ? Math.min(100, Math.round((s.ctx.tokens / s.ctx.limit) * 100)) : 0 };
      S.sessions.push(x);
    }
  }
  S.grave.sort((a, b) => b.endedAt - a.endedAt);
}

function syncAttrs(a, b) {
  for (const at of [...a.attributes]) if (!b.hasAttribute(at.name)) a.removeAttribute(at.name);
  for (const at of [...b.attributes]) if (a.getAttribute(at.name) !== at.value) a.setAttribute(at.name, at.value);
}
function morph(a, b) {
  let x = a.firstChild;
  let y = b.firstChild;
  while (y) {
    const ny = y.nextSibling;
    if (!x) a.appendChild(y);
    else {
      const nx = x.nextSibling;
      if (x.nodeType !== y.nodeType || x.nodeName !== y.nodeName) a.replaceChild(y, x);
      else if (x.nodeType === 3) { if (x.nodeValue !== y.nodeValue) x.nodeValue = y.nodeValue; }
      else if (x.nodeType === 1) {
        const key = y.getAttribute('data-static');
        if (key === null) { syncAttrs(x, y); morph(x, y); }
        else if (key !== x.getAttribute('data-static')) a.replaceChild(y, x);
      }
      x = nx;
    }
    y = ny;
  }
  while (x) { const nx = x.nextSibling; a.removeChild(x); x = nx; }
}
function patch(el, html) {
  const t = document.createElement('template');
  t.innerHTML = html;
  morph(el, t.content);
}

const ICON = {
  copy: '<rect width="14" height="14" x="8" y="8" rx="2" ry="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/>',
  terminal: '<polyline points="4 17 10 11 4 5"/><line x1="12" x2="20" y1="19" y2="19"/>',
  file: '<path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M10 9H8"/><path d="M16 13H8"/><path d="M16 17H8"/>',
  hash: '<line x1="4" x2="20" y1="9" y2="9"/><line x1="4" x2="20" y1="15" y2="15"/><line x1="10" x2="8" y1="3" y2="21"/><line x1="16" x2="14" y1="3" y2="21"/>',
  folder: '<path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>',
  check: '<path d="M20 6 9 17l-5-5"/>',
  down: '<path d="m6 9 6 6 6-6"/>',
  undo: '<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/>',
  power: '<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.77.04"/>',
  x: '<path d="M18 6 6 18"/><path d="m6 6 12 12"/>',
  plus: '<path d="M5 12h14"/><path d="M12 5v14"/>',
  send: '<path d="m22 2-7 20-4-9-9-4Z"/><path d="M22 2 11 13"/>',
  back: '<path d="m12 19-7-7 7-7"/><path d="M19 12H5"/>',
  server: '<rect width="20" height="8" x="2" y="2" rx="2" ry="2"/><rect width="20" height="8" x="2" y="14" rx="2" ry="2"/><line x1="6" x2="6.01" y1="6" y2="6"/><line x1="6" x2="6.01" y1="18" y2="18"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2"/><path d="M12 20v2"/><path d="m4.93 4.93 1.41 1.41"/><path d="m17.66 17.66 1.41 1.41"/><path d="M2 12h2"/><path d="M20 12h2"/><path d="m6.34 17.66-1.41 1.41"/><path d="m19.07 4.93-1.41 1.41"/>',
  moon: '<path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/>',
  monitor: '<rect width="20" height="14" x="2" y="3" rx="2"/><line x1="8" x2="16" y1="21" y2="21"/><line x1="12" x2="12" y1="17" y2="21"/>',
  code: '<polyline points="16 18 22 12 16 6"/><polyline points="8 6 2 12 8 18"/>',
  ban: '<circle cx="12" cy="12" r="10"/><path d="m4.9 4.9 14.2 14.2"/>',
  open: '<path d="M15 3h6v6"/><path d="M10 14 21 3"/><path d="M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
};
const icon = (name) => `<svg class="ic" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICON[name]}</svg>`;

const usedPct = (total, free) => (total ? Math.round(((total - free) / total) * 100) : 0);
const cpuPct = (st) => (st && st.load && st.load.length === 3 && st.num_cpu ? Math.min(100, Math.round((st.load[0] / st.num_cpu) * 100)) : null);
const level = (p) => (p >= 90 ? 'high' : p >= 75 ? 'mid' : '');
const bar = (p, cls) => `<progress class="meter ${cls || ''}" max="100" value="${p}"></progress>`;
const ctxBar = (s) => bar(s.ctx.pct, s.ctx.pct >= 85 ? 'high' : s.ctx.pct >= 60 ? 'mid' : '');
function verChip(a) {
  const stale = isStale(a);
  return `<span class="ver${stale ? ' stale' : ''}" title="${stale ? `The server publishes ${esc(S.info.version)}; this machine has not updated yet` : 'Running the build this server publishes'}">${esc(agentVersion(a))}${stale ? ' · stale' : ''}</span>`;
}
const osLine = (a) => (a.stats && a.stats.os_version) || `${a.os}/${a.arch}`;
const accountText = (a) => a.account + ((a.accept_accounts || []).length ? ' · guarded' : '');

function gitText(r, long) {
  if (!r || !r.isRepo) return 'no repo';
  if (!long) return (r.dirty ? r.dirty + ' dirty' : 'clean') + (r.ahead ? ' ↑' + r.ahead : '');
  return [r.dirty ? r.dirty + ' dirty' : 'clean', r.ahead ? r.ahead + ' ahead' : r.upstream ? 'pushed' : 'no upstream'].join(' · ');
}
const gitClass = (r) => (!r || !r.isRepo ? 'muted' : r.dirty ? 'warn' : r.ahead ? 'info' : 'ok');
const plate = (s) => `<span class="nm"><i class="dot ${s.status}"></i><span>${esc(s.name)}</span></span>`;
const subText = (s) => esc(s.status === 'idle' ? s.task : s.activity || s.task);

function visible(list, opts) {
  const q = S.q.trim().toLowerCase();
  return list.filter((s) => {
    const r = repoOf(s);
    if (opts && opts.repo && S.repo !== 'all' && s.repoKey !== S.repo) return false;
    if (opts && opts.machine && S.mfilter !== 'all' && s.machine !== S.mfilter) return false;
    if (S.working && s.status === 'idle') return false;
    if (S.dirty && !(r && r.dirty)) return false;
    if (q && ![s.name, s.task, s.repoName, s.branch, s.modelName, s.machine].some((v) => String(v || '').toLowerCase().includes(q))) return false;
    return true;
  }).sort((a, b) => RANK[a.status] - RANK[b.status] || a.name.localeCompare(b.name));
}

function botInd(s, pips) {
  const n = s.agents.running.length;
  if (!n) return '';
  const shown = Math.min(n, pips || 0);
  return `<span class="bots" title="${n} subagent${n === 1 ? '' : 's'} running · ${s.agents.total} started">${Sprite.html('bot', 'botg')}${shown ? `<span class="pips">${'<i></i>'.repeat(shown)}</span>${n > shown ? `<b class="n">+${n - shown}</b>` : ''}` : `<b class="n">${n}</b>`}</span>`;
}
const isOn = (s) => s.key === S.sel && S.view === 'machine';
function cardA(s) {
  const r = repoOf(s);
  return `<button class="card${isOn(s) ? ' on' : ''}" data-sel="${esc(s.key)}" aria-label="${esc(s.name)}, ${LABEL[s.status]}">
<span class="tag"><span>${esc(s.repoName)}</span>${botInd(s)}</span>${Desk.html(s, 'fill')}
<span class="plate">${plate(s)}<span class="sub">${subText(s)}</span></span>
${ctxBar(s)}
<span class="stats n"><span>ctx ${s.ctx.pct}%</span><span>${usd(s.cost)}</span><span class="${gitClass(r)}">${gitText(r)}</span></span>
</button>`;
}
const ctxClass = (s) => (s.ctx.pct >= 85 ? 'bad' : s.ctx.pct >= 60 ? 'warn' : 'muted');
const modeChip = (s) => (s.permissionMode === 'bypassPermissions' ? '<span class="bad" title="Permission mode bypassPermissions">bypass</span>' : s.permissionMode === 'plan' ? '<span class="info" title="Permission mode plan">plan</span>' : '');
function cardB(s) {
  const r = repoOf(s);
  return `<button class="cb is-${s.status}${isOn(s) ? ' on' : ''}" data-sel="${esc(s.key)}" aria-label="${esc(s.name)}, ${LABEL[s.status]}">
<span class="cb-top">${Desk.html(s, 'w72')}<span class="cb-id">${plate(s)}<span class="n muted clip">${esc(s.repoName)}${r && r.isRepo && s.branch ? ' · ' + esc(s.branch) : ''}</span>
<span class="cb-state st-${s.status}">${LABEL[s.status]} <span class="n muted">for ${since(s.statusSince)}</span></span></span></span>
<span class="cb-act">${subText(s)}</span>
<span class="cb-ctx">${ctxBar(s)}<span class="n ${ctxClass(s)}">ctx ${s.ctx.pct}% · ${tok(s.ctx.tokens)}</span></span>
<span class="cb-facts n"><span class="soft">${esc(s.modelName)}${s.effort ? ' · ' + esc(s.effort) : ''}</span><span class="grow"></span><span>${usd(s.cost)}</span><span class="${gitClass(r)}">${gitText(r)}</span></span>
<span class="cb-foot n"><span class="muted">${s.status === 'idle' ? 'last activity ' + ago(s.lastActivity) : s.prompts + ' prompt' + (s.prompts === 1 ? '' : 's') + ' · ' + s.agents.total + ' subagent' + (s.agents.total === 1 ? '' : 's')}</span>${modeChip(s)}<span class="grow"></span>${botInd(s, 5)}</span>
</button>`;
}
const card = (s) => (S.card === 'a' ? cardA(s) : cardB(s));

function vacant(kind, a) {
  const text = {
    empty: ['Nobody at a desk', 'No Claude Code sessions are running here. The machine still takes tasks.'],
    nomodule: ['Desks module is off', 'This machine runs tasks but does not report its Claude sessions. Set HIVEMIND_MODULES=desks on the agent and restart it to see its desks.'],
    offline: ['Lights out', `No heartbeat for ${agoS(a.last_seen).replace(' ago', '')}. Tasks targeted here wait until it wakes.`],
  }[kind];
  const over = kind === 'offline' ? Sprite.html('zzz', 'over zz') : kind === 'nomodule' ? Sprite.html('plug', 'over pl') : '';
  return `<div class="vacant v-${kind}"><span class="vscene">${Desk.html({ id: a.name, status: 'idle', agents: { running: [] } }, 'fill')}${over}</span><b>${text[0]}</b><span>${text[1]}</span></div>`;
}
const roomState = (a, count) => (!a.online ? 'offline' : !hasDesks(a) ? 'nomodule' : !count ? 'empty' : 'ok');

const roomLimit = () => { const c = Math.max(1, S.cols[S.card]); return c * Math.max(1, Math.round(4 / c)); };
function measureCols() {
  const first = document.querySelector('.rooms .room-body .card, .rooms .room-body .cb');
  const body = first ? first.parentElement : document.querySelector('.rooms .room-body');
  if (!body) return S.cols[S.card];
  const cs = getComputedStyle(body);
  const gap = parseFloat(cs.columnGap) || 12;
  const inner = body.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
  const unit = S.card === 'b' ? 290 : first ? first.getBoundingClientRect().width : 224;
  return Math.max(1, Math.floor((inner + gap) / (unit + gap)));
}
function roomMore(a, mine, limit, bodyId) {
  if (mine.length <= limit) return '';
  const open = S.open.has(a.name);
  const hidden = mine.slice(limit);
  const n = (st) => hidden.filter((s) => s.status === st).length;
  const parts = [];
  if (n('waiting')) parts.push(`<span class="warn">${n('waiting')} need${n('waiting') === 1 ? 's' : ''} you</span>`);
  if (n('working')) parts.push(`<span class="ok">${n('working')} working</span>`);
  if (n('idle')) parts.push(`<span>${n('idle')} idle</span>`);
  return `<button class="room-more" data-more="${esc(a.name)}" aria-expanded="${open}" aria-controls="${esc(bodyId)}">${icon('down')}<b>${open ? 'Show fewer' : 'Show all ' + mine.length}</b> <span class="n more-sum">· ${open ? `all ${mine.length} shown` : `${hidden.length} more: ${parts.join(', ')}`}</span></button>`;
}
function floorView() {
  if (!S.agents.length) return '<div class="empty">No machines are registered yet. Open the Machines tab and use Add machine.</div>';
  const list = visible(S.sessions);
  const narrowed = S.working || S.dirty || S.q.trim();
  const q = S.q.trim().toLowerCase();
  const order = { ok: 0, empty: 1, nomodule: 2, offline: 3 };
  const rooms = S.agents.map((a) => {
    const all = S.sessions.filter((s) => s.machine === a.name);
    return { a, all, list: list.filter((s) => s.machine === a.name), state: roomState(a, all.length) };
  }).filter((x) => !narrowed || x.list.length || (q && !S.working && !S.dirty && x.a.name.toLowerCase().includes(q)))
    .sort((x, y) => order[x.state] - order[y.state] || y.all.filter((s) => s.status === 'waiting').length - x.all.filter((s) => s.status === 'waiting').length || y.all.length - x.all.length || x.a.name.localeCompare(y.a.name));
  if (!rooms.length) return '<div class="empty">No desks match these filters.</div>';
  const limit = roomLimit();
  return `<div class="rooms mode-${S.card}">${rooms.map(({ a, all, list: found, state }) => {
    const n = (st) => all.filter((s) => s.status === st).length;
    const mine = [...found].sort((x, y) => RANK[x.status] - RANK[y.status] || y.lastActivity - x.lastActivity || x.name.localeCompare(y.name));
    const shown = S.open.has(a.name) ? mine : mine.slice(0, limit);
    const bodyId = 'room-' + a.id;
    const badges = [];
    if (!a.online) badges.push(`<span class="muted">offline · last seen ${agoS(a.last_seen)}</span>`);
    else {
      const cpu = cpuPct(a.stats);
      if (cpu !== null) badges.push(`<span class="${cpu >= 90 ? 'bad' : ''}">cpu ${cpu}%</span>`);
      if (a.stats && a.stats.mem_total) { const p = usedPct(a.stats.mem_total, a.stats.mem_free || 0); badges.push(`<span class="${p >= 90 ? 'bad' : ''}">mem ${p}%</span>`); }
    }
    if (state === 'ok') {
      if (n('working')) badges.push(`<span class="ok">${n('working')} working</span>`);
      if (n('waiting')) badges.push(`<span class="warn">${n('waiting')} need${n('waiting') === 1 ? 's' : ''} you</span>`);
      badges.push(`<span>${all.length} desk${all.length === 1 ? '' : 's'}</span><span>${usd(all.reduce((x, s) => x + s.cost, 0))}</span>`);
    } else if (state === 'nomodule') badges.push('<span class="muted">tasks only</span>');
    if (isStale(a)) badges.push(`<span class="warn">${esc(agentVersion(a))} · stale</span>`);
    return `<section class="room is-${state}"><a class="room-head" href="#/machine/${enc(a.name)}" title="Open ${esc(a.name)}">
<span class="room-title">${Sprite.html(Sprite.machine(a), 'msprite')}<h2>${esc(a.name)}</h2><i class="dot ${a.online ? 'working' : ''}" title="${a.online ? 'online' : 'offline'}"></i></span>
<span class="n muted room-sub">${esc(osLine(a))} · ${esc(accountText(a))} · ${esc(a.ip)}</span>
<span class="badges n">${badges.join('')}</span></a>
<div class="room-body" id="${esc(bodyId)}">${state !== 'ok' ? vacant(state, a) : mine.length ? shown.map(card).join('') : '<div class="empty">No desks match these filters.</div>'}</div>${state === 'ok' ? roomMore(a, mine, limit, bodyId) : ''}</section>`;
  }).join('')}</div>`;
}

const ACTS = [
  ['recap', 'Recap', 'Run /recap; the answer appears at the top of this panel', ''],
  ['compact', 'Compact', 'Run /compact to shrink the context', ''],
  ['clear', 'Clear', 'Run /clear: the session forgets its conversation', 'danger'],
  ['restart', 'Restart', 'Exit and resume the session in the same pane, for example after a Claude Code update', 'danger'],
];
function copyMenu(s, resume) {
  const items = [['resume', 'terminal', 'Resume command', resume], ['path', 'file', 'Transcript path', s.transcript], ['id', 'hash', 'Session id', s.id], ['cwd', 'folder', 'Working directory', s.cwd]].filter((i) => i[3]);
  return `<div class="menu-wrap"><button class="icon-btn${S.menu ? ' on' : ''}" data-menu aria-haspopup="menu" aria-expanded="${S.menu}" aria-label="Copy" title="Copy">${icon('copy')}</button>
${S.menu ? `<div class="menu" role="menu">${items.map(([k, ic, label, value]) => `<button role="menuitem" data-copy="${esc(value)}" data-key="${k}"${S.copied === k ? ' class="done"' : ''}>${icon(S.copied === k ? 'check' : ic)}<span>${S.copied === k ? 'Copied' : label}</span></button>`).join('')}</div>` : ''}</div><button class="icon-btn danger" data-close aria-label="Close session" title="Close session">${icon('power')}</button>`;
}
function controls(s) {
  const why = !s.herdr ? `herdr is not available on ${s.machine}, so prompt commands cannot be sent there. Close still works.` : !s.control ? 'Not in a herdr pane, so commands cannot be sent' : s.status !== 'idle' ? 'Commands are available when the session is idle' : '';
  const armed = S.arm && S.arm.id === s.key ? S.arm.action : null;
  const note = S.note && S.note.id === s.key ? S.note : null;
  return `<div class="btns">${ACTS.map(([a, label, title, cls]) => `<button class="btn ${cls}${armed === a ? ' armed' : ''}" data-act="${a}" title="${esc(why || title)}"${why ? ' disabled' : ''}>${armed === a ? 'Confirm?' : label}</button>`).join('')}</div>
<div class="note ${note ? (note.ok ? 'ok' : 'bad') : 'muted'}">${esc(note ? note.text : why || `Commands go through the agent on ${s.machine} into the session's terminal. Compact, Clear and Restart ask for a second click.`)}</div>`;
}
async function sendAction(machine, session, action) {
  try {
    const out = obj(await api(`/api/agents/${enc(machine)}/modules/desks/actions`, { method: 'POST', body: JSON.stringify({ session, action }) }));
    return { ok: !!out.ok, message: str(out.message) || (out.ok ? 'Done' : 'Failed') };
  } catch (e) {
    return { ok: false, message: e.status ? `Request refused (${e.status}): ${e.message}` : e.message };
  }
}
let armTimer = null;
async function act(action) {
  const s = S.sessions.find((x) => x.key === S.sel);
  if (!s) return;
  if (action !== 'recap' && !(S.arm && S.arm.id === s.key && S.arm.action === action)) {
    S.arm = { id: s.key, action };
    clearTimeout(armTimer);
    armTimer = setTimeout(() => { S.arm = null; render(); }, 4000);
    render();
    return;
  }
  clearTimeout(armTimer);
  S.arm = null;
  S.note = { id: s.key, ok: true, text: 'Sending…' };
  render();
  const out = await sendAction(s.machine, s.id, action);
  S.note = { id: s.key, ok: out.ok, text: out.message };
  render();
}

function detail(s) {
  const r = repoOf(s);
  const t = s.tokens;
  const mates = r ? r.sessions.filter((id) => id !== s.id).map((id) => S.sessions.find((x) => x.id === id && x.machine === s.machine)).filter(Boolean) : [];
  const touched = new Set(s.touched);
  let repo = '<div class="muted">Not a git repository.</div>';
  if (r && r.isRepo) {
    const files = [...r.files].sort((a, b) => touched.has(b.path) - touched.has(a.path));
    repo = `<div class="n"><span class="${r.dirty ? 'warn' : 'ok'}">${r.dirty ? r.dirty + ' files uncommitted' : 'Nothing uncommitted'}</span>${r.dirty ? ` · <span class="ok">+${r.add}</span> <span class="bad">−${r.del}</span>` : ''}</div>
${r.dirty ? `<div class="muted">${s.touchedDirty} of them edited by this session${r.staged ? ` · ${r.staged} staged` : ''}${r.untracked ? ` · ${r.untracked} untracked` : ''}</div>` : ''}
<div class="list n">${files.slice(0, 10).map((f) => `<div title="${esc(f.path)}"><span class="${f.st === '?' || f.st === 'A' ? 'ok' : f.st === 'D' ? 'bad' : 'warn'}">${esc(f.st)}</span> ${touched.has(f.path) ? '<span class="info">●</span> ' : ''}${esc(f.path)}</div>`).join('')}${files.length > 10 ? `<div class="muted">and ${files.length - 10} more</div>` : ''}</div>
<hr>
<div class="n ${r.ahead ? 'info' : ''}">${!r.upstream ? 'No upstream branch' : r.ahead ? r.ahead + ' commits not pushed' : 'Everything pushed'}${r.behind ? ` · ${r.behind} behind` : ''}</div>
<div class="list n">${r.unpushed.slice(0, 6).map((c) => `<div title="${esc(c.subject)}"><span class="info">${esc(c.hash)}</span> ${esc(c.subject)}</div>`).join('')}${r.unpushed.length > 6 ? `<div class="muted">and ${r.unpushed.length - 6} more</div>` : ''}</div>
${r.lastCommit ? `<div class="muted n" title="${esc(r.lastCommit.subject)}">Last commit ${esc(r.lastCommit.when)}: ${esc(r.lastCommit.subject)}</div>` : ''}
${mates.length ? `<div class="muted">Also at this checkout: ${mates.map((m) => esc(m.name)).join(', ')}</div>` : ''}`;
  }
  const resume = `cd ${shq(s.cwd)} && claude --resume ${shq(s.id)}`;
  return `<div class="d-head">${Desk.html(s, S.card === 'a' ? 'w180' : 'w120')}
<div><div class="d-title"><h2>${esc(s.name)}</h2>${copyMenu(s, resume)}</div>${s.recap ? `<div class="recap">${esc(s.recap.text)}</div><div class="muted n">Recap${s.recap.at ? ' from ' + ago(s.recap.at) : ''}${s.recap.stale ? ' · the session has continued since' : ''}</div>` : s.task && s.task !== s.name ? `<div class="muted">${esc(s.task)}</div>` : ''}
<div class="d-meta n">${[s.machine, s.repoName, r && r.isRepo ? s.branch : '', s.modelName + (s.effort ? ' · ' + s.effort : ''), 'pid ' + s.pid, s.version ? 'v' + s.version : ''].filter(Boolean).map(esc).join(' · ')}</div>
<div class="d-row st-${s.status}"><div class="d-status">${LABEL[s.status]} <span class="muted n">for ${since(s.statusSince)}</span></div>${s.activity ? `<div class="d-act" title="${esc(s.activity)}">${esc(s.activity)}</div>` : ''}</div></div></div>
${controls(s)}
<div class="tiles">
<div class="tile"><small>Context</small><b class="${s.ctx.pct >= 85 ? 'bad' : s.ctx.pct >= 60 ? 'warn' : ''}">${tok(s.ctx.tokens)}</b><small>${s.ctx.pct}% of ${tok(s.ctx.limit)}</small></div>
<div class="tile"><small>Tokens in</small><b>${tok(t.in)}</b><small>${tok(t.cacheRead)} cache read · ${tok(t.cacheWrite)} written · ${tok(t.fresh)} fresh</small></div>
<div class="tile"><small>Tokens out</small><b>${tok(t.out)}</b><small>${tok(t.thinking)} thinking</small></div>
<div class="tile"><small>Cost${s.costPriced ? '' : ' (approx.)'}</small><b>${usd(s.cost)}</b><small>${s.costByModel.slice(0, 3).map((m) => usd(m.cost) + ' ' + esc(m.model)).join(' · ') || 'no usage yet'}</small></div>
<div class="tile"><small>Subagents</small><b>${s.agents.running.length} running</b><small>${s.agents.total} started · ${s.prompts} prompts</small></div>
<div class="tile"><small>Running</small><b>${since(s.startedAt)}</b><small>last activity ${ago(s.lastActivity)}</small></div>
</div>
<div class="cols">
<section class="sec"><h3>Repo changes</h3>${repo}</section>
<section class="sec"><h3>Subagents and activity</h3>
<div class="bots-head"><span class="n ${s.agents.running.length ? 'ok' : 'muted'}">${s.agents.running.length} running</span><span class="n muted">${s.agents.total} started in this session</span><span class="grow"></span>${botInd(s, 14)}</div>
${s.agents.running.length ? `<div class="list n botlist">${s.agents.running.map((a, i) => { const m = /^([^:]{1,40}):\s*(.*)$/.exec(a); return `<div title="${esc(a)}"><span class="muted">${String(i + 1).padStart(2, '0')}</span> <span class="info">${esc(m ? m[1] : 'subagent')}</span> ${esc(m ? m[2] : a)}</div>`; }).join('')}</div>` : ''}
<hr>
${s.tools.length ? `<div class="tools">${s.tools.map((x) => { const m = /^mcp__(.+?)__(.+)$/.exec(x.name); return `<div title="${esc(x.name)}"><span>${esc(m ? m[2] : x.name)}${m ? ` <small>${esc(m[1])}</small>` : ''}</span><b class="n">${x.n}</b></div>`; }).join('')}</div>` : '<div class="muted">No tool calls yet</div>'}
<div class="muted">${s.prompts} prompts · ${s.touchedCount} files edited${s.permissionMode ? ' · mode ' + esc(s.permissionMode) : ''}</div>
${s.lastPrompt ? `<hr><div class="muted">Last prompt</div><div class="prompt">${esc(s.lastPrompt)}</div>` : ''}
</section></div>`;
}

const GIB = 1024 ** 3;
const tone = (p, warnAt, badAt) => (p >= badAt ? 'bad' : p >= warnAt ? 'warn' : '');
const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;
const loadText = (st) => st.load.map((l) => l.toFixed(1)).join(' / ');
function stripModel(a, all) {
  const st = a.stats || normStats({});
  const n = (x) => all.filter((s) => s.status === x).length;
  const cpu = cpuPct(a.stats);
  const mem = st.mem_total ? usedPct(st.mem_total, st.mem_free) : null;
  const disks = st.disks.map((d) => ({ mount: d.mount, total: d.total, used: Math.max(0, d.total - d.free), pct: usedPct(d.total, d.free), root: d.mount === '/' || /^c:/i.test(d.mount), system: /^\/(boot|efi)|^\/snap|^\/System\/Volumes/.test(d.mount) || d.total < 2 * GIB }));
  const real = disks.filter((d) => !d.system);
  const fullest = [...real].sort((x, y) => y.pct - x.pct || y.root - x.root)[0] || null;
  const mine = S.tasks.filter((t) => t.agent_name === a.name || (!t.agent_name && t.target_name === a.name));
  const running = mine.filter((t) => t.status === 'running' || t.status === 'claimed').length;
  const queued = mine.filter((t) => t.status === 'queued' || t.status === 'scheduled').length;
  const snap = S.desks[a.name];
  const alerts = [];
  if (!a.online) alerts.push(['bad', `Offline. Last seen ${agoS(a.last_seen)}; the numbers shown are from then.`]);
  if (a.online && n('waiting')) alerts.push(['warn', `${plural(n('waiting'), 'session needs', 'sessions need')} you: ${all.filter((s) => s.status === 'waiting').map((s) => s.name).join(', ')}`]);
  for (const d of real) if (d.pct >= 85) alerts.push([d.pct >= 90 ? 'bad' : 'warn', `${d.mount} is ${d.pct}% full (${fmtBytes(d.used)} of ${fmtBytes(d.total)})`]);
  if (a.online && mem !== null && mem >= 90) alerts.push(['bad', `Memory is ${mem}% used (${fmtBytes(st.mem_total - st.mem_free)} of ${fmtBytes(st.mem_total)})`]);
  if (a.online && cpu !== null && cpu >= 90) alerts.push(['bad', `CPU load is ${cpu}% of ${st.num_cpu} cores`]);
  if (isStale(a)) alerts.push(['warn', `Agent ${agentVersion(a)} is behind the server, which publishes ${S.info.version}`]);
  if (a.online && !hasDesks(a)) alerts.push(['info', 'Desks module is off: Claude sessions on this machine are not reported']);
  if (a.online && hasDesks(a) && snap && !snap.herdr) alerts.push(['info', 'herdr is not available: sessions can be closed but not sent commands']);
  return { st, cpu, mem, disks, real, fullest, running, queued, alerts, waiting: n('waiting'), working: n('working'), cost: all.reduce((x, s) => x + s.cost, 0), count: all.length };
}
function stripBadges(a, m) {
  if (!a.online) return '';
  const out = [];
  if (m.waiting) out.push(`<span class="warn">${plural(m.waiting, 'needs', 'need')} you</span>`);
  if (m.working) out.push(`<span class="ok">${m.working} working</span>`);
  if (hasDesks(a)) out.push(`<span>${plural(m.count, 'desk', 'desks')}</span>`);
  if (m.count) out.push(`<span>${usd(m.cost)}</span>`);
  if (m.running || m.queued) out.push(`<span class="info">${[m.running ? m.running + ' running' : '', m.queued ? m.queued + ' queued' : ''].filter(Boolean).join(' · ')} ${m.running + m.queued === 1 ? 'task' : 'tasks'}</span>`);
  return out.join('');
}
function stripVitals(a, m) {
  const d = m.fullest;
  const row = (label, pct, caption, warnAt, badAt) => {
    const cls = !a.online || pct === null ? 'stale' : tone(pct, warnAt, badAt);
    return `<div class="vrow ${cls}"><span>${label}</span>${bar(pct || 0, cls === 'stale' ? 'stale' : level(pct || 0))}<b class="n">${pct === null ? '–' : pct + '%'}</b><small class="n muted clip">${esc(caption)}</small></div>`;
  };
  return `<div class="vitals" role="group" aria-label="Machine load">
${row('CPU', m.cpu, m.cpu === null ? 'no load data' : `${m.st.num_cpu} cores · load ${m.st.load[0].toFixed(1)}`, 90, 90)}
${row('Memory', m.mem, m.mem === null ? 'not reported' : `${fmtBytes(m.st.mem_total - m.st.mem_free)} of ${fmtBytes(m.st.mem_total)}`, 90, 90)}
${row(d && m.real.length > 1 ? 'Fullest disk' : 'Disk', d ? d.pct : null, d ? `${d.mount} · ${fmtBytes(d.used)} of ${fmtBytes(d.total)}` : 'not reported', 85, 90)}</div>`;
}
function healthTable(m) {
  const line = (label, pct, text, cls, sys) => `<div class="drow${sys ? ' sys' : ''}"><span class="clip" title="${esc(label)}">${esc(label)}</span>${bar(pct, level(pct))}<span class="n muted">${esc(text)}</span><b class="n ${cls}">${pct}%</b></div>`;
  return [
    m.cpu === null ? '' : line('CPU', m.cpu, 'load ' + loadText(m.st), tone(m.cpu, 90, 90)),
    m.mem === null ? '' : line('Memory', m.mem, `${fmtBytes(m.st.mem_total - m.st.mem_free)} / ${fmtBytes(m.st.mem_total)}`, tone(m.mem, 90, 90)),
    ...m.disks.map((d) => line(d.mount, d.pct, `${fmtBytes(d.used)} / ${fmtBytes(d.total)}`, tone(d.pct, 85, 90), d.system)),
  ].join('');
}
function stripDetails(a, m) {
  const guard = a.accept_accounts.length;
  const chips = (list) => (list.length ? list.map((x) => `<span class="tagc">${esc(x)}</span>`).join('') : '<span class="muted">none</span>');
  const rows = [
    ['OS', `${esc(osLine(a))} <span class="muted n">${esc(a.os)}/${esc(a.arch)}</span>`],
    ['Address', `<span class="n">${esc(a.ip)}</span>`],
    ['Hostname', `<span class="n">${esc(a.hostname)}</span>`],
    ['Account', `${esc(a.account)} <span class="${guard ? 'warn' : 'muted'} n">${guard ? 'guarded: only ' + esc(a.accept_accounts.join(', ')) + ' tasks' : 'runs any task'}</span>`],
    ['Runners', chips(a.runners)],
    ['Tags', chips(a.tags)],
    ['Modules', chips(a.modules)],
    ['Parallel tasks', `<span class="n">${a.max_parallel}</span>`],
    ['Agent', `${verChip(a)}${isStale(a) ? ` <span class="muted n">server ${esc(S.info.version)}</span>` : ''}`],
    ['Registered', `<span class="n">${agoS(a.registered_at)}</span>`],
  ];
  const table = healthTable(m);
  return `<div class="sx-details" id="sx-details"><div><h3>Configuration</h3><dl class="sx-dl">${rows.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl></div>
<div><h3>Health, all mounts <span class="muted n">${m.st.collected_at ? 'collected ' + agoS(m.st.collected_at) : 'no stats yet'}</span></h3><div class="dtable">${table || '<span class="muted">This machine has not reported any stats.</span>'}</div></div></div>`;
}
function strip(a, all) {
  const m = stripModel(a, all);
  const badges = stripBadges(a, m);
  return `<nav class="crumbs" aria-label="Machine navigation"><a class="back" href="#/floor">${icon('back')}All machines</a><span class="muted">/</span><b>${esc(a.name)}</b>${machinePick('Switch machine', 'left')}</nav>
<section class="sx${a.online ? '' : ' off'}">
<div class="sx-row"><div class="sx-id">${Sprite.html(Sprite.machine(a), 'msprite big')}<div class="min0"><h2>${esc(a.name)}</h2>
<div class="${a.online ? 'st-working' : 'st-idle'} sx-state"><i class="dot ${a.online ? 'working' : ''}"></i>${a.online ? 'Online' : 'Offline'} <span class="muted n">${a.online ? (m.st.host_uptime ? 'up ' + span(m.st.host_uptime) : '') : 'last seen ' + agoS(a.last_seen)}</span></div>
<div class="muted n clip">${esc(osLine(a))} · ${esc(a.ip)}</div></div></div>
${badges ? `<div class="badges left n">${badges}</div>` : '<span></span>'}
${stripVitals(a, m)}
<button class="btn sm sx-more" data-details aria-expanded="${S.details}" aria-controls="sx-details">${icon('down')}${S.details ? 'Hide details' : 'Details'}</button></div>
${m.alerts.length ? `<ul class="sx-alerts">${m.alerts.map(([lvl, text]) => `<li class="${lvl === 'info' ? 'muted' : lvl}"><i></i><span>${esc(text)}</span></li>`).join('')}</ul>` : ''}
${S.details ? stripDetails(a, m) : '<div id="sx-details" hidden></div>'}
</section>`;
}

function machineView() {
  const a = agent(S.machine);
  if (!a) return '<div class="empty">This machine is not registered. <a class="info" href="#/floor">Back to the floor</a></div>';
  const all = S.sessions.filter((s) => s.machine === a.name);
  const state = roomState(a, all.length);
  if (state !== 'ok') return strip(a, all) + `<div class="lonely">${vacant(state, a)}</div>`;
  const list = visible(all, { repo: true });
  if (!list.length) return strip(a, all) + '<div class="empty">No desks match these filters.</div>';
  const sel = list.find((s) => s.key === S.sel) || list[0];
  S.sel = sel.key;
  return `${strip(a, all)}<div class="floor"><section class="desks mode-${S.card}" aria-label="Desks">${list.map(card).join('')}</section><aside class="detail" aria-label="Session details">${detail(sel)}</aside></div>`;
}

const COLS = [
  ['name', 'Session', 'c17', (s) => s.name.toLowerCase()], ['machine', 'Machine', 'c9', (s) => s.machine], ['repo', 'Repo / branch', 'c12', (s) => s.repoName.toLowerCase()], ['status', 'Status', 'c8', (s) => RANK[s.status]],
  ['model', 'Model', 'c8', (s) => s.modelName], ['ctx', 'Context', 'c10', (s) => s.ctx.pct], ['in', 'In', 'c6', (s) => s.tokens.in], ['out', 'Out', 'c6', (s) => s.tokens.out],
  ['cost', 'Cost', 'c7', (s) => s.cost], ['bots', 'Bots', 'c5', (s) => s.agents.running.length], ['dirty', 'Changes', 'c12', (s) => { const r = repoOf(s); return r ? r.dirty * 1000 + r.ahead : -1; }],
];
function ledgerView() {
  const list = visible(S.sessions, { machine: true });
  if (!list.length) return `<div class="empty">${S.sessions.length ? 'No desks match these filters.' : 'No Claude sessions are reported by any machine.'}</div>`;
  const col = COLS.find((c) => c[0] === S.sort.key) || COLS[8];
  const rows = [...list].sort((a, b) => { const x = col[3](a); const y = col[3](b); return (x < y ? -1 : x > y ? 1 : 0) * S.sort.dir; });
  const right = (k) => (k === 'in' || k === 'out' || k === 'cost' ? ' class="r"' : '');
  const sum = (set, f) => set.reduce((a, s) => a + f(s), 0);
  const repos = new Set(rows.map((s) => s.machine + '|' + s.repoKey));
  let dirty = 0;
  let ahead = 0;
  for (const k of repos) { const r = S.repos.get(k); if (r) { dirty += r.dirty; ahead += r.ahead; } }
  const row = (s) => {
    const r = repoOf(s);
    const a = agent(s.machine);
    return `<tr data-sel="${esc(s.key)}" tabindex="0" class="is-${s.status}">
<th scope="row"><div class="s">${Sprite.html('st-' + s.status, 'stg')}<div class="min0"><span class="nm"><span>${esc(s.name)}</span></span><div class="sub">${subText(s)}</div></div></div></th>
<td><div class="mcell">${Sprite.html(Sprite.machine(a), 'msprite sm')}<span>${esc(s.machine)}</span></div></td>
<td><div>${esc(s.repoName)}</div><div class="n muted">${esc(r && r.isRepo ? s.branch : '')}</div></td>
<td class="st-${s.status} strong">${LABEL[s.status]}<div class="n muted normal">${since(s.statusSince)}</div></td>
<td>${esc(s.modelName)}<div class="n muted">${esc(s.effort)}</div></td>
<td><div class="n">${tok(s.ctx.tokens)} · ${s.ctx.pct}%</div>${ctxBar(s)}</td>
<td class="n r">${tok(s.tokens.in)}</td><td class="n r">${tok(s.tokens.out)}</td><td class="n r">${usd(s.cost)}</td><td>${botInd(s)}</td>
<td><div class="n ${gitClass(r)}">${gitText(r, true)}</div>${r && r.isRepo && r.dirty ? `<div class="n">${r.add || r.del ? `<span class="ok">+${r.add}</span> <span class="bad">−${r.del}</span> <span class="muted">· </span>` : ''}<span class="muted">${s.touchedDirty} by session</span></div>` : ''}</td></tr>`;
  };
  let body = rows.map(row).join('');
  if (S.group) {
    body = [...new Set(rows.map((s) => s.machine))].sort().map((m) => {
      const mine = rows.filter((s) => s.machine === m);
      const a = agent(m);
      return `<tr class="grp"><td colspan="${COLS.length}"><a class="mcell" href="#/machine/${enc(m)}">${Sprite.html(Sprite.machine(a), 'msprite sm')}<b>${esc(m)}</b><span class="n muted">${esc(osLine(a))} · ${mine.length} desk${mine.length === 1 ? '' : 's'} · ${mine.filter((s) => s.status === 'working').length} working · ${usd(sum(mine, (s) => s.cost))}</span></a></td></tr>${mine.map(row).join('')}`;
    }).join('');
  }
  return `<div class="scroll"><table class="t"><colgroup>${COLS.map((c) => `<col class="${c[2]}">`).join('')}</colgroup><thead><tr>${COLS.map((c) => `<th scope="col"${right(c[0])}><button data-sort="${c[0]}"${c[0] === S.sort.key ? ` aria-sort="${S.sort.dir > 0 ? 'ascending' : 'descending'}"` : ''}>${c[1]}${c[0] === S.sort.key ? (S.sort.dir > 0 ? ' ↑' : ' ↓') : ''}</button></th>`).join('')}</tr></thead>
<tbody>${body}</tbody>
<tfoot><tr><td>${rows.length === 1 ? '1 session' : rows.length + ' sessions'}</td><td>${new Set(rows.map((s) => s.machine)).size === 1 ? '1 machine' : new Set(rows.map((s) => s.machine)).size + ' machines'}</td><td>${repos.size === 1 ? '1 checkout' : repos.size + ' checkouts'}</td><td>${rows.filter((s) => s.status === 'working').length} working</td><td><br></td><td><br></td>
<td class="n r">${tok(sum(rows, (s) => s.tokens.in))}</td><td class="n r">${tok(sum(rows, (s) => s.tokens.out))}</td><td class="n r">${usd(sum(rows, (s) => s.cost))}</td><td class="n">${sum(rows, (s) => s.agents.running.length)}</td><td class="n ${dirty ? 'warn' : 'ok'}">${dirty} dirty · ${ahead} ahead</td></tr></tfoot></table></div>`;
}

const TASK_CLS = { scheduled: 'info', queued: 'soft', claimed: 'warn', running: 'info live', succeeded: 'ok', failed: 'bad', timeout: 'bad', cancelled: 'muted' };
const stb = (t) => `<span class="stb ${Object.prototype.hasOwnProperty.call(TASK_CLS, t.status) ? TASK_CLS[t.status] : 'soft'}"><i></i>${esc(t.status)}</span>`;
function taskWhen(t) {
  if (t.status !== 'scheduled') return agoS(t.created_at);
  if (!t.run_at) return t.target_name ? `when ${t.target_name} wakes` : 'on wake';
  const secs = t.run_at - Math.floor(Date.now() / 1000);
  if (secs <= 0) return 'any moment';
  if (secs < 60) return `in ${secs}s`;
  if (secs < 3600) return `in ${Math.round(secs / 60)}m`;
  if (secs < 172800) return `in ${Math.round(secs / 3600)}h`;
  return `in ${Math.round(secs / 86400)}d`;
}
function taskTook(t) {
  if (!t.started_at) return '';
  if (t.finished_at) return span(t.finished_at - t.started_at);
  return DONE.includes(t.status) ? '' : span(Date.now() / 1000 - t.started_at);
}
const taskMatch = (t, f) => (f === 'failed' ? t.status === 'failed' || t.status === 'timeout' : f === 'running' ? t.status === 'running' || t.status === 'claimed' : !f || t.status === f);
function tasksView() {
  const q = S.q.trim().toLowerCase();
  const all = [...S.tasks].sort((a, b) => b.created_at - a.created_at || (a.id < b.id ? 1 : -1))
    .filter((t) => S.mfilter === 'all' || t.agent_name === S.mfilter || t.target_name === S.mfilter)
    .filter((t) => !q || [t.id, t.prompt, t.agent_name, t.target_name, t.status, t.runner].some((v) => v.toLowerCase().includes(q)));
  const rows = all.filter((t) => taskMatch(t, S.tfilter));
  const accounts = [...new Set(S.agents.flatMap((a) => [a.account, ...a.accept_accounts]).filter(Boolean))].sort();
  const opt = (v, label) => `<option value="${esc(v)}">${esc(label || v)}</option>`;
  const form = `<form class="tform" id="submit">
<label class="field wide"><span>Prompt or command</span><textarea id="f-prompt" rows="3" placeholder="A prompt for a remote Claude, or a shell command when the runner is shell" required></textarea></label>
<div class="fgrid">
<label class="field"><span>Target</span><span class="sel"><select id="f-target" data-keep>${opt('', 'any machine')}${S.agents.map((a) => opt(a.name, a.name + (a.online ? '' : ' (offline)'))).join('')}</select></span></label>
<label class="field"><span>Account</span><span class="sel"><select id="f-account" data-keep>${opt('', 'any')}${accounts.map((a) => opt(a)).join('')}</select></span></label>
<label class="field"><span>Tags</span><input id="f-tags" placeholder="linux,gpu"></label>
<label class="field"><span>Workdir</span><input id="f-workdir" placeholder="~ on the machine"></label>
<label class="field"><span>Runner</span><span class="sel"><select id="f-runner">${opt('claude')}${opt('shell')}</select></span></label>
<label class="field"><span>Permission</span><span class="sel"><select id="f-mode">${['acceptEdits', 'default', 'plan', 'bypassPermissions'].map((m) => opt(m)).join('')}</select></span></label>
<label class="field"><span>Model</span><input id="f-model" placeholder="default"></label>
</div>
<div class="tform-foot"><span class="${S.danger ? 'warn' : 'muted'}">${S.danger ? 'bypassPermissions only runs on machines started with HIVEMIND_ALLOW_DANGEROUS=1.' : 'Untargeted tasks go to the first idle machine that matches.'}</span><span class="grow"></span><button type="submit" class="btn primary">${icon('send')}Dispatch</button></div>
</form>`;
  const pills = [['', 'All'], ['scheduled', 'Scheduled'], ['queued', 'Queued'], ['running', 'Running'], ['succeeded', 'Succeeded'], ['failed', 'Failed']];
  return `<div class="tasks">
<section class="panel"><div class="ph"><h2>Submit task</h2><span class="muted">Runs headless on a machine of the hive</span></div>${form}</section>
<section class="panel"><div class="ph"><h2>All tasks</h2><span class="grow"></span><div class="filters">${pills.map(([k, label]) => `<button class="pill tp" data-tfilter="${k}" aria-pressed="${S.tfilter === k}">${label}<small>${all.filter((t) => taskMatch(t, k)).length}</small></button>`).join('')}</div></div>
${rows.length ? `<div class="scroll"><table class="t tt"><colgroup><col class="c9"><col class="c11"><col class="c7"><col class="c13"><col class="c11"><col class="c7"><col class="c42"></colgroup>
<thead><tr>${['Id', 'Status', 'Runner', 'Machine', 'When', 'Took', 'Input'].map((h) => `<th scope="col"><span class="th">${h}</span></th>`).join('')}</tr></thead>
<tbody>${rows.map((t) => {
    const a = t.agent_name ? agent(t.agent_name) : null;
    return `<tr data-task="${esc(t.id)}" tabindex="0"${t.id === S.openTask ? ' class="on"' : ''}>
<td class="n muted">${esc(t.id.slice(0, 8))}</td><td>${stb(t)}</td><td><span class="tagc">${esc(t.runner)}</span></td>
<td>${t.agent_name ? `<div class="mcell">${a ? Sprite.html(Sprite.machine(a), 'msprite sm') : ''}<span>${esc(t.agent_name)}</span></div>` : `<span class="muted">${t.target_name ? '→ ' + esc(t.target_name) : t.target_tags.length ? '→ tags ' + esc(t.target_tags.join(',')) : t.target_account ? '→ account ' + esc(t.target_account) : '→ any'}</span>`}</td>
<td class="n muted">${esc(taskWhen(t))}</td><td class="n muted">${taskTook(t)}</td><td class="n pcell" title="${esc(t.prompt.slice(0, 600))}">${esc(t.prompt.slice(0, 300))}</td></tr>`;
  }).join('')}</tbody></table></div>` : `<div class="empty">${S.tasks.length ? 'No tasks match.' : 'No tasks yet. Dispatch one with the form above.'}</div>`}
</section></div>`;
}

function prettyLine(line) {
  line = line.trim();
  if (!line) return null;
  if (line.startsWith('stderr: ')) return `<span class="bad">${esc(line)}</span>`;
  let msg;
  try { msg = JSON.parse(line); } catch (_) { return esc(line); }
  if (!msg || typeof msg !== 'object') return esc(line);
  if (msg.type === 'system' || msg.type === 'user') return null;
  if (msg.type === 'assistant') {
    const parts = [];
    for (const c of (msg.message && msg.message.content) || []) {
      if (c.type === 'text' && c.text.trim()) parts.push(esc(c.text));
      else if (c.type === 'tool_use') parts.push(`<span class="info">[tool: ${esc(c.name)}]</span>`);
    }
    return parts.length ? parts.join('\n') : null;
  }
  if (msg.type === 'result') return `<span class="${msg.is_error ? 'bad' : 'ok'}">${msg.is_error ? `── error (${esc(msg.subtype)}) ──` : '── result ──'}</span>\n${esc(msg.result || '')}`;
  return esc(line);
}
function chunkHtml(c) {
  if (S.raw) return esc(c);
  const out = [];
  for (const line of c.split('\n')) {
    let p;
    try { p = prettyLine(line); } catch (_) { p = esc(line); }
    if (p !== null) out.push(p + '\n');
  }
  return out.join('');
}
function fillOut() {
  const el = $('#out');
  if (!el) return;
  const key = S.out.id + '|' + S.raw + '|' + S.out.ver;
  const n = S.out.chunks.length;
  if (el.dataset.key !== key) {
    el.innerHTML = S.out.chunks.map(chunkHtml).join('');
    el.dataset.key = key;
  } else if (n > int(el.dataset.n)) el.insertAdjacentHTML('beforeend', S.out.chunks.slice(int(el.dataset.n)).map(chunkHtml).join(''));
  else return;
  el.dataset.n = String(n);
  el.scrollTop = el.scrollHeight;
}
async function loadFull(id) {
  try {
    const t = normTask(await api(`/api/tasks/${enc(id)}`));
    if (S.openTask !== id) return;
    S.full = t;
    schedule();
  } catch (e) {
    if (S.openTask === id) toast('Task load failed: ' + e.message, false);
  }
}
async function loadOutput(id) {
  S.out = { id, chunks: [], seq: 0, ver: S.out.ver + 1, loading: true, pending: [] };
  const mine = S.out;
  try {
    const res = obj(await api(`/api/tasks/${enc(id)}/output?after=0`));
    for (const c of arr(res.chunks)) mine.chunks.push(str(obj(c).chunk));
    mine.seq = int(res.next);
  } catch (e) {
    if (S.out === mine) toast('Output load failed: ' + e.message, false);
  }
  for (const p of mine.pending) if (p.seq > mine.seq) { mine.seq = p.seq; mine.chunks.push(p.chunk); }
  mine.pending = [];
  mine.loading = false;
  mine.ver++;
  schedule();
}
function drawer() {
  const t = S.tasks.find((x) => x.id === S.openTask);
  if (!t) return '';
  const done = DONE.includes(t.status);
  const prompt = S.full && S.full.id === t.id && S.full.prompt.length >= t.prompt.length ? S.full.prompt : t.prompt;
  const when = (u) => (u ? new Date(u * 1000).toLocaleString() : '-');
  const rows = [
    ['Runner', t.runner], ['Machine', t.agent_name || '-'], ['Target', t.target_name || (t.target_tags.length ? 'tags: ' + t.target_tags.join(',') : 'any')], ['Account', t.target_account || 'any'],
    ['Workdir', t.workdir || '(machine default)'], ['Model', t.model || 'default'], ['Permission', t.permission_mode], ['Submitted by', t.submitted_by || '-'], ['Created', when(t.created_at)],
    ...(t.status === 'scheduled' ? [['Runs', taskWhen(t)]] : []), ...(t.expires_at ? [['Expires', when(t.expires_at)]] : []), ['Finished', when(t.finished_at)], ['Exit code', t.exit_code == null ? '-' : t.exit_code], ...(t.error ? [['Error', t.error]] : []),
  ];
  const n = S.out.id === t.id ? S.out.chunks.length : 0;
  return `<div class="veil side" data-veil="drawer"><aside class="drawer" role="dialog" aria-modal="true" aria-label="Task ${esc(t.id.slice(0, 8))}">
<header class="dr-head">${stb(t)}<span class="n muted dr-id">${esc(t.id)}</span><span class="grow"></span>
<button class="btn sm${S.raw ? ' on' : ''}" data-raw aria-pressed="${S.raw}" title="Show the raw stream instead of the readable transcript">${icon('code')}Raw</button>
${done ? '' : `<button class="btn sm danger${S.cancelArm ? ' armed' : ''}" data-cancel>${icon('ban')}${S.cancelArm ? 'Confirm?' : 'Cancel task'}</button>`}
<button class="icon-btn" data-veil-close aria-label="Close" title="Close">${icon('x')}</button></header>
<div class="dr-body">
<div class="dr-prompt"><small>${t.runner === 'shell' ? 'Command' : 'Prompt'}</small><div class="prompt n">${esc(prompt)}</div></div>
<dl class="kv">${rows.map(([k, v]) => `<div><dt>${k}</dt><dd${k === 'Error' ? ' class="bad"' : ''}>${esc(v)}</dd></div>`).join('')}</dl>
<div class="out-head"><h3>Output</h3><span class="n muted">${S.out.loading ? 'loading…' : n ? `${n} chunk${n === 1 ? '' : 's'}` : done ? 'no output was recorded' : 'no output yet'}${done ? '' : ' · streaming'}</span></div>
<div class="out-wrap${done ? '' : ' streaming'}"><pre class="out" id="out" data-static="out-${esc(t.id)}"></pre></div>
</div></aside></div>`;
}

function installUrl(script) {
  const p = new URLSearchParams({ token: S.token || '<YOUR-HIVEMIND-TOKEN>' });
  const name = S.add.name.trim();
  const tags = S.add.tags.trim();
  const modules = [...(S.add.desks ? ['desks'] : []), ...S.add.others];
  if (name) p.set('name', name);
  const account = S.add.account.trim();
  if (account && account !== 'personal') p.set('account', account);
  if (S.add.guarded) p.set('accept', S.add.accept || account || 'personal');
  if (tags) p.set('tags', tags);
  if (modules.length) p.set('modules', modules.join(','));
  return `${location.origin}/${script}?${p.toString().replace(/%2C/g, ',')}`;
}
const cmdSh = () => `curl -fsSL "${installUrl('install.sh')}" | sh`;
const cmdPs = () => `irm "${installUrl('install.ps1')}" | iex`;
function addDialog() {
  const opt = (v, label) => `<option value="${esc(v)}">${esc(label)}</option>`;
  const block = (k, label, cmd) => `<div class="cmd"><div class="cmd-top"><small>${label}</small><button class="btn sm${S.copied === k ? ' ok-on' : ''}" data-copycmd="${k}">${icon(S.copied === k ? 'check' : 'copy')}${S.copied === k ? 'Copied' : 'Copy'}</button></div><pre class="n">${esc(cmd)}</pre></div>`;
  return `<div class="veil" data-veil="add"><div class="dialog wide" role="dialog" aria-modal="true" aria-labelledby="add-t">
<div class="dlg-top"><h3 id="add-t">Add a machine to the hive</h3><button class="icon-btn" data-veil-close aria-label="Close" title="Close">${icon('x')}</button></div>
<p class="muted">One command on the new machine installs the binary, the config, a service that survives reboots, and the Claude Code skill. Then it appears on the floor.</p>
<div class="fgrid add">
<label class="field full"><span>Machine</span><span class="sel"><select data-add="existing">${opt('', 'a new machine…')}${S.agents.map((a) => opt(a.name, a.name + (a.online ? '' : ' (offline)'))).join('')}</select></span><small class="muted">Pick one already in the hive to reinstall it. The installer sets the name, account, guard, tags and modules from these fields, so they are filled in from what that machine reports. Other settings in its config are kept.</small></label>
<label class="field"><span>Machine name</span><input data-add="name" placeholder="short hostname"></label>
<label class="field"><span>Account label (optional)</span><input data-add="account" placeholder="personal"></label>
<label class="field"><span>Tags (optional)</span><input data-add="tags" placeholder="linux,gpu"></label>
<label class="check full"><input type="checkbox" data-add="guarded"><span><b>Guard this machine</b><small class="muted">It runs only tasks labeled for its account${S.add.guarded && S.add.accept ? ' (' + esc(S.add.accept) + ')' : ''}; unlabeled tasks are refused.</small></span></label>
<label class="check full"><input type="checkbox" data-add="desks"><span><b>Enable the desks module</b><small class="muted">The machine reports its live Claude Code sessions to the floor (HIVEMIND_MODULES=desks).${S.add.others.length ? ' Its other modules are kept: ' + esc(S.add.others.join(', ')) + '.' : ''}</small></span></label>
</div>
${block('sh', 'macOS / Linux', cmdSh())}
${block('ps', 'Windows (PowerShell)', cmdPs())}
<p class="muted small">The command carries the hive token: share it only with machines you are enrolling. Machines without the claude CLI still join with the shell runner only.</p>
</div></div>`;
}

function closeDialog() {
  const s = S.sessions.find((x) => x.key === S.closing);
  if (!s) { S.closing = null; return ''; }
  return `<div class="veil" data-veil="close"><div class="dialog" role="alertdialog" aria-modal="true" aria-labelledby="dlg-t">
<h3 id="dlg-t">Close this session?</h3>
<p><b>${esc(s.name)}</b> <span class="muted n">on ${esc(s.machine)} · pid ${s.pid}</span></p>
<p class="muted">The Claude Code process will be stopped on that machine. The conversation stays saved and can be resumed later from the graveyard.</p>
${s.status !== 'idle' ? `<p class="warn">It is ${s.status === 'working' ? 'working right now; the current step will be interrupted' : 'waiting for your answer; that request will be dropped'}.</p>` : ''}
<div class="dialog-btns"><button class="btn" data-veil-close>Cancel</button><button class="btn danger armed" data-closeok>Close session</button></div></div></div>`;
}
function overlays() {
  const top = S.closing ? closeDialog() : S.addOpen ? addDialog() : S.openTask ? drawer() : '';
  return top + (S.toast ? `<div class="toast ${S.toast.ok ? 'ok' : 'bad'}" role="status">${esc(S.toast.text)}</div>` : '');
}
let toastTimer = null;
function toast(text, ok, ms) {
  S.toast = { text, ok: ok !== false };
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { S.toast = null; render(); }, ms || 4000);
  render();
}

function osFriendly(a) {
  const v = (a.stats && a.stats.os_version) || '';
  if (!v) return `${a.os}`;
  const win = /Windows \[Version 10\.0\.(\d+)/.exec(v);
  if (win) return 'Windows ' + (Number(win[1]) >= 22000 ? '11' : '10');
  return v.replace(/^Microsoft /, '').replace(/ GNU\/Linux/, '').replace(/\s*\([^)]*\)/g, '').trim() || v;
}
const osFull = (a) => `${(a.stats && a.stats.os_version) || a.os} (${a.os}/${a.arch})`;
const hostExtra = (a) => (a.hostname && a.hostname.toLowerCase().replace(/\..*$/, '') !== a.name.toLowerCase() ? a.hostname : '');
const sessionsOn = (a) => S.sessions.filter((s) => s.machine === a.name);
function fleetState() {
  const stale = S.agents.filter((a) => isStale(a));
  const off = S.agents.filter((a) => !a.online);
  const waiting = S.sessions.filter((s) => s.status === 'waiting');
  const hot = S.agents.filter((a) => a.online && stripModel(a, []).alerts.some((x) => /% (full|used)|CPU load/.test(x[1])));
  const alerts = [];
  if (off.length) alerts.push(['bad', `${plural(off.length, 'machine is', 'machines are')} offline: ${off.map((a) => a.name).join(', ')}`]);
  if (waiting.length) alerts.push(['warn', `${plural(waiting.length, 'session needs', 'sessions need')} you on ${[...new Set(waiting.map((s) => s.machine))].join(', ')}`]);
  if (hot.length) alerts.push(['bad', `${plural(hot.length, 'machine is', 'machines are')} above disk, memory or CPU limits: ${hot.map((a) => a.name).join(', ')}`]);
  if (stale.length) alerts.push(['warn', `${plural(stale.length, 'machine runs', 'machines run')} an older agent build: ${stale.map((a) => a.name).join(', ')}`]);
  return { alerts, inSync: S.agents.length - stale.length, total: S.agents.length };
}
function cardVitals(a, m) {
  const d = m.fullest;
  const row = (label, pct, long, short, warnAt, badAt) => {
    const cls = !a.online || pct === null ? 'stale' : tone(pct, warnAt, badAt);
    const text = (t) => (pct === null ? '–' : esc(t).replace('{p}', `<b class="${cls}">${pct}%</b>`));
    return `<div class="mrow"><div class="mtop"><span class="clip" title="${esc(label)}">${esc(label)}</span><span class="n long">${text(long)}</span><span class="n short">${text(short)}</span></div>${bar(pct || 0, cls === 'stale' ? 'stale' : level(pct || 0))}</div>`;
  };
  const mem = m.mem === null ? '' : `${fmtBytes(m.st.mem_total - m.st.mem_free)} / ${fmtBytes(m.st.mem_total)} ({p})`;
  return `<div class="cvit">${row(m.st.num_cpu ? `CPU · ${m.st.num_cpu} cores` : 'CPU', m.cpu, m.cpu === null ? '' : '{p} · load ' + loadText(m.st), m.cpu === null ? '' : '{p} · load ' + m.st.load[0].toFixed(1), 90, 90)}
${row('Memory', m.mem, mem, mem, 90, 90)}
${row(d ? `Disk · ${d.mount}` : 'Disk', d ? d.pct : null, d ? `${fmtBytes(d.used)} / ${fmtBytes(d.total)} ({p})` : '', d ? `{p} of ${fmtBytes(d.total)}` : '', 85, 90)}</div>`;
}
function chipRow(a, max) {
  const guard = a.accept_accounts.length;
  const rest = [...a.modules.map((x) => `<span class="tagc ok">${esc(x)}</span>`), ...a.runners.map((x) => `<span class="tagc info">${esc(x)}</span>`), ...a.tags.map((x) => `<span class="tagc">#${esc(x)}</span>`)];
  const names = [...a.modules, ...a.runners, ...a.tags.map((t) => '#' + t)];
  const shown = rest.length > max - 1 ? max - 1 : rest.length;
  return `<div class="chipline"><span class="tagc acct ${guard ? 'warn' : ''}" title="${guard ? 'Runs only tasks labeled for: ' + esc(a.accept_accounts.join(', ')) : 'Runs any task'}">${esc(a.account)}${guard ? ' · guarded' : ''}</span>${rest.slice(0, shown).join('')}${rest.length > shown ? `<span class="tagc more" title="${esc(names.slice(shown).join(', '))}">+${rest.length - shown}</span>` : ''}</div>`;
}
function desksLine(a) {
  const mine = sessionsOn(a);
  const waiting = mine.filter((s) => s.status === 'waiting').length;
  const working = mine.filter((s) => s.status === 'working').length;
  if (!a.online) return `<span class="muted">last seen ${agoS(a.last_seen)}</span>`;
  if (!hasDesks(a)) return '<span class="muted">desks module off</span>';
  if (!mine.length) return '<span class="muted">no sessions</span>';
  return `${plural(mine.length, 'desk', 'desks')}${waiting ? ` · <span class="warn">${plural(waiting, 'needs', 'need')} you</span>` : working ? ` · <span class="ok">${working} working</span>` : ''}`;
}
function machineCard(a) {
  const m = stripModel(a, sessionsOn(a));
  const host = hostExtra(a);
  return `<article class="mcard${a.online ? '' : ' off'}" data-m="${esc(a.name)}">
<header>${Sprite.html(Sprite.machine(a), 'msprite big')}<div class="min0 grow"><h3 class="clamp2" title="${esc(a.name)}">${esc(a.name)}</h3>
<div class="mc-status"><span class="${a.online ? 'st-working' : 'st-idle'}"><i class="dot ${a.online ? 'working' : ''}"></i>${a.online ? 'Online' : 'Offline'}</span>${isStale(a) ? verChip(a) : `<span class="n build">build ${esc(agentVersion(a))}</span>`}</div></div></header>
<div class="mc-lines"><div class="n muted">${esc(a.ip)}${host ? ' · ' + esc(host) : ''}</div><div class="soft" title="${esc(osFull(a))}">${esc(osFriendly(a))} <span class="muted n">${esc(a.os)}/${esc(a.arch)}</span></div></div>
${chipRow(a, 3)}
${cardVitals(a, m)}
<footer><span class="n grow">${desksLine(a)}</span><button class="icon-btn" data-reinstall="${esc(a.name)}" aria-label="Reinstall ${esc(a.name)}" title="Reinstall: open the installer with this machine's settings filled in">${icon('undo')}</button><a class="btn sm" href="#/machine/${enc(a.name)}">${icon('open')}Open</a></footer>
</article>`;
}
function commandCenter() {
  const i = S.info;
  if (!i) return '<section class="sx"><div class="muted">Loading server details…</div></section>';
  const srv = { name: i.hostname, online: true, modules: ['desks'], accept_accounts: [], meta: { version: i.version }, stats: i.stats, os: i.os, arch: i.arch, last_seen: 0 };
  const m = stripModel(srv, []);
  const f = fleetState();
  const day = i.tasks_24h;
  const tc = i.task_counts;
  const running = int(tc.claimed) + int(tc.running);
  const chips = [
    `<span><b>${day.total}</b> tasks in 24 h${day.failed ? ` · <b class="bad">${day.failed} failed</b>` : ''}</span>`,
    `<span>avg <b>${day.succeeded ? span(day.avg_seconds) : '–'}</b></span>`,
    `<span><b>${int(tc.queued)}</b> queued · <b>${running}</b> running</span>`,
    `<span>builds in sync <b class="${f.inSync < f.total ? 'warn' : 'ok'}">${f.inSync}/${f.total}</b></span>`,
    `<span><b>${i.streams}</b> event streams</span>`,
    `<span>database <b>${fmtBytes(i.db_bytes)}</b></span>`,
  ];
  const rows = [
    ['Tasks, last 24 h', `<span class="n">${day.total} total</span>${day.succeeded ? ` <span class="ok n">${day.succeeded} ok</span>` : ''}${day.failed ? ` <span class="bad n">${day.failed} failed</span>` : ''}`],
    ['Average duration', `<span class="n">${day.succeeded ? span(day.avg_seconds) : '–'}</span>`],
    ['Queue', `<span class="n">${int(tc.queued)} queued · ${running} running</span>`],
    ['Agent build', i.version ? `<span class="n">${esc(i.version)}</span> <span class="muted n">${f.inSync}/${f.total} machines</span>` : '<span class="muted">unknown</span>'],
    ['Event streams', `<span class="n">${i.streams} live</span>`],
    ['Database', `<span class="n">${fmtBytes(i.db_bytes)}</span> <span class="muted n">${i.tasks_total} tasks</span>`],
    ['OS', `${esc(m.st.os_version || i.os)} <span class="muted n">${esc(i.os)}/${esc(i.arch)}</span>`],
    ['Uptime', `<span class="n">server ${span(Date.now() / 1000 - i.started_at)}</span>${m.st.host_uptime ? ` <span class="muted n">host ${span(m.st.host_uptime)}</span>` : ''}`],
  ];
  const table = healthTable(m);
  const alerts = [...m.alerts.filter((x) => x[0] !== 'info'), ...f.alerts];
  return `<section class="sx">
<div class="sx-row"><div class="sx-id">${Sprite.html('hive', 'msprite big')}<div class="min0"><small class="lbl">Command center</small><h2>${esc(i.hostname)}</h2>
<div class="muted n" title="${esc(osFull(srv))}">${esc(osFriendly(srv))} · server up ${span(Date.now() / 1000 - i.started_at)}${m.st.host_uptime ? ' · host up ' + span(m.st.host_uptime) : ''}</div></div></div>
<div class="badges left n cc-chips">${chips.join('')}</div>
${stripVitals(srv, m)}
<button class="btn sm sx-more" data-ccdetails aria-expanded="${S.ccDetails}" aria-controls="cc-details">${icon('down')}${S.ccDetails ? 'Hide details' : 'Details'}</button></div>
${alerts.length ? `<ul class="sx-alerts">${alerts.map(([lvl, text]) => `<li class="${lvl}"><i></i><span>${esc(text)}</span></li>`).join('')}</ul>` : ''}
${S.ccDetails ? `<div class="sx-details" id="cc-details"><div><h3>Hive</h3><dl class="sx-dl">${rows.map(([k, v]) => `<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl></div>
<div><h3>Server health, all mounts <span class="muted n">${m.st.collected_at ? 'collected ' + agoS(m.st.collected_at) : 'no stats yet'}</span></h3><div class="dtable">${table || '<span class="muted">The server has not collected any stats.</span>'}</div></div></div>` : '<div id="cc-details" hidden></div>'}
</section>`;
}
function machinesView() {
  const q = S.q.trim().toLowerCase();
  const list = S.agents.filter((a) => !q || [a.name, a.ip, a.hostname, a.account, ...a.tags].some((v) => v.toLowerCase().includes(q))).sort((a, b) => b.online - a.online || a.name.localeCompare(b.name));
  return `${commandCenter()}
<div class="mgrid">${list.map(machineCard).join('')}<button class="mcard addcard" data-addopen>${icon('plus')}<b>Add machine</b><span class="muted">One install command per machine</span></button></div>`;
}

const GHOST = '<svg class="spook" viewBox="0 0 11 11" shape-rendering="crispEdges" aria-hidden="true"><path fill="#eef0ff" d="M3 0h5v1h1v1h1v9H9v-1H8v1H6v-1H5v1H3v-1H2v1H1V2h1V1h1z"/><path fill="#1a2030" d="M3 3h2v2H3zM6 3h2v2H6z"/><path fill="#c9cdf0" d="M9 2h1v9H9z"/></svg>';
function graveView() {
  const q = S.q.trim().toLowerCase();
  const list = S.grave.filter((g) => (S.mfilter === 'all' || g.machine === S.mfilter) && (!q || [g.name, g.repoName, g.lastPrompt, g.machine].some((v) => v.toLowerCase().includes(q))));
  const machines = new Set(list.map((g) => g.machine)).size;
  const cards = list.map((g, i) => {
    const a = agent(g.machine);
    const off = !a || !a.online;
    const why = g.gone ? 'Its directory ' + g.cwd + ' no longer exists' : off ? g.machine + ' is offline' : `Resume on ${g.machine}: cd ${shq(g.cwd)} && claude --resume ${shq(g.id)}`;
    return `<div class="dcard" title="${esc(g.recap || g.lastPrompt)}">
<div class="dscene" data-static="grave-${esc(g.key)}">${Desk.html({ id: g.id, status: 'idle', agents: { running: [] } }, 'fill')}<span class="float f${i % 5}">${GHOST}</span></div>
<div class="dplate"><h4>${esc(g.name)}</h4><div class="dsub">${esc(g.repoName)} · ${esc(g.machine)}</div><div class="dsub n">ended ${ago(g.endedAt)}</div></div>
<div class="dfoot"><span class="n">${usd(g.cost)}</span><button class="res" data-raise="${esc(g.key)}"${g.gone || off || S.raising === g.key ? ' disabled' : ''} title="${esc(why)}">${icon('undo')}${S.raising === g.key ? 'Rising…' : 'Resurrect'}</button></div></div>`;
  }).join('');
  return `<div class="grave-head"><span>${list.length} ended session${list.length === 1 ? '' : 's'} with a saved transcript on ${machines} machine${machines === 1 ? '' : 's'}</span><span class="muted">Claude Code keeps transcripts for about 30 days</span></div>
${list.length ? `<div class="night">${cards}</div>` : '<div class="empty">Nobody here. Every recent session is still running.</div>'}`;
}

function machinePick(label, side) {
  const v = S.view;
  const cur = v === 'floor' || v === 'machine' ? (v === 'machine' ? S.machine : 'all') : S.mfilter;
  const count = (a) => (v === 'tasks' ? S.tasks.filter((t) => t.agent_name === a.name || t.target_name === a.name).length : v === 'graveyard' ? S.grave.filter((g) => g.machine === a.name).length : S.sessions.filter((s) => s.machine === a.name).length);
  const total = v === 'tasks' ? S.tasks.length : v === 'graveyard' ? S.grave.length : S.sessions.length;
  const item = (key, name, n, off) => `<button role="menuitem" data-mpick="${esc(key)}" class="${cur === key ? 'done' : ''}${off ? ' dim' : ''}"><span>${esc(name)}</span><small>${n}</small>${cur === key ? icon('check') : ''}</button>`;
  const open = S.pickMenu === 'machine';
  const here = cur === 'all' ? null : agent(cur);
  return `<div class="menu-wrap"><button class="pick${label ? ' slim' : ''}${open ? ' on' : ''}" data-pick="machine" aria-haspopup="menu" aria-expanded="${open}">${icon('server')}<span>${label || (cur === 'all' ? 'All machines' : esc(cur))}</span>${label ? '' : `<small>${here ? count(here) : S.agents.length}</small>`}${icon('down')}</button>
${open ? `<div class="menu repo-menu ${side || ''}" role="menu">${item('all', 'All machines', total)}${S.agents.map((a) => item(a.name, a.name, count(a), !a.online)).join('')}</div>` : ''}</div>`;
}
const cardSeg = () => `<div class="seg" role="group" aria-label="Card style"><button data-cardmode="a" aria-pressed="${S.card === 'a'}" title="Scene: large desk sprite per session">Scene</button><button data-cardmode="b" aria-pressed="${S.card === 'b'}" title="Compact: small sprite, more facts per session">Compact</button></div>`;
function filtersHtml() {
  const v = S.view;
  if (v === 'machines') return `<button class="btn primary" data-addopen>${icon('plus')}Add machine</button>`;
  if (v === 'machine') { const a = agent(S.machine); if (!a || roomState(a, S.sessions.filter((s) => s.machine === S.machine).length) !== 'ok') return ''; }
  let html = v === 'machine' ? '' : machinePick();
  if (v === 'tasks' || v === 'graveyard') return html;
  const scope = v === 'machine' ? S.sessions.filter((s) => s.machine === S.machine) : S.sessions;
  if (v === 'machine') {
    const repos = [...S.repos].filter(([k]) => k.startsWith(S.machine + '|')).map(([, r]) => r).sort((a, b) => a.name.localeCompare(b.name));
    const current = S.repo === 'all' ? null : repos.find((r) => r.key === S.repo);
    const ritem = (key, name, n) => `<button role="menuitem" data-repo="${esc(key)}"${S.repo === key ? ' class="done"' : ''}><span>${esc(name)}</span><small>${n}</small>${S.repo === key ? icon('check') : ''}</button>`;
    html += `<div class="menu-wrap"><button class="pick${S.pickMenu === 'repo' ? ' on' : ''}" data-pick="repo" aria-haspopup="menu" aria-expanded="${S.pickMenu === 'repo'}">${icon('folder')}<span>${current ? esc(current.name) : 'All repos'}</span><small>${current ? current.sessions.length : repos.length}</small>${icon('down')}</button>
${S.pickMenu === 'repo' ? `<div class="menu repo-menu" role="menu">${ritem('all', 'All repos', scope.length)}${repos.map((r) => ritem(r.key, r.name, r.sessions.length)).join('')}</div>` : ''}</div>`;
  }
  if (v === 'ledger') html += `<button class="pill tp" data-group aria-pressed="${S.group}">Group by machine</button>`;
  html += `<button class="pill" data-filter="working" aria-pressed="${S.working}"><i></i>Working<small>${scope.filter((s) => s.status !== 'idle').length}</small></button>
<button class="pill" data-filter="dirty" aria-pressed="${S.dirty}">Uncommitted<small>${scope.filter((s) => { const r = repoOf(s); return r && r.dirty; }).length}</small></button>`;
  return v === 'ledger' ? html : html + cardSeg();
}

const FIND = { floor: 'Find a desk, repo or machine', machine: 'Find a desk, repo or branch', ledger: 'Find a desk, repo or machine', tasks: 'Find a task by id, input or machine', machines: 'Find a machine, tag or address', graveyard: 'Find an ended session' };
const themeMode = () => { const m = load('hm_theme'); return m === 'light' || m === 'dark' ? m : 'auto'; };
const THEME = { auto: ['monitor', 'Theme: follows the system. Click for light.'], light: ['sun', 'Theme: light. Click for dark.'], dark: ['moon', 'Theme: dark. Click to follow the system.'] };
let pending = false;
function schedule() {
  if (pending) return;
  pending = true;
  setTimeout(() => { pending = false; render(); }, 40);
}
function keepSelects(fn) {
  const kept = [...document.querySelectorAll('select[data-keep]')].map((el) => [el.id, el.value]);
  fn();
  for (const [id, value] of kept) { const el = document.getElementById(id); if (el && el.value !== value && [...el.options].some((o) => o.value === value)) el.value = value; }
}
function render() {
  derive();
  const all = S.sessions;
  const n = (st) => all.filter((s) => s.status === st).length;
  const sum = (f) => all.reduce((a, s) => a + f(s), 0);
  const online = S.agents.filter((a) => a.online).length;
  const active = (st) => S.tasks.filter((t) => st.includes(t.status)).length;
  patch($('#chips'), S.loaded ? `<a href="#/machines" class="${online && online === S.agents.length ? 'ok' : ''}">${online}/${S.agents.length} machines online</a><span class="ok">${n('working')} working</span>${n('waiting') ? `<span class="warn">${n('waiting')} need you</span>` : ''}<span>${all.length} desks</span><span>${tok(sum((s) => s.tokens.in))} in · ${tok(sum((s) => s.tokens.out))} out</span><span>${usd(sum((s) => s.cost))} total</span><a href="#/tasks" class="info">${active(['queued'])} queued · ${active(['claimed', 'running'])} running</a>` : '');
  const tab = S.view === 'machine' ? 'floor' : S.view;
  document.querySelectorAll('[data-tab]').forEach((b) => b.setAttribute('aria-selected', String(b.dataset.tab === tab)));
  $('#tasksN').textContent = active(['queued', 'scheduled', 'claimed', 'running']) || '';
  $('#machinesN').textContent = S.loaded ? online + '/' + S.agents.length : '';
  $('#graveN').textContent = S.grave.length || '';
  $('#q').placeholder = FIND[S.view];
  patch($('#filters'), filtersHtml());
  const views = { floor: floorView, machine: machineView, ledger: ledgerView, tasks: tasksView, machines: machinesView, graveyard: graveView };
  keepSelects(() => patch($('#view'), S.loaded ? views[S.view]() : '<div class="empty">Loading…</div>'));
  if (S.loaded && S.view === 'floor') {
    const cols = measureCols();
    if (cols !== S.cols[S.card]) { S.cols[S.card] = cols; patch($('#view'), floorView()); }
  }
  patch($('#modal'), overlays());
  document.querySelectorAll('[data-add]').forEach((el) => {
    if (el === document.activeElement) return;
    if (el.type === 'checkbox') el.checked = !!S.add[el.dataset.add]; else el.value = S.add[el.dataset.add];
  });
  fillOut();
  document.body.classList.toggle('locked', !!(S.closing || S.addOpen || S.openTask));
  $('#sync').className = 'sync ' + (S.live ? 'live' : 'lost');
  $('#sync-label').textContent = S.live ? 'Live' : 'Reconnecting…';
  const [ic, title] = THEME[themeMode()];
  patch($('#theme'), icon(ic));
  $('#theme').title = title;
  patch($('#foot'), `<span>${S.live ? 'Live' : 'Reconnecting…'}</span>${S.info ? `<span>hivemind ${esc(S.info.version)} on ${esc(S.info.hostname)}</span>` : ''}<span>Cost: per-message token usage at list prices, priced in the browser, subagents included</span><span>Machines with the desks module report their sessions every few seconds while this page is open</span>`);
}

function route() {
  const parts = location.hash.replace(/^#\/?/, '').split('/').filter(Boolean).map((p) => { try { return decodeURIComponent(p); } catch (_) { return p; } });
  const v = parts[0] || 'floor';
  S.openTask = null;
  S.addOpen = false;
  S.cancelArm = false;
  S.pickMenu = null;
  if (v === 'machine' && parts[1]) {
    if (S.machine !== parts[1]) S.repo = 'all';
    S.view = 'machine';
    S.machine = parts[1];
    if (parts[2]) S.sel = parts[1] + '/' + parts[2];
  } else if (v === 'tasks') {
    S.view = 'tasks';
    const t = parts[1] && S.tasks.find((x) => x.id.startsWith(parts[1]));
    S.openTask = t ? t.id : null;
    if (t && S.out.id !== t.id) loadOutput(t.id);
    if (t && !(S.full && S.full.id === t.id)) { S.full = null; loadFull(t.id); }
  } else if (v === 'machines') {
    S.view = 'machines';
    S.addOpen = parts[1] === 'add';
    if (S.addOpen && !S.token) loadToken();
  } else S.view = ['ledger', 'graveyard'].includes(v) ? v : 'floor';
  render();
}
const go = (hash) => { if (location.hash === hash) route(); else location.hash = hash; };

async function copyText(text) {
  if (navigator.clipboard && navigator.clipboard.writeText) {
    const done = await navigator.clipboard.writeText(text).then(() => true, () => false);
    if (done) return true;
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.className = 'clip-ta';
  document.body.append(ta);
  ta.select();
  let ok = false;
  try { ok = document.execCommand('copy'); } catch (_) { ok = false; }
  ta.remove();
  return ok;
}
function copied(key) {
  S.copied = key;
  render();
  setTimeout(() => { S.copied = null; S.menu = false; render(); }, 1100);
}
function closeOverlay() {
  if (S.closing) { S.closing = null; render(); } else if (S.addOpen) go('#/machines'); else if (S.openTask) go('#/tasks');
}
function fillAdd(name) {
  const a = agent(name);
  if (!a) { S.add = blankAdd(); return; }
  S.add = { existing: a.name, name: a.name, tags: a.tags.join(','), account: a.account === 'personal' ? '' : a.account, guarded: a.accept_accounts.length > 0, accept: a.accept_accounts.join(','), desks: hasDesks(a), others: a.modules.filter((m) => m !== 'desks' && /^[a-z][a-z0-9-]{0,31}$/.test(m)) };
}
async function loadToken() {
  try {
    S.token = str(obj(await api('/api/install-token')).token) || null;
    schedule();
  } catch (_) {
    toast('Could not load the token: fill it in manually', false);
  }
}

async function api(path, opts) {
  const res = await fetch(path, Object.assign({ headers: { 'Content-Type': 'application/json' } }, opts));
  if (res.status === 401) { location.href = '/login'; throw new Error('unauthorized'); }
  if (!res.ok) { const e = new Error((await res.text()).trim().slice(0, 300) || res.statusText); e.status = res.status; throw e; }
  if (res.status === 204) return null;
  return res.json();
}
function upsert(list, item, same) {
  const i = list.findIndex(same);
  if (i >= 0) list[i] = item; else list.push(item);
}
async function refresh() {
  const [agents, tasks] = await Promise.all([api('/api/agents'), api('/api/tasks?limit=100')]);
  S.agents = arr(agents).map(normAgent);
  S.tasks = arr(tasks).map(normTask);
  S.loaded = true;
}
async function refreshInfo() {
  try { S.info = normInfo(await api('/api/info')); } catch (_) { return; }
  schedule();
}
async function loadDesks() {
  let list;
  try { list = arr(await api('/api/modules/desks')); } catch (_) { return; }
  const next = {};
  for (const v of list) next[str(obj(v).agent_name)] = normSnap(obj(v).data);
  S.desks = next;
  schedule();
}
const deskTimers = new Map();
function nudgeDesk(agentId) {
  if (deskTimers.has(agentId)) return;
  deskTimers.set(agentId, setTimeout(async () => {
    deskTimers.delete(agentId);
    try {
      const v = obj(await api(`/api/agents/${enc(agentId)}/modules/desks`));
      S.desks[str(v.agent_name)] = normSnap(v.data);
    } catch (e) {
      const a = S.agents.find((x) => x.id === agentId);
      if (e.status === 404 && a) delete S.desks[a.name];
    }
    schedule();
  }, 250));
}
function watch() {
  if (document.visibilityState !== 'visible') return;
  api('/api/modules/desks/watch', { method: 'POST' }).catch(() => null);
}
function handleEvent(ev) {
  const type = str(ev.type);
  if (type === 'agent.registered' || type === 'agent.online' || type === 'agent.offline') {
    if (!ev.agent) return;
    const a = normAgent(ev.agent);
    upsert(S.agents, a, (x) => x.id === a.id || x.name === a.name);
  } else if (type === 'agent.removed') {
    if (!ev.agent) return;
    const a = normAgent(ev.agent);
    S.agents = S.agents.filter((x) => x.id !== a.id && x.name !== a.name);
    delete S.desks[a.name];
  } else if (type === 'task.queued' || type === 'task.claimed' || type === 'task.running' || type === 'task.cancel' || type === 'task.done') {
    if (!ev.task) return;
    const t = normTask(ev.task);
    upsert(S.tasks, t, (x) => x.id === t.id);
  } else if (type === 'task.output') {
    if (S.out.id !== ev.task_id) return;
    const p = { seq: int(ev.seq), chunk: str(ev.chunk) };
    if (S.out.loading) S.out.pending.push(p);
    else if (p.seq > S.out.seq) { S.out.seq = p.seq; S.out.chunks.push(p.chunk); }
    else return;
  } else if (type === 'module.updated') {
    if (ev.module === 'desks' && ev.agent_id) nudgeDesk(str(ev.agent_id));
    return;
  } else return;
  schedule();
}
let everLive = false;
function connect() {
  const es = new EventSource('/api/events');
  es.onopen = () => {
    S.live = true;
    if (everLive) refresh().then(loadDesks).catch(() => null);
    everLive = true;
    schedule();
  };
  es.onerror = () => { S.live = false; schedule(); };
  es.onmessage = (e) => {
    let ev;
    try { ev = JSON.parse(e.data); } catch (_) { return; }
    if (ev && typeof ev === 'object') handleEvent(ev);
  };
}

document.addEventListener('click', (e) => {
  const hit = (sel) => e.target.closest(sel);
  let el;
  if ((el = hit('[data-pick]'))) { S.pickMenu = S.pickMenu === el.dataset.pick ? null : el.dataset.pick; S.menu = false; render(); return; }
  if ((el = hit('[data-menu]'))) { S.menu = !S.menu; S.pickMenu = null; S.copied = null; render(); return; }
  if ((el = hit('[data-copy]'))) { const key = el.dataset.key; copyText(el.dataset.copy).then((ok) => (ok ? copied(key) : toast('Copy failed: select the text manually', false))); return; }
  const hadMenu = S.menu || S.pickMenu;
  S.menu = false;
  S.pickMenu = null;
  if ((el = hit('[data-veil-close]')) || ((el = hit('[data-veil]')) && e.target === el)) { closeOverlay(); return; }
  if ((el = hit('[data-mpick]'))) {
    const k = el.dataset.mpick;
    if (S.view === 'floor' || S.view === 'machine') go(k === 'all' ? '#/floor' : '#/machine/' + enc(k)); else { S.mfilter = k; render(); }
    return;
  }
  if ((el = hit('[data-repo]'))) { S.repo = el.dataset.repo; render(); return; }
  if ((el = hit('[data-filter]'))) { if (el.dataset.filter === 'dirty') S.dirty = !S.dirty; else S.working = !S.working; render(); return; }
  if ((el = hit('[data-ccdetails]'))) {
    S.ccDetails = !S.ccDetails;
    try { sessionStorage.setItem('hm_cc_details', S.ccDetails ? '1' : '0'); } catch (_) { S.note = null; }
    render();
    return;
  }
  if ((el = hit('[data-details]'))) {
    S.details = !S.details;
    try { sessionStorage.setItem('hm_details', S.details ? '1' : '0'); } catch (_) { S.note = null; }
    render();
    return;
  }
  if ((el = hit('[data-more]'))) {
    const name = el.dataset.more;
    const closing = S.open.has(name);
    if (closing) S.open.delete(name); else S.open.add(name);
    try { sessionStorage.setItem('hm_open', JSON.stringify([...S.open])); } catch (_) { S.note = null; }
    render();
    if (closing) { const room = el.closest('.room'); if (room && room.getBoundingClientRect().top < 0) room.scrollIntoView({ block: 'start' }); }
    return;
  }
  if ((el = hit('[data-group]'))) { S.group = !S.group; save('hm_group', S.group ? '1' : '0'); render(); return; }
  if ((el = hit('[data-cardmode]'))) { S.card = el.dataset.cardmode === 'a' ? 'a' : 'b'; save('hm_card', S.card); render(); return; }
  if ((el = hit('[data-tfilter]'))) { S.tfilter = el.dataset.tfilter; render(); return; }
  if ((el = hit('[data-sort]'))) { const k = el.dataset.sort; S.sort = { key: k, dir: S.sort.key === k ? -S.sort.dir : ['name', 'repo', 'machine'].includes(k) ? 1 : -1 }; render(); return; }
  if ((el = hit('[data-act]'))) { if (!el.disabled) act(el.dataset.act); return; }
  if ((el = hit('[data-close]'))) { S.closing = S.sel; render(); return; }
  if ((el = hit('[data-closeok]'))) {
    const s = S.sessions.find((x) => x.key === S.closing);
    S.closing = null;
    if (!s) { render(); return; }
    toast('Closing session…', true, 50000);
    sendAction(s.machine, s.id, 'close').then((out) => toast(out.message, out.ok, 5000));
    return;
  }
  if ((el = hit('[data-raise]'))) {
    if (el.disabled) return;
    const g = S.grave.find((x) => x.key === el.dataset.raise);
    if (!g) return;
    S.raising = g.key;
    render();
    sendAction(g.machine, g.id, 'resurrect').then((out) => {
      S.raising = null;
      if (out.ok && S.desks[g.machine]) S.desks[g.machine].grave = S.desks[g.machine].grave.filter((x) => x.id !== g.id);
      toast(out.message, out.ok, 6000);
    });
    return;
  }
  if ((el = hit('[data-raw]'))) { S.raw = !S.raw; render(); return; }
  if ((el = hit('[data-cancel]'))) {
    if (!S.cancelArm) { S.cancelArm = true; render(); setTimeout(() => { if (S.cancelArm) { S.cancelArm = false; render(); } }, 4000); return; }
    S.cancelArm = false;
    api(`/api/tasks/${enc(S.openTask)}/cancel`, { method: 'POST' }).then(() => toast('Cancel requested'), (err) => toast('Cancel failed: ' + err.message, false));
    return;
  }
  if ((el = hit('[data-addopen]'))) { S.add = blankAdd(); go('#/machines/add'); return; }
  if ((el = hit('[data-reinstall]'))) { fillAdd(el.dataset.reinstall); go('#/machines/add'); return; }
  if ((el = hit('[data-copycmd]'))) { const k = el.dataset.copycmd === 'ps' ? 'ps' : 'sh'; copyText(k === 'sh' ? cmdSh() : cmdPs()).then((ok) => (ok ? copied(k) : toast('Copy failed: select the text manually', false))); return; }
  if ((el = hit('.cmd pre'))) { const range = document.createRange(); range.selectNodeContents(el); const pick = window.getSelection(); pick.removeAllRanges(); pick.addRange(range); return; }
  if ((el = hit('#theme'))) {
    const next = { auto: 'light', light: 'dark', dark: 'auto' }[themeMode()];
    save('hm_theme', next);
    if (next === 'auto') document.documentElement.removeAttribute('data-theme'); else document.documentElement.setAttribute('data-theme', next);
    render();
    return;
  }
  if ((el = hit('#logout'))) { api('/api/logout', { method: 'POST' }).catch(() => null).then(() => { location.href = '/login'; }); return; }
  if ((el = hit('[data-task]'))) { go('#/tasks/' + enc(el.dataset.task.slice(0, 12))); return; }
  if ((el = hit('[data-sel]'))) {
    const key = el.dataset.sel;
    const cut = key.lastIndexOf('/');
    const [m, id] = [key.slice(0, cut), key.slice(cut + 1)];
    S.sel = key;
    if (S.view === 'machine' && S.machine === m) { history.replaceState(null, '', '#/machine/' + enc(m) + '/' + enc(id)); render(); } else go('#/machine/' + enc(m) + '/' + enc(id));
    return;
  }
  if (hadMenu) render();
});
document.addEventListener('input', (e) => {
  const el = e.target;
  if (el.id === 'q') { S.q = el.value; render(); return; }
  if (el.dataset && el.dataset.add) {
    const k = el.dataset.add;
    if (k === 'existing') { fillAdd(el.value); el.blur(); } else if (k === 'desks' || k === 'guarded') S.add[k] = el.checked; else if (k === 'name' || k === 'tags' || k === 'account') S.add[k] = el.value;
    render();
    return;
  }
  if (el.id === 'f-mode') { S.danger = el.value === 'bypassPermissions'; render(); }
});
document.addEventListener('submit', (e) => {
  if (e.target.id !== 'submit') return;
  e.preventDefault();
  const v = (id) => $('#' + id).value;
  api('/api/tasks', {
    method: 'POST',
    body: JSON.stringify({
      prompt: v('f-prompt'), runner: v('f-runner'), target_name: v('f-target'), target_account: v('f-account'), target_tags: v('f-tags').split(',').map((s) => s.trim()).filter(Boolean),
      workdir: v('f-workdir'), model: v('f-model'), permission_mode: v('f-mode'), submitted_by: 'dashboard',
    }),
  }).then((t) => {
    $('#f-prompt').value = '';
    const task = normTask(t);
    if (!S.tasks.some((x) => x.id === task.id)) S.tasks.push(task);
    toast('Task ' + task.id.slice(0, 8) + ' queued');
  }, (err) => toast('Submit failed: ' + err.message, false));
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') { if (S.menu || S.pickMenu) { S.menu = false; S.pickMenu = null; render(); } else closeOverlay(); }
  if (e.key === '/' && !e.target.matches('input,textarea,select')) { e.preventDefault(); $('#q').focus(); }
  if (e.key === 'Enter' && e.target.matches('tr[data-sel],tr[data-task]')) e.target.click();
});
document.addEventListener('visibilitychange', watch);
let resizeTimer = null;
window.addEventListener('resize', () => { clearTimeout(resizeTimer); resizeTimer = setTimeout(() => { if (S.view === 'floor') render(); }, 150); });
window.addEventListener('hashchange', route);
document.addEventListener('DOMContentLoaded', () => {
  Sprite.mount();
  route();
  refresh().then(() => { route(); return loadDesks(); }).catch((e) => toast('Load failed: ' + e.message, false));
  refreshInfo();
  connect();
  watch();
  setInterval(watch, 20000);
  setInterval(() => { refreshInfo(); render(); }, 30000);
});
