'use strict';

/* ContaLocal web console: a small, dependency-free SPA over the same API. */

const TOKEN_KEY = 'cl.token';
const state = {
  token: sessionStorage.getItem(TOKEN_KEY) || '',
  cache: {},
};

const $ = (sel) => document.querySelector(sel);
const esc = (v) =>
  String(v ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const rid = () => (crypto.randomUUID ? crypto.randomUUID() : String(Date.now()) + '-' + Math.random());
const one = (res) => (res && Array.isArray(res.data) ? res.data[0] : null);
const many = (res) => (res && Array.isArray(res.data) ? res.data : []);
const fmtDate = (s) => (s ? new Date(s).toLocaleString() : '—');
const fmtBytes = (mb) => (mb ? Math.round(mb / 1024) + ' GB' : '—');
const fmtSize = (b) => {
  if (b === null || b === undefined) return '—';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let n = Number(b), i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(1)) + ' ' + units[i];
};
const statusBadge = (s) => '<span class="badge badge-' + esc(s) + '">' + esc(s) + '</span>';

const PRODUCTS = [
  ['V153', 'Cloud VPS 4 (2026)'],
  ['V154', 'Cloud VPS 6'],
  ['V155', 'Cloud VPS 8'],
  ['V156', 'Cloud VPS 12'],
];
const REGIONS = ['EU', 'US-central', 'US-east', 'US-west', 'SIN', 'UK', 'AUS', 'JPN', 'IND'];
const AUDIT_KINDS = [
  ['tags', 'tags'], ['assignments', 'tag assignments'], ['secrets', 'secrets'],
  ['private-networks', 'private networks'], ['vips', 'VIPs'], ['users', 'users'],
  ['roles', 'roles'], ['firewalls', 'firewalls'], ['instances', 'instances'],
  ['instance-actions', 'instance actions'], ['images', 'images'], ['snapshots', 'snapshots'],
  ['dns-zones', 'DNS zones'], ['dns-records', 'DNS records'], ['object-storages', 'object storages'],
];
const RESOURCE_TYPES = ['instance', 'image', 'object-storage', 'private-network', 'vip', 'firewall', 'dns-zone'];

/* ---------------- transport ---------------- */

async function api(path, { method = 'GET', body } = {}) {
  const headers = { Authorization: 'Bearer ' + state.token, 'x-request-id': rid() };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  const res = await fetch(path, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  const text = await res.text();
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch { data = { message: text }; }
  }
  if (res.status === 401) {
    logout();
    throw new Error('Session expired, sign in again');
  }
  if (!res.ok) {
    const msg = data && data.message;
    throw new Error(Array.isArray(msg) ? msg.join('; ') : msg || res.status + ' ' + res.statusText);
  }
  return data;
}

/* ---------------- ui primitives ---------------- */

function toast(message, kind = 'ok') {
  const el = document.createElement('div');
  el.className = 'toast ' + kind;
  el.textContent = message;
  $('#toasts').appendChild(el);
  setTimeout(() => el.remove(), 4500);
}

function fail(err) {
  toast(err && err.message ? err.message : String(err), 'error');
}

function closeModal() {
  document.querySelectorAll('.overlay').forEach((el) => el.remove());
}

function modal(title, bodyHTML, { wide = false } = {}) {
  closeModal();
  const wrap = document.createElement('div');
  wrap.className = 'overlay';
  wrap.innerHTML =
    '<div class="modal' + (wide ? ' wide' : '') + '">' +
    '<header><h2>' + esc(title) + '</h2><button class="icon-btn" data-act="close-modal" aria-label="Close">×</button></header>' +
    '<div class="modal-body">' + bodyHTML + '</div></div>';
  document.body.appendChild(wrap);
  wrap.addEventListener('click', (e) => { if (e.target === wrap) closeModal(); });
  const first = wrap.querySelector('input, select, textarea, button');
  if (first) first.focus();
}

const formHandlers = {};
const onForm = (name, fn) => { formHandlers[name] = fn; };

function navItem(href, icon, label) {
  const active = ('#/' + (state.route || '')).startsWith(href) ? ' active' : '';
  return '<a class="nav-link' + active + '" href="' + href + '"><span class="ico">' + icon + '</span>' + esc(label) + '</a>';
}

function layout(active, view) {
  document.title = (view.title ? view.title + ' · ' : '') + 'ContaLocal Console';
  $('#app').className = '';
  $('#app').innerHTML =
    '<div class="shell"><aside class="sidebar">' +
    '<div class="brand"><img class="brand-mark" src="favicon.svg" alt=""><span>ContaLocal</span></div>' +
    '<div class="nav-section">Compute</div>' +
    navItem('#/overview', '◈', 'Overview') +
    navItem('#/instances', '▣', 'Instances') +
    navItem('#/networks', '⇄', 'Private networks') +
    navItem('#/firewalls', '⛨', 'Firewalls') +
    navItem('#/storage', '▤', 'Object storage') +
    '<div class="nav-section">Services</div>' +
    navItem('#/dns', '⌘', 'DNS') +
    navItem('#/tags', '◷', 'Tags') +
    navItem('#/secrets', '⚿', 'Secrets') +
    navItem('#/iam', '☰', 'Users & roles') +
    '<div class="nav-section">System</div>' +
    navItem('#/audits', '≡', 'Audit log') +
    navItem('#/api', '{}', 'API coverage') +
    '<div class="sidebar-foot">' +
    '<span class="small">' + esc(state.user || 'local') + '</span>' +
    '<button class="btn small ghost" data-act="logout">Sign out</button>' +
    '</div></aside>' +
    '<main class="main">' +
    '<div class="topbar"><div><h1>' + esc(view.title || '') + '</h1>' +
    (view.subtitle ? '<div class="sub">' + esc(view.subtitle) + '</div>' : '') +
    '</div><div class="topbar-actions">' + (view.actions || '') + '</div></div>' +
    '<div id="view">' + (view.body || '') + '</div></main></div>';
  if (view.after) view.after();
}

function empty(text) { return '<div class="empty">' + esc(text) + '</div>'; }

/* ---------------- login ---------------- */

function loginView(message) {
  document.title = 'Sign in · ContaLocal Console';
  $('#app').className = '';
  $('#app').innerHTML =
    '<div class="login-wrap"><form class="login-card" data-form="login">' +
    '<h1>ContaLocal</h1><p>Console for the local API emulator.</p>' +
    (message ? '<p class="toast error" style="display:block">' + esc(message) + '</p>' : '') +
    '<div class="field"><label>API user</label><input name="username" value="owner@example.com" autocomplete="username"></div>' +
    '<div class="field"><label>API password</label><input name="password" type="password" value="lab" autocomplete="current-password"></div>' +
    '<div class="field"><label>Client id</label><input name="clientId" value="local"></div>' +
    '<div class="field"><label>Client secret</label><input name="clientSecret" type="password" value="local"></div>' +
    '<div class="form-actions"><button class="btn primary" type="submit">Sign in</button></div>' +
    '<div class="hint">The emulator accepts any credentials unless strict auth is enabled. The token is kept in this tab only.</div>' +
    '</form></div>';
}

function logout() {
  state.token = '';
  state.user = '';
  sessionStorage.removeItem(TOKEN_KEY);
  sessionStorage.removeItem('cl.user');
  loginView();
}

onForm('login', async (data, form) => {
  const body = new URLSearchParams({
    grant_type: 'password',
    client_id: data.clientId || 'local',
    client_secret: data.clientSecret || 'local',
    username: data.username,
    password: data.password,
  });
  const res = await fetch('/auth/realms/contalocal/protocol/openid-connect/token', {
    method: 'POST',
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
    body,
  });
  const payload = await res.json().catch(() => ({}));
  if (!res.ok || !payload.access_token) throw new Error(payload.error_description || payload.error || 'Sign in failed');
  state.token = payload.access_token;
  state.user = data.username;
  sessionStorage.setItem(TOKEN_KEY, state.token);
  sessionStorage.setItem('cl.user', state.user);
  location.hash = '#/overview';
  render();
});

/* ---------------- overview ---------------- */

async function viewOverview() {
  const [inst, nets, fws, zones, storages, tags, users, health, coverage] = await Promise.all([
    api('/v1/compute/instances?size=100'),
    api('/v1/private-networks?size=100'),
    api('/v1/firewalls?size=100'),
    api('/v1/dns/zones?size=100'),
    api('/v1/object-storages?size=100'),
    api('/v1/tags?size=100'),
    api('/v1/users?size=100'),
    fetch('/_contalocal/health').then((r) => r.json()).catch(() => null),
    api('/_contalocal/coverage'),
  ]);
  const instances = many(inst);
  const byStatus = {};
  for (const i of instances) byStatus[i.status] = (byStatus[i.status] || 0) + 1;
  const status = health && health.status ? health.status : 'unknown';
  return {
    title: 'Overview',
    subtitle: 'Everything the emulator currently manages.',
    actions: '<button class="btn" data-act="refresh">Refresh</button>',
    body:
      '<div class="grid cols-4">' +
      stat('Instances', instances.length, Object.entries(byStatus).map(([k, v]) => v + ' ' + k).join(' · ')) +
      stat('Private networks', many(nets).length, 'isolated L2 networks') +
      stat('Firewalls', many(fws).length, 'enforced in guests') +
      stat('DNS zones', many(zones).length, 'plus instance PTRs') +
      stat('Object storages', many(storages).length, 'metadata (S3 on s3gw)') +
      stat('Tags', many(tags).length, 'for organisation') +
      stat('Users', many(users).length, 'API users') +
      stat('API operations', (coverage && coverage.implemented ? coverage.implemented.length : 0), 'implemented endpoints') +
      '</div>' +
      '<div class="grid cols-2" style="margin-top:16px">' +
      '<div class="card"><h2>Engine</h2><dl class="kv">' +
      '<dt>Status</dt><dd>' + statusBadge(status) + '</dd>' +
      '<dt>Runtime</dt><dd>' + esc(health && health.runtime ? health.runtime : '—') + '</dd>' +
      '<dt>Services</dt><dd>' + esc(health && health.services ? health.services.join(', ') : '—') + '</dd>' +
      '<dt>API</dt><dd><a href="/v1">/v1</a> · <a href="/_contalocal/coverage">coverage</a></dd>' +
      '</dl></div>' +
      '<div class="card"><h2>Quick start</h2><p class="muted small">Create an instance, attach a private network, then open a firewall. Everything here uses the same API real clients use, so changes are visible to <code>cntb</code> and Terraform immediately.</p>' +
      '<div class="toolbar" style="margin-bottom:0"><a class="btn primary" href="#/instances">Instances</a><a class="btn" href="#/firewalls">Firewalls</a><a class="btn" href="#/dns">DNS</a></div></div>' +
      '</div>' +
      (instances.length ? '<div class="card" style="margin-top:16px"><h2>Instances</h2>' + instanceTable(instances.slice(0, 8), true) + '</div>' : ''),
    after: bindTableRows,
  };
}

function stat(label, value, hint) {
  return '<div class="stat"><div class="label">' + esc(label) + '</div><div class="value">' + esc(value) +
    (hint ? ' <small>' + esc(hint) + '</small>' : '') + '</div></div>';
}

/* ---------------- instances ---------------- */

function instanceTable(list, compact) {
  if (!list.length) return empty('No instances yet.');
  const rows = list.map((i) => {
    const ip = i.ipConfig && i.ipConfig.v4 ? i.ipConfig.v4.ip : '';
    const ip6 = i.ipConfig && i.ipConfig.v6 ? i.ipConfig.v6.ip : '';
    return '<tr class="clickable" data-href="#/instances/' + esc(i.instanceId) + '">' +
      '<td><strong>' + esc(i.name) + '</strong><div class="muted small">' + esc(i.displayName || '') + '</div></td>' +
      '<td>' + statusBadge(i.status) + '</td>' +
      '<td>' + esc(i.productName || i.productId) + '<div class="muted small">' + esc(i.cpuCores) + ' vCPU · ' + esc(fmtBytes(i.ramMb)) + '</div></td>' +
      '<td class="nowrap">' + esc(ip) + (compact ? '' : '<div class="muted small mono">' + esc(ip6) + '</div>') + '</td>' +
      '<td>' + esc(i.region) + '<div class="muted small">' + esc(i.dataCenter || '') + '</div></td>' +
      '</tr>';
  });
  return '<table><thead><tr><th>Name</th><th>Status</th><th>Plan</th><th>Public IP</th><th>Region</th></tr></thead><tbody>' +
    rows.join('') + '</tbody></table>';
}

async function viewInstances() {
  const [inst, images, secrets] = await Promise.all([
    api('/v1/compute/instances?size=100'),
    api('/v1/compute/images?size=100'),
    api('/v1/secrets?size=100'),
  ]);
  state.cache.images = many(images).filter((i) => i.standardImage);
  state.cache.secrets = many(secrets);
  return {
    title: 'Instances',
    subtitle: many(inst).length + ' instance(s)',
    actions: '<button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="inst-create-open">New instance</button>',
    body: '<div class="toolbar"><input type="search" id="inst-filter" placeholder="Filter by name, IP, status…"></div><div class="card" id="inst-table">' +
      instanceTable(many(inst)) + '</div>',
    after: () => {
      bindTableRows();
      const filter = $('#inst-filter');
      if (filter) {
        filter.addEventListener('input', () => {
          const q = filter.value.toLowerCase();
          const rows = document.querySelectorAll('#inst-table tbody tr');
          rows.forEach((tr) => { tr.style.display = tr.textContent.toLowerCase().includes(q) ? '' : 'none'; });
        });
      }
    },
  };
}

function secretOptions(type, selected) {
  return (state.cache.secrets || []).filter((s) => s.type === type)
    .map((s) => '<option value="' + esc(s.secretId) + '"' + (String(s.secretId) === String(selected) ? ' selected' : '') + '>' +
      esc(s.name) + ' (#' + esc(s.secretId) + ')</option>').join('');
}

async function viewInstance(id) {
  const [res, snaps, secrets, health, tags] = await Promise.all([
    api('/v1/compute/instances/' + encodeURIComponent(id)),
    api('/v1/compute/instances/' + encodeURIComponent(id) + '/snapshots?size=100'),
    api('/v1/secrets?size=100'),
    fetch('/_contalocal/health').then((r) => r.json()).catch(() => null),
    api('/v1/tags?size=100'),
  ]);
  // The noop runtime has no data plane, so it has no SSH connection to show
  // (and asking would only produce a 501 in the browser console).
  const conn = health && health.runtime === 'docker'
    ? await fetch('/_contalocal/instances/' + encodeURIComponent(id) + '/connection', { headers: { Authorization: 'Bearer ' + state.token } })
      .then((r) => (r.ok ? r.json() : null)).catch(() => null)
    : null;
  const i = one(res);
  if (!i) throw new Error('Instance not found');
  state.cache.secrets = many(secrets);
  if (!state.cache.images) state.cache.images = many(await api('/v1/compute/images?size=100')).filter((x) => x.standardImage);

  const publicV4 = i.ipConfig && i.ipConfig.v4 ? i.ipConfig.v4.ip : '—';
  const publicV6 = i.ipConfig && i.ipConfig.v6 ? i.ipConfig.v6.ip : '—';
  const actions = [
    ['start', 'Start'], ['stop', 'Stop'], ['shutdown', 'Shutdown'], ['restart', 'Restart'], ['rescue', 'Rescue'],
  ].map(([name, label]) => '<button class="btn" data-act="inst-action" data-id="' + esc(id) + '" data-name="' + name + '">' + label + '</button>').join('');

  // Tag assignments for this instance: one request per tag is acceptable for a lab.
  const tagRows = [];
  for (const t of many(tags)) {
    const assigns = await api('/v1/tags/' + encodeURIComponent(t.tagId) + '/assignments');
    for (const a of many(assigns)) {
      if (a.resourceType === 'instance' && String(a.resourceId) === String(id)) tagRows.push({ tag: t, assignment: a });
    }
  }

  return {
    title: i.name + (i.displayName ? ' · ' + i.displayName : ''),
    subtitle: 'Instance ' + i.instanceId + ' · ' + i.productName,
    actions: '<a class="btn" href="#/instances">Back</a><button class="btn" data-act="refresh">Refresh</button>',
    body:
      '<div class="grid cols-2">' +
      '<div class="card"><h2>Details</h2><dl class="kv">' +
      dt('Status') + '<dd>' + statusBadge(i.status) + '</dd>' +
      dt('Hostname') + '<dd class="mono">' + esc(i.name) + '</dd>' +
      dt('Plan') + '<dd>' + esc(i.productName) + ' · ' + esc(i.cpuCores) + ' vCPU · ' + esc(fmtBytes(i.ramMb)) + ' RAM · ' + esc(fmtBytes(i.diskMb)) + ' disk</dd>' +
      dt('Region') + '<dd>' + esc(i.regionName || i.region) + ' · ' + esc(i.dataCenter || '') + '</dd>' +
      dt('OS') + '<dd>' + esc(i.osType) + ' · image ' + esc(i.imageId) + '</dd>' +
      dt('Public IPv4') + '<dd class="mono">' + esc(publicV4) + '</dd>' +
      dt('Public IPv6') + '<dd class="mono">' + esc(publicV6) + '</dd>' +
      dt('MAC') + '<dd class="mono">' + esc(i.macAddress) + '</dd>' +
      dt('Default user') + '<dd>' + esc(i.defaultUser) + '</dd>' +
      dt('Created') + '<dd>' + esc(fmtDate(i.createdDate)) + '</dd>' +
      dt('Cancel date') + '<dd>' + esc(i.cancelDate ? fmtDate(i.cancelDate) : '—') + '</dd>' +
      (conn && conn.host ? dt('SSH') + '<dd class="mono">ssh ' + esc(conn.user || 'root') + '@' + esc(conn.host) + ' -p ' + esc(conn.port) + '</dd>' : '') +
      '</dl></div>' +
      '<div class="card"><h2>Lifecycle</h2><div class="toolbar">' + actions + '</div>' +
      '<div class="toolbar"><button class="btn" data-act="inst-resetpwd-open" data-id="' + esc(id) + '">Reset password</button>' +
      '<button class="btn" data-act="inst-reinstall-open" data-id="' + esc(id) + '">Reinstall</button></div>' +
      '<h2 style="margin-top:18px">Danger zone</h2><div class="toolbar" style="margin-bottom:0">' +
      '<button class="btn danger" data-act="inst-cancel" data-id="' + esc(id) + '">Cancel instance</button>' +
      '</div><p class="small muted">Cancel removes the instance immediately when no future date is set.</p></div>' +
      '</div>' +

      '<div class="card" style="margin-top:16px"><h2>Snapshots <span class="muted">(' + many(snaps).length + ')</span></h2>' +
      (many(snaps).length ? '<table><thead><tr><th>Name</th><th>Description</th><th>Created</th><th></th></tr></thead><tbody>' +
        many(snaps).map((s) => '<tr><td><strong>' + esc(s.name) + '</strong><div class="muted small mono">' + esc(s.snapshotId) + '</div></td>' +
          '<td>' + esc(s.description || '—') + '</td><td class="nowrap">' + esc(fmtDate(s.createdDate)) + '</td>' +
          '<td><div class="actions"><button class="btn small" data-act="snap-rollback" data-id="' + esc(id) + '" data-snap="' + esc(s.snapshotId) + '">Rollback</button>' +
          '<button class="btn small danger" data-act="snap-delete" data-id="' + esc(id) + '" data-snap="' + esc(s.snapshotId) + '">Delete</button></div></td></tr>').join('') +
        '</tbody></table>' : '<p class="muted small">No snapshots.</p>') +
      '<div class="toolbar" style="margin-top:12px;margin-bottom:0"><button class="btn" data-act="snap-create-open" data-id="' + esc(id) + '">Create snapshot</button></div></div>' +

      '<div class="card" style="margin-top:16px"><h2>Tags</h2>' +
      (tagRows.length ? '<table><thead><tr><th>Tag</th><th>Resource</th><th></th></tr></thead><tbody>' +
        tagRows.map(({ tag, assignment }) => '<tr><td>' + tagChip(tag) + '</td><td class="mono small">' + esc(assignment.resourceType) + ' / ' + esc(assignment.resourceId) + '</td>' +
          '<td><button class="btn small danger" data-act="tag-unassign" data-tag="' + esc(tag.tagId) + '" data-type="instance" data-id="' + esc(id) + '">Remove</button></td></tr>').join('') +
        '</tbody></table>' : '<p class="muted small">No tags.</p>') +
      '<div class="toolbar" style="margin-top:12px;margin-bottom:0"><select id="tag-pick" style="max-width:240px">' +
      '<option value="">Choose a tag…</option>' + many(tags).map((t) => '<option value="' + esc(t.tagId) + '">' + esc(t.name) + '</option>').join('') +
      '</select><button class="btn" data-act="tag-assign" data-type="instance" data-id="' + esc(id) + '">Assign tag</button></div></div>' +
      '',
  };
}

function dt(label) { return '<dt>' + esc(label) + '</dt>'; }

function tagChip(t) {
  const color = /^#[0-9a-f]{3,8}$/i.test(t.color || '') ? t.color : '#64748b';
  return '<span class="badge" style="border-color:' + esc(color) + '"><span style="display:inline-block;width:8px;height:8px;border-radius:50%;background:' + esc(color) + '"></span>' + esc(t.name) + '</span>';
}

/* ---------------- networks ---------------- */

async function viewNetworks() {
  const res = await api('/v1/private-networks?size=100');
  const list = many(res);
  return {
    title: 'Private networks',
    subtitle: list.length + ' network(s)',
    actions: '<button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="net-create-open">New network</button>',
    body: list.length
      ? '<div class="card"><table><thead><tr><th>Name</th><th>Region</th><th>CIDR</th><th>Members</th><th>Available IPs</th></tr></thead><tbody>' +
        list.map((n) => '<tr class="clickable" data-href="#/networks/' + esc(n.privateNetworkId) + '"><td><strong>' + esc(n.name) + '</strong><div class="muted small">' + esc(n.description || '') + '</div></td>' +
          '<td>' + esc(n.region) + '</td><td class="mono">' + esc(n.cidr) + '</td><td>' + (n.instances ? n.instances.length : 0) + '</td><td>' + esc(n.availableIps) + '</td></tr>').join('') +
        '</tbody></table></div>'
      : empty('No private networks yet.'),
    after: bindTableRows,
  };
}

async function viewNetwork(id) {
  const [res, inst] = await Promise.all([api('/v1/private-networks/' + encodeURIComponent(id)), api('/v1/compute/instances?size=100')]);
  const n = one(res);
  if (!n) throw new Error('Network not found');
  const members = new Set((n.instances || []).map((x) => String(x.instanceId)));
  const candidates = many(inst).filter((i) => !members.has(String(i.instanceId)));
  return {
    title: n.name,
    subtitle: 'Private network ' + n.privateNetworkId + ' · ' + n.cidr,
    actions: '<a class="btn" href="#/networks">Back</a><button class="btn" data-act="refresh">Refresh</button><button class="btn danger" data-act="net-delete" data-id="' + esc(id) + '">Delete</button>',
    body:
      '<div class="grid cols-2"><div class="card"><h2>Details</h2><dl class="kv">' +
      dt('Region') + '<dd>' + esc(n.regionName || n.region) + '</dd>' +
      dt('CIDR') + '<dd class="mono">' + esc(n.cidr) + '</dd>' +
      dt('Available IPs') + '<dd>' + esc(n.availableIps) + '</dd>' +
      dt('Description') + '<dd>' + esc(n.description || '—') + '</dd>' +
      '</dl></div>' +
      '<div class="card"><h2>Add a member</h2><div class="field"><label>Instance</label><select id="net-inst">' +
      (candidates.length ? candidates.map((i) => '<option value="' + esc(i.instanceId) + '">' + esc(i.name) + ' · ' + esc(i.displayName || '') + '</option>').join('') : '<option value="">No eligible instances</option>') +
      '</select></div><div class="form-actions"><button class="btn primary" data-act="net-assign" data-id="' + esc(id) + '"' + (candidates.length ? '' : ' disabled') + '>Attach</button></div></div></div>' +
      '<div class="card" style="margin-top:16px"><h2>Members</h2>' +
      (n.instances && n.instances.length ? '<table><thead><tr><th>Instance</th><th>Status</th><th>Private IP</th><th></th></tr></thead><tbody>' +
        n.instances.map((m) => '<tr><td><strong>' + esc(m.name) + '</strong><div class="muted small">' + esc(m.displayName || '') + '</div></td>' +
          '<td>' + statusBadge(m.status) + '</td>' +
          '<td class="mono">' + esc(m.privateIpConfig && m.privateIpConfig.v4 && m.privateIpConfig.v4[0] ? m.privateIpConfig.v4[0].ip : '—') + '</td>' +
          '<td><button class="btn small danger" data-act="net-unassign" data-id="' + esc(id) + '" data-iid="' + esc(m.instanceId) + '">Detach</button></td></tr>').join('') +
        '</tbody></table>' : '<p class="muted small">No members.</p>') + '</div>',
  };
}

/* ---------------- firewalls ---------------- */

async function viewFirewalls() {
  const res = await api('/v1/firewalls?size=100');
  const list = many(res);
  return {
    title: 'Firewalls',
    subtitle: list.length + ' firewall(s) · enforced in the guests',
    actions: '<button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="fw-create-open">New firewall</button>',
    body: list.length
      ? '<div class="card"><table><thead><tr><th>Name</th><th>Status</th><th>Instances</th><th>Rules</th><th>Updated</th></tr></thead><tbody>' +
        list.map((f) => '<tr class="clickable" data-href="#/firewalls/' + esc(f.firewallId) + '"><td><strong>' + esc(f.name) + '</strong><div class="muted small">' + esc(f.description || '') + '</div></td>' +
          '<td>' + statusBadge(f.status) + '</td><td>' + (f.instances ? f.instances.length : 0) + '</td>' +
          '<td>' + (f.rules && f.rules.inbound ? f.rules.inbound.length : 0) + '</td><td class="nowrap">' + esc(fmtDate(f.updatedDate)) + '</td></tr>').join('') +
        '</tbody></table></div>'
      : empty('No firewalls yet.'),
    after: bindTableRows,
  };
}

function ruleRow(input) {
  const r = input || {};
  const cidr = r.srcCidr ? r.srcCidr : { ipv4: [], ipv6: [] };
  return '<div class="rule-row">' +
    '<select class="r-proto">' + ['', 'tcp', 'udp', 'icmp'].map((p) => '<option value="' + p + '"' + (p === (r.protocol || '') ? ' selected' : '') + '>' + (p || 'any') + '</option>').join('') + '</select>' +
    '<select class="r-action">' + ['accept', 'drop'].map((v) => '<option' + (v === (r.action || 'accept') ? ' selected' : '') + '>' + v + '</option>').join('') + '</select>' +
    '<select class="r-status">' + ['active', 'inactive'].map((v) => '<option' + (v === (r.status || 'active') ? ' selected' : '') + '>' + v + '</option>').join('') + '</select>' +
    '<input class="r-ports" placeholder="22, 8000-8100" value="' + esc((r.destPorts || []).join(', ')) + '">' +
    '<input class="r-v4" placeholder="0.0.0.0/0" value="' + esc((cidr.ipv4 || []).join(', ')) + '">' +
    '<input class="r-v6" placeholder="::/0" value="' + esc((cidr.ipv6 || []).join(', ')) + '">' +
    '<input class="r-name" placeholder="label" value="' + esc(r.displayName || '') + '">' +
    '<button class="icon-btn" data-act="fw-del-rule" title="Remove">×</button>' +
    '</div>';
}

async function viewFirewall(id) {
  const [res, presets, inst] = await Promise.all([
    api('/v1/firewalls/' + encodeURIComponent(id)),
    api('/v1/firewalls/preset-rules'),
    api('/v1/compute/instances?size=100'),
  ]);
  const f = one(res);
  if (!f) throw new Error('Firewall not found');
  state.cache.presets = many(presets);
  const inbound = (f.rules && f.rules.inbound ? f.rules.inbound : []);
  const isDefault = (r) => r.displayName === 'Block all traffic' && !(r.destPorts || []).length;
  const editable = inbound.filter((r) => !isDefault(r));
  const members = new Set((f.instances || []).map((x) => String(x.instanceId)));
  const candidates = many(inst).filter((i) => !members.has(String(i.instanceId)));

  return {
    title: f.name,
    subtitle: 'Firewall ' + f.firewallId + ' · ' + f.status,
    actions: '<a class="btn" href="#/firewalls">Back</a><button class="btn" data-act="refresh">Refresh</button>' +
      '<button class="btn danger" data-act="fw-delete" data-id="' + esc(id) + '">Delete</button>',
    body:
      '<div class="card"><h2>Inbound rules</h2>' +
      '<div class="rule-row rule-head"><span>Protocol</span><span>Action</span><span>Status</span><span>Ports</span><span>Source IPv4</span><span>Source IPv6</span><span>Label</span><span></span></div>' +
      '<div id="fw-rules">' + editable.map(ruleRow).join('') + '</div>' +
      '<div class="toolbar" style="margin-top:12px"><button class="btn" data-act="fw-add-rule">Add rule</button><span class="spacer"></span>' +
      '<button class="btn primary" data-act="fw-save-rules" data-id="' + esc(id) + '">Save rules</button></div>' +
      '<p class="small muted">The API always keeps a terminal "Block all traffic" rule: anything not accepted above is dropped, for IPv4 and IPv6. Port ranges use <code>8000-8100</code>.</p>' +
      '<details style="margin-top:12px"><summary class="muted small">Add a preset</summary><div class="toolbar" style="margin-top:10px;margin-bottom:0">' +
      state.cache.presets.map((p) => '<button class="btn small" data-act="fw-preset" data-name="' + esc(p.name) + '">' + esc(p.name) + '</button>').join('') +
      '</div></details></div>' +

      '<div class="grid cols-2" style="margin-top:16px">' +
      '<div class="card"><h2>Assigned instances</h2>' +
      (f.instances && f.instances.length ? '<table><thead><tr><th>Instance</th><th>Status</th><th></th></tr></thead><tbody>' +
        f.instances.map((m) => '<tr><td><strong>' + esc(m.name) + '</strong><div class="muted small">' + esc(m.displayName || '') + '</div></td>' +
          '<td>' + statusBadge(m.status) + '</td>' +
          '<td><button class="btn small danger" data-act="fw-unassign" data-id="' + esc(id) + '" data-iid="' + esc(m.instanceId) + '">Detach</button></td></tr>').join('') +
        '</tbody></table>' : '<p class="muted small">No instances assigned.</p>') + '</div>' +
      '<div class="card"><h2>Attach an instance</h2><p class="small muted">An instance belongs to one firewall at a time.</p><div class="field"><label>Instance</label>' +
      '<select id="fw-inst">' + (candidates.length ? candidates.map((i) => '<option value="' + esc(i.instanceId) + '">' + esc(i.name) + ' · ' + esc(i.displayName || '') + '</option>').join('') : '<option value="">No eligible instances</option>') + '</select></div>' +
      '<div class="form-actions"><button class="btn primary" data-act="fw-assign" data-id="' + esc(id) + '"' + (candidates.length ? '' : ' disabled') + '>Attach</button></div></div>' +
      '</div>',
  };
}

function collectRules() {
  return [...document.querySelectorAll('#fw-rules .rule-row')].map((row) => {
    const val = (sel) => row.querySelector(sel).value.trim();
    const list = (v) => v.split(',').map((s) => s.trim()).filter(Boolean);
    const body = {
      protocol: val('.r-proto'),
      destPorts: list(val('.r-ports')),
      srcCidr: { ipv4: list(val('.r-v4')), ipv6: list(val('.r-v6')) },
      action: val('.r-action'),
      status: val('.r-status'),
      displayName: val('.r-name'),
    };
    return body;
  });
}

/* ---------------- dns ---------------- */

async function viewDNS() {
  const res = await api('/v1/dns/zones?size=100');
  const list = many(res);
  return {
    title: 'DNS',
    subtitle: list.length + ' zone(s) · plus automatic instance PTRs',
    actions: '<button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="zone-create-open">New zone</button>',
    body: list.length
      ? '<div class="card"><table><thead><tr><th>Zone</th><th></th></tr></thead><tbody>' +
        list.map((z) => '<tr class="clickable" data-href="#/dns/' + encodeURIComponent(z.zoneName) + '"><td class="mono"><strong>' + esc(z.zoneName) + '</strong></td>' +
          '<td class="small muted">manage records</td></tr>').join('') + '</tbody></table></div>'
      : empty('No DNS zones yet.'),
    after: bindTableRows,
  };
}

async function viewZone(zone) {
  const [res, zones] = await Promise.all([
    api('/v1/dns/zones/' + encodeURIComponent(zone) + '/records?size=100'),
    api('/v1/dns/zones?size=100'),
  ]);
  const z = many(zones).find((x) => x.zoneName === zone);
  const recs = many(res);
  return {
    title: zone,
    subtitle: recs.length + ' record(s)',
    actions: '<a class="btn" href="#/dns">Back</a><button class="btn" data-act="refresh">Refresh</button>' +
      '<button class="btn primary" data-act="rec-create-open" data-zone="' + esc(zone) + '">Add record</button>' +
      '<button class="btn danger" data-act="zone-delete" data-zone="' + esc(zone) + '">Delete zone</button>',
    body:
      '<div class="card"><table><thead><tr><th>Name</th><th>Type</th><th>TTL</th><th>Data</th><th></th></tr></thead><tbody>' +
      (recs.length ? recs.map((r) => '<tr><td class="mono">' + esc(r.name || '@') + '</td><td><span class="badge">' + esc(r.type) + '</span>' +
        (r.prio ? ' <span class="muted small">prio ' + esc(r.prio) + '</span>' : '') + '</td>' +
        '<td class="nowrap">' + esc(r.ttl) + '</td><td class="mono small">' + esc(r.data) + '</td>' +
        '<td><div class="actions"><button class="btn small" data-act="rec-edit-open" data-zone="' + esc(zone) + '" data-rec="' + esc(r.recordId) + '">Edit</button>' +
        '<button class="btn small danger" data-act="rec-delete" data-zone="' + esc(zone) + '" data-rec="' + esc(r.recordId) + '">Delete</button></div></td></tr>').join('')
        : '<tr><td colspan="5" class="muted">No records.</td></tr>') +
      '</tbody></table><p class="small muted" style="margin:12px 0 0">' +
      (z ? 'NS/SOA records are managed by the emulator.' : 'Zone not listed; records shown from the API.') + '</p></div>',
    after: () => {
      bindTableRows();
      state.cache.zoneRecords = recs;
    },
  };
}

function recordForm(record) {
  const r = record || { name: '', type: 'A', ttl: 3600, prio: 0, data: '' };
  const opts = ['A', 'AAAA', 'CAA', 'CNAME', 'MX', 'SRV', 'TXT'];
  return '<div class="form-grid">' +
    '<div class="field"><label>Name (relative, @ for apex)</label><input name="name" value="' + esc(r.name) + '"></div>' +
    '<div class="field"><label>Type</label><select name="type">' + opts.map((t) => '<option' + (t === r.type ? ' selected' : '') + '>' + t + '</option>').join('') + '</select></div>' +
    '<div class="field"><label>TTL</label><input name="ttl" type="number" min="0" value="' + esc(r.ttl || 3600) + '"></div>' +
    '<div class="field"><label>Data</label><input name="data" value="' + esc(r.data || '') + '" placeholder="203.0.113.10 / target / text"></div>' +
    '<div class="field"><label>Priority (MX)</label><input name="prio" type="number" min="0" value="' + esc(r.prio || 0) + '"></div>' +
    '<div class="field"><label>Weight (SRV)</label><input name="weight" type="number" min="0" value="' + esc(r.weight || 0) + '"></div>' +
    '<div class="field"><label>Port (SRV)</label><input name="port" type="number" min="0" value="' + esc(r.port || 0) + '"></div>' +
    '<div class="field"><label>Flag (CAA)</label><input name="flag" type="number" min="0" value="' + esc(r.flag || 0) + '"></div>' +
    '<div class="field"><label>Tag (CAA)</label><input name="tag" value="' + esc(r.tag || '') + '" placeholder="issue"></div>' +
    '</div>';
}

function recordBody(data) {
  const type = (data.type || '').toUpperCase();
  const body = { name: data.name || '', type, ttl: Number(data.ttl || 0), prio: Number(data.prio || 0), data: data.data || '' };
  if (type === 'SRV') { body.weight = Number(data.weight || 0); body.port = Number(data.port || 0); }
  if (type === 'CAA') { body.flag = Number(data.flag || 0); body.tag = data.tag || ''; }
  return body;
}

/* ---------------- object storage ---------------- */

async function viewStorage() {
  const res = await api('/v1/object-storages?size=100');
  const list = many(res);
  return {
    title: 'Object storage',
    subtitle: list.length + ' storage(s) · S3 data plane on s3gw',
    actions: '<a class="btn" href="#/buckets">Browse buckets</a><button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="storage-create-open">Order storage</button>',
    body: list.length
      ? '<div class="card"><table><thead><tr><th>Name</th><th>Region</th><th>Status</th><th>Space</th><th>S3 URL</th><th></th></tr></thead><tbody>' +
        list.map((s) => '<tr><td><strong>' + esc(s.displayName || s.objectStorageId) + '</strong><div class="muted small mono">' + esc(s.objectStorageId) + '</div></td>' +
          '<td>' + esc(s.region) + '</td><td>' + statusBadge(s.status) + '</td>' +
          '<td>' + esc(s.totalPurchasedSpaceTB) + ' TB<div class="muted small">' + esc(s.usedSpacePercentage ?? 0) + '% used</div></td>' +
          '<td class="mono small">' + esc(s.s3Url || '—') + '</td>' +
          '<td><div class="actions"><button class="btn small" data-act="storage-rename" data-id="' + esc(s.objectStorageId) + '" data-name="' + esc(s.displayName || '') + '">Rename</button>' +
          '<button class="btn small danger" data-act="storage-cancel" data-id="' + esc(s.objectStorageId) + '">Cancel</button></div></td></tr>').join('') +
        '</tbody></table><p class="small muted" style="margin:12px 0 0">Buckets and objects live in the S3 gateway, not in this metadata API. Browse them here or use <code>aws s3</code> / <code>rclone</code> against the S3 URL.</p></div>'
      : empty('No object storage ordered.'),
    after: bindTableRows,
  };
}

/* ---------------- buckets (S3 gateway browser) ---------------- */

const objectsUrl = (bucket, prefix, token) => {
  const q = new URLSearchParams({ prefix: prefix || '', 'max-keys': '200' });
  if (token) q.set('continuation-token', token);
  return '/_contalocal/s3/buckets/' + encodeURIComponent(bucket) + '/objects?' + q.toString();
};
const objectUrl = (bucket, key) =>
  '/_contalocal/s3/buckets/' + encodeURIComponent(bucket) + '/object?key=' + encodeURIComponent(key);
function gatewayHint(err) {
  return '<div class="card"><p><strong>The S3 gateway is not reachable.</strong></p>' +
    '<p class="muted">Buckets and objects live in s3gw. Start it with <code>make s3</code> or ' +
    '<code>docker compose --profile object-storage up</code>, and set <code>CONTA_LOCAL_S3_URL</code> if it listens elsewhere.</p>' +
    (err && err.message ? '<p class="small muted mono">' + esc(err.message) + '</p>' : '') + '</div>';
}

function bucketCrumbs(bucket, prefix) {
  const base = '#/buckets/' + encodeURIComponent(bucket);
  let acc = '';
  let out = '<a href="' + base + '">' + esc(bucket) + '</a>';
  for (const part of (prefix || '').split('/').filter(Boolean)) {
    acc += part + '/';
    out += ' / <a href="' + base + '?prefix=' + encodeURIComponent(acc) + '">' + esc(part) + '</a>';
  }
  return out;
}

function objectRows(bucket, page, prefix) {
  const cut = (prefix || '').length;
  const folders = (page.prefixes || []).map((p) =>
    '<tr class="clickable" data-href="#/buckets/' + encodeURIComponent(bucket) + '?prefix=' + encodeURIComponent(p) + '">' +
    '<td class="mono">▸ ' + esc(p.slice(cut)) + '</td><td colspan="3" class="muted small">folder</td></tr>').join('');
  const objects = (page.objects || []).map((o) =>
    '<tr><td class="mono">' + esc(o.key.slice(cut)) + (o.etag ? '<div class="muted small mono">' + esc(o.etag) + '</div>' : '') + '</td>' +
    '<td class="nowrap">' + esc(fmtSize(o.size)) + '</td><td class="nowrap">' + esc(fmtDate(o.lastModified)) + '</td>' +
    '<td><div class="actions"><a class="btn small" download href="' + esc(objectUrl(bucket, o.key)) + '">Download</a>' +
    '<button class="btn small danger" data-act="bucket-delete-object" data-bucket="' + esc(bucket) + '" data-key="' + esc(o.key) + '">Delete</button></div></td></tr>').join('');
  return folders + objects;
}

async function viewBuckets() {
  let res;
  try {
    res = await api('/_contalocal/s3/buckets');
  } catch (err) {
    return {
      title: 'Buckets',
      subtitle: 'S3 gateway',
      actions: '<a class="btn" href="#/storage">Object storage</a><button class="btn" data-act="refresh">Refresh</button>',
      body: gatewayHint(err),
    };
  }
  const list = res.buckets || [];
  return {
    title: 'Buckets',
    subtitle: list.length + ' bucket(s) in the S3 gateway',
    actions: '<a class="btn" href="#/storage">Object storage</a><button class="btn" data-act="refresh">Refresh</button>' +
      '<button class="btn primary" data-act="bucket-create-open">New bucket</button>',
    body: list.length
      ? '<div class="card"><table><thead><tr><th>Bucket</th><th>Created</th><th></th></tr></thead><tbody>' +
        list.map((b) => '<tr class="clickable" data-href="#/buckets/' + encodeURIComponent(b.name) + '">' +
          '<td class="mono"><strong>' + esc(b.name) + '</strong></td>' +
          '<td class="nowrap">' + esc(fmtDate(b.creationDate)) + '</td>' +
          '<td><div class="actions"><a class="btn small" href="#/buckets/' + encodeURIComponent(b.name) + '">Browse</a>' +
          '<button class="btn small danger" data-act="bucket-delete" data-name="' + esc(b.name) + '">Delete</button></div></td></tr>').join('') +
        '</tbody></table><p class="small muted" style="margin:12px 0 0">Upload and delete from a bucket, or use <code>aws s3</code> / <code>rclone</code> for larger objects.</p></div>'
      : empty('No buckets yet. Create one below or with aws s3 mb.'),
    after: bindTableRows,
  };
}

async function viewBucket(bucket, prefix) {
  let page;
  try {
    page = await api(objectsUrl(bucket, prefix, ''));
  } catch (err) {
    return {
      title: bucket,
      subtitle: 'S3 bucket',
      actions: '<a class="btn" href="#/buckets">Buckets</a><button class="btn" data-act="refresh">Refresh</button>',
      body: gatewayHint(err),
    };
  }
  const emptyPage = !(page.objects && page.objects.length) && !(page.prefixes && page.prefixes.length);
  return {
    title: bucket,
    subtitle: 'Bucket contents' + (prefix ? ' · ' + prefix : ''),
    actions: '<a class="btn" href="#/buckets">Buckets</a>' +
      '<button class="btn" data-act="bucket-upload-open" data-bucket="' + esc(bucket) + '" data-prefix="' + esc(prefix || '') + '">Upload</button>' +
      '<button class="btn" data-act="refresh">Refresh</button>',
    body: '<div class="card">' +
      '<div class="toolbar" style="margin-bottom:8px"><span class="small">' + bucketCrumbs(bucket, prefix) + '</span><span class="spacer"></span>' +
      '<form data-form="bucket-filter" class="toolbar" style="margin:0">' +
      '<input type="hidden" name="bucket" value="' + esc(bucket) + '">' +
      '<input name="prefix" value="' + esc(prefix || '') + '" placeholder="prefix, e.g. logs/">' +
      '<button class="btn small" type="submit">Go</button></form></div>' +
      (emptyPage
        ? empty('This prefix is empty.')
        : '<table><thead><tr><th>Key</th><th>Size</th><th>Last modified</th><th></th></tr></thead><tbody id="bucket-rows">' +
          objectRows(bucket, page, prefix) + '</tbody></table>') +
      '<div class="toolbar" style="margin-top:10px;margin-bottom:0">' +
      (page.nextToken ? '<button class="btn small" data-act="bucket-more" data-bucket="' + esc(bucket) + '" data-prefix="' + esc(prefix || '') + '" data-token="' + esc(page.nextToken) + '">Load more</button>' : '') +
      '<span class="small muted">Console uploads are limited to 64 MB; use aws s3 or rclone for larger objects.</span></div></div>',
    after: bindTableRows,
  };
}

onForm('bucket-filter', async (data) => {
  const bucket = data.bucket || '';
  const prefix = data.prefix || '';
  location.hash = '#/buckets/' + encodeURIComponent(bucket) + (prefix ? '?prefix=' + encodeURIComponent(prefix) : '');
});

onForm('bucket-create', async (data) => {
  const name = (data.name || '').trim();
  if (!name) throw new Error('Bucket name is required');
  await api('/_contalocal/s3/buckets/' + encodeURIComponent(name), { method: 'PUT' });
  toast('Bucket ' + name + ' created');
  location.hash = '#/buckets/' + encodeURIComponent(name);
});

onForm('bucket-upload', async (data, form) => {
  const file = form.querySelector('input[type=file]').files[0];
  if (!file) throw new Error('Choose a file to upload');
  const key = (data.prefix || '') + (data.key || file.name);
  const res = await fetch(objectUrl(data.bucket, key), {
    method: 'PUT',
    headers: { 'Content-Type': file.type || 'application/octet-stream' },
    body: file,
  });
  if (!res.ok) {
    let msg = res.status + ' ' + res.statusText;
    try {
      const body = await res.json();
      if (body && body.message) msg = body.message;
    } catch { /* not JSON */ }
    throw new Error(msg);
  }
  toast('Uploaded ' + key);
});

/* ---------------- tags / secrets / iam / audits / api ---------------- */

async function viewTags() {
  const res = await api('/v1/tags?size=100');
  const list = many(res);
  return {
    title: 'Tags',
    subtitle: list.length + ' tag(s)',
    actions: '<button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="tag-create-open">New tag</button>',
    body: list.length
      ? '<div class="grid cols-2">' + list.map((t) =>
        '<div class="card"><h2>' + tagChip(t) + '</h2><div class="muted small mono">tag #' + esc(t.tagId) + '</div>' +
        '<div id="tag-assign-' + esc(t.tagId) + '" class="small" style="margin-top:10px">loading assignments…</div>' +
        '<div class="toolbar" style="margin-top:12px;margin-bottom:0">' +
        '<button class="btn small" data-act="tag-assign-open" data-id="' + esc(t.tagId) + '">Assign</button>' +
        '<button class="btn small danger" data-act="tag-delete" data-id="' + esc(t.tagId) + '">Delete</button></div></div>').join('') + '</div>'
      : empty('No tags yet.'),
    after: async () => {
      for (const t of list) {
        const el = document.getElementById('tag-assign-' + t.tagId);
        if (!el) continue;
        try {
          const assigns = many(await api('/v1/tags/' + encodeURIComponent(t.tagId) + '/assignments'));
          el.innerHTML = assigns.length
            ? '<table><tbody>' + assigns.map((a) => '<tr><td class="mono">' + esc(a.resourceType) + ' / ' + esc(a.resourceId) + '</td>' +
              '<td><button class="btn small danger" data-act="tag-unassign" data-tag="' + esc(t.tagId) + '" data-type="' + esc(a.resourceType) + '" data-id="' + esc(a.resourceId) + '">Remove</button></td></tr>').join('') + '</tbody></table>'
            : '<span class="muted">No assignments.</span>';
        } catch (err) { el.textContent = err.message; }
      }
    },
  };
}

async function viewSecrets() {
  const res = await api('/v1/secrets?size=100');
  const list = many(res);
  return {
    title: 'Secrets',
    subtitle: list.length + ' secret(s) · referenced by instance create/reinstall/reset',
    actions: '<button class="btn" data-act="refresh">Refresh</button><button class="btn primary" data-act="secret-create-open">New secret</button>',
    body: list.length
      ? '<div class="card"><table><thead><tr><th>Name</th><th>Type</th><th>Id</th><th>Created</th><th></th></tr></thead><tbody>' +
        list.map((s) => '<tr><td><strong>' + esc(s.name) + '</strong></td><td>' + esc(s.type) + '</td><td class="mono">' + esc(s.secretId) + '</td>' +
          '<td class="nowrap">' + esc(fmtDate(s.createdDate || s.createdAt)) + '</td>' +
          '<td><button class="btn small danger" data-act="secret-delete" data-id="' + esc(s.secretId) + '">Delete</button></td></tr>').join('') +
        '</tbody></table><p class="small muted" style="margin:12px 0 0">Values are never shown here; create a secret to use it as a root password or SSH key.</p></div>'
      : empty('No secrets yet.'),
  };
}

function localeOptions(selected) {
  return ['en', 'en-US', 'de', 'de-DE', 'es', 'es-ES', 'pt', 'pt-BR']
    .map((l) => '<option' + (l === selected ? ' selected' : '') + '>' + l + '</option>').join('');
}

function userForm(u) {
  const edit = !!u;
  const roleIDs = ((u && u.roles) || []).map((r) => Number(r.roleId));
  const roles = state.cache.roles || [];
  return '<form data-form="user-save" data-id="' + (edit ? esc(u.userId) : '') + '">' +
    '<div class="form-grid">' +
    '<div class="field"><label>First name</label><input name="firstName" value="' + esc(u ? u.firstName : '') + '" required></div>' +
    '<div class="field"><label>Last name</label><input name="lastName" value="' + esc(u ? u.lastName : '') + '" required></div>' +
    '<div class="field span-2"><label>Email</label><input name="email" type="email" value="' + esc(u ? u.email : '') + '"' + (edit ? ' disabled' : ' required') + '></div>' +
    '<div class="field"><label>Locale</label><select name="locale">' + localeOptions(u ? u.locale : 'en') + '</select></div>' +
    '<div class="field"><label>Status</label><label class="check"><input type="checkbox" name="enabled"' +
    (!edit || u.enabled ? ' checked' : '') + (edit && u.owner ? ' disabled' : '') + '> Enabled</label></div>' +
    '<div class="field span-2"><label>Roles</label><div class="checks">' +
    (roles.map((r) => '<label class="check"><input type="checkbox" name="roles" value="' + esc(r.roleId) + '"' +
      (roleIDs.includes(Number(r.roleId)) ? ' checked' : '') + '> ' + esc(r.name) + '</label>').join('') ||
      '<span class="muted small">No roles defined</span>') +
    '</div></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button>' +
    '<button class="btn primary" type="submit">' + (edit ? 'Save' : 'Create') + '</button></div></form>';
}

function permissionRow(p) {
  const perm = p || { apiName: '', actions: ['READ'], resources: [] };
  const actions = ['CREATE', 'READ', 'UPDATE', 'DELETE'].map((a) =>
    '<label class="check"><input type="checkbox" name="action" value="' + a + '"' +
    ((perm.actions || []).includes(a) ? ' checked' : '') + '> ' + a + '</label>').join('');
  const catalogue = state.cache.apiPermissions || [];
  const options = catalogue.length
    ? catalogue.map((c) => '<option value="' + esc(c.apiName) + '"' +
        (c.apiName === perm.apiName ? ' selected' : '') + '>' + esc(c.apiName) + '</option>').join('')
    : '<option value="' + esc(perm.apiName || '') + '">' + esc(perm.apiName || '(catalogue unavailable)') + '</option>';
  const selected = (perm.resources || []).map((r) => Number(r.tagId ?? r));
  const tags = (state.cache.tags || []).map((t) =>
    '<option value="' + esc(t.tagId) + '"' + (selected.includes(Number(t.tagId)) ? ' selected' : '') + '>' + esc(t.name) + '</option>').join('');
  return '<div class="perm-row">' +
    '<div class="field"><label>API</label><select name="apiName">' + options + '</select></div>' +
    '<div class="field"><label>Actions</label><div class="checks">' + actions + '</div></div>' +
    '<div class="field"><label>Tags (used when "access all resources" is off)</label>' +
    '<select name="tags" multiple size="3">' + (tags || '<option disabled>no tags defined</option>') + '</select></div>' +
    '<div><button type="button" class="btn small danger" data-act="role-perm-remove">Remove</button></div></div>';
}

function roleModal(role) {
  const rows = role && role.permissions && role.permissions.length
    ? role.permissions.map(permissionRow).join('')
    : permissionRow(null);
  modal(role ? 'Edit role' : 'New role',
    '<form data-form="role-save" data-id="' + (role ? esc(role.roleId) : '') + '">' +
    '<div class="form-grid">' +
    '<div class="field"><label>Name</label><input name="name" value="' + esc(role ? role.name : '') + '" required></div>' +
    '<div class="field"><label>Options</label>' +
    '<label class="check"><input type="checkbox" name="admin"' + (role && role.admin ? ' checked' : '') + '> Admin (full access)</label>' +
    '<label class="check"><input type="checkbox" name="accessAllResources"' +
    (!role || role.accessAllResources ? ' checked' : '') + '> Access all resources</label></div>' +
    '</div><h3>Permissions</h3><div id="role-perms">' + rows + '</div>' +
    '<button type="button" class="btn small" data-act="role-perm-add">Add permission</button>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button>' +
    '<button class="btn primary" type="submit">Save</button></div></form>', { wide: true });
}

async function viewIAM() {
  const [usersRes, rolesRes, tagsRes, page1, page2] = await Promise.all([
    api('/v1/users?size=100'),
    api('/v1/roles?size=100'),
    // Tags and the permission catalogue are optional for the editor.
    api('/v1/tags?size=100').catch(() => ({ data: [] })),
    api('/v1/roles/api-permissions?size=100&page=1').catch(() => ({ data: [] })),
    api('/v1/roles/api-permissions?size=100&page=2').catch(() => ({ data: [] })),
  ]);
  const users = many(usersRes), roles = many(rolesRes);
  state.cache.users = users;
  state.cache.roles = roles;
  state.cache.tags = many(tagsRes);
  state.cache.apiPermissions = many(page1).concat(many(page2));

  const usersBody = users.length
    ? '<table><thead><tr><th>Email</th><th>Name</th><th>Enabled</th><th>Roles</th><th></th></tr></thead><tbody>' +
      users.map((u) => '<tr><td class="mono">' + esc(u.email) + '</td>' +
        '<td>' + esc((u.firstName || '') + ' ' + (u.lastName || '')) + '</td>' +
        '<td>' + (u.enabled ? 'yes' : 'no') + '</td>' +
        '<td>' + (u.roles || []).map((r) => '<span class="badge">' + esc(r.name || ('#' + r.roleId)) + '</span>').join(' ') +
          (u.owner ? ' <span class="badge">owner</span>' : '') + '</td>' +
        '<td><div class="actions"><button class="btn small" data-act="user-edit" data-id="' + esc(u.userId) + '">Edit</button>' +
        (u.owner ? '' : '<button class="btn small danger" data-act="user-delete" data-id="' + esc(u.userId) + '">Delete</button>') +
        '</div></td></tr>').join('') + '</tbody></table>'
    : '<p class="muted small">No users yet.</p>';

  const rolesBody = roles.length
    ? '<table><thead><tr><th>Name</th><th>Type</th><th>Admin</th><th>All resources</th><th>Permissions</th><th></th></tr></thead><tbody>' +
      roles.map((r) => '<tr><td><strong>' + esc(r.name) + '</strong></td><td>' + esc(r.type) + '</td>' +
        '<td>' + (r.admin ? 'yes' : 'no') + '</td><td>' + (r.accessAllResources ? 'yes' : 'no') + '</td>' +
        '<td>' + ((r.permissions || []).length ? (r.permissions || []).length + ' rule(s)' : '—') + '</td>' +
        '<td><div class="actions">' + (r.type === 'default'
          ? '<span class="muted small">locked</span>'
          : '<button class="btn small" data-act="role-edit" data-id="' + esc(r.roleId) + '">Edit</button>' +
            '<button class="btn small danger" data-act="role-delete" data-id="' + esc(r.roleId) + '">Delete</button>') +
        '</div></td></tr>').join('') + '</tbody></table>'
    : '<p class="muted small">No roles yet.</p>';

  return {
    title: 'Users & roles',
    subtitle: users.length + ' user(s) · ' + roles.length + ' role(s)',
    actions: '<button class="btn" data-act="refresh">Refresh</button>' +
      '<button class="btn" data-act="user-create-open">New user</button>' +
      '<button class="btn primary" data-act="role-create-open">New role</button>',
    body: '<div class="card"><h2>Users</h2>' + usersBody + '</div>' +
      '<div class="card" style="margin-top:16px"><h2>Roles</h2>' + rolesBody +
      '<p class="small muted" style="margin:12px 0 0">Role permissions are enforced when <code>CONTA_LOCAL_STRICT_AUTH=true</code>. ' +
      'Tag selections narrow concrete-resource operations; list and create endpoints are not filtered.</p></div>',
  };
}

onForm('user-save', async (data, form) => {
  const id = form.dataset.id;
  const roles = [...form.querySelectorAll('input[name=roles]:checked')].map((i) => Number(i.value));
  const body = {
    firstName: data.firstName,
    lastName: data.lastName,
    enabled: form.querySelector('input[name=enabled]').checked,
    totp: false,
    locale: data.locale,
    roles,
  };
  if (id) {
    await api('/v1/users/' + encodeURIComponent(id), { method: 'PATCH', body });
    toast('User updated');
  } else {
    await api('/v1/users', { method: 'POST', body: { ...body, email: data.email } });
    toast('User created');
  }
});

onForm('role-save', async (data, form) => {
  const id = form.dataset.id;
  const all = form.querySelector('input[name=accessAllResources]').checked;
  const permissions = [...form.querySelectorAll('.perm-row')].map((row) => ({
    apiName: row.querySelector('select[name=apiName]').value,
    actions: [...row.querySelectorAll('input[name=action]:checked')].map((i) => i.value),
    resources: all ? [] : [...row.querySelector('select[name=tags]').selectedOptions].map((o) => Number(o.value)),
  })).filter((p) => p.apiName && p.actions.length);
  const body = {
    name: data.name,
    admin: form.querySelector('input[name=admin]').checked,
    accessAllResources: all,
    permissions,
  };
  if (id) {
    await api('/v1/roles/' + encodeURIComponent(id), { method: 'PUT', body });
    toast('Role updated');
  } else {
    await api('/v1/roles', { method: 'POST', body });
    toast('Role created');
  }
});

async function viewAudits() {
  const kind = state.cache.auditKind || 'instances';
  const res = await api('/v1/' + kindPath(kind) + '/audits?size=100');
  const list = many(res);
  return {
    title: 'Audit log',
    subtitle: list.length + ' entries',
    actions: '<button class="btn" data-act="refresh">Refresh</button>',
    body:
      '<div class="toolbar"><select id="audit-kind" style="max-width:260px">' +
      AUDIT_KINDS.map(([k, label]) => '<option value="' + k + '"' + (k === kind ? ' selected' : '') + '>' + esc(label) + '</option>').join('') +
      '</select></div>' +
      '<div class="card">' + (list.length
        ? '<table><thead><tr><th>When</th><th>Action</th><th>Object</th><th>By</th><th>Changes</th></tr></thead><tbody>' +
          list.map((a) => '<tr><td class="nowrap">' + esc(fmtDate(a.timestamp)) + '</td><td><span class="badge">' + esc(a.action) + '</span></td>' +
            '<td class="mono small">' + esc(objectOf(a)) + '</td><td class="mono small">' + esc(a.username || a.changedBy) + '</td>' +
            '<td><details><summary class="small muted">view</summary><pre class="json">' +
              esc(JSON.stringify({ prev: a.changes && a.changes.prev, new: a.changes && a.changes.new }, null, 2)) +
              '</pre></details></td></tr>').join('') +
          '</tbody></table>'
        : '<p class="muted small">No audit entries for this service yet.</p>') + '</div>',
    after: () => {
      const sel = $('#audit-kind');
      if (sel) sel.addEventListener('change', () => { state.cache.auditKind = sel.value; render(); });
    },
  };
}

function kindPath(kind) {
  switch (kind) {
    case 'assignments': return 'tags/assignments';
    case 'private-networks': return 'private-networks';
    case 'users': return 'users';
    case 'roles': return 'roles';
    case 'firewalls': return 'firewalls';
    case 'instances': return 'compute/instances';
    case 'instance-actions': return 'compute/instances/actions';
    case 'images': return 'compute/images';
    case 'snapshots': return 'compute/snapshots';
    case 'dns-zones': return 'dns/zones';
    case 'dns-records': return 'dns/records';
    case 'object-storages': return 'object-storages';
    default: return kind;
  }
}

function objectOf(a) {
  for (const key of ['instanceId', 'tagId', 'secretId', 'privateNetworkId', 'firewallId', 'roleId', 'userId', 'vipId', 'imageId', 'snapshotId', 'zoneName', 'recordId', 'objectStorageId']) {
    if (a[key] !== undefined && a[key] !== null && a[key] !== '') return key + '=' + a[key];
  }
  return '—';
}

async function viewAPI() {
  const [coverage, health] = await Promise.all([api('/_contalocal/coverage'), fetch('/_contalocal/health').then((r) => r.json())]);
  const ops = (coverage && coverage.implemented) || [];
  return {
    title: 'API coverage',
    subtitle: ops.length + ' implemented operation(s)',
    actions: '<button class="btn" data-act="refresh">Refresh</button>',
    body:
      '<div class="toolbar"><input type="search" id="api-filter" placeholder="Filter method or path…"></div>' +
      '<div class="card"><table><thead><tr><th>Method</th><th>Path</th><th>Service</th></tr></thead><tbody id="api-rows">' +
      ops.map((o) => '<tr><td><span class="badge">' + esc(o.method) + '</span></td><td class="mono small">' + esc(o.pattern) + '</td><td class="small muted">' + esc(o.service) + '</td></tr>').join('') +
      '</tbody></table><p class="small muted" style="margin:12px 0 0">Health: ' + esc(health && health.status ? health.status : 'unknown') + '</p></div>',
    after: () => {
      const f = $('#api-filter');
      if (f) f.addEventListener('input', () => {
        const q = f.value.toLowerCase();
        document.querySelectorAll('#api-rows tr').forEach((tr) => { tr.style.display = tr.textContent.toLowerCase().includes(q) ? '' : 'none'; });
      });
    },
  };
}

/* ---------------- modal forms ---------------- */

function instanceFormImageOptions(selected) {
  return (state.cache.images || []).map((i) => '<option value="' + esc(i.imageId) + '"' + (i.imageId === selected ? ' selected' : '') + '>' +
    esc(i.name) + ' · ' + esc(i.osType) + ' · ' + esc(i.sizeMb) + ' MB</option>').join('');
}

function productOptions() {
  return PRODUCTS.map(([id, name], idx) => '<option value="' + id + '"' + (idx === 0 ? ' selected' : '') + '>' + esc(name) + ' (' + id + ')</option>').join('');
}

function regionOptions() {
  return REGIONS.map((r, idx) => '<option' + (idx === 0 ? ' selected' : '') + '>' + esc(r) + '</option>').join('');
}

onForm('create-instance', async (data) => {
  const body = {
    displayName: data.displayName || '',
    imageId: data.imageId,
    productId: data.productId,
    region: data.region,
    period: Number(data.period || 1),
    defaultUser: data.defaultUser || 'root',
    userData: data.userData || '',
  };
  if (data.rootPassword) body.rootPassword = Number(data.rootPassword);
  await api('/v1/compute/instances', { method: 'POST', body });
  toast('Instance creation started');
});

onForm('reinstall', async (data, form) => {
  const id = form.dataset.id;
  const body = { imageId: data.imageId, defaultUser: data.defaultUser || 'root', userData: data.userData || '' };
  if (data.rootPassword) body.rootPassword = Number(data.rootPassword);
  if (data.guestRuntime) body.guestRuntime = data.guestRuntime;
  await api('/v1/compute/instances/' + encodeURIComponent(id), { method: 'PUT', body });
  toast('Reinstall started');
});

onForm('reset-password', async (data, form) => {
  const id = form.dataset.id;
  if (!data.rootPassword) throw new Error('Choose a password secret');
  await api('/v1/compute/instances/' + encodeURIComponent(id) + '/actions/resetPassword', {
    method: 'POST', body: { rootPassword: Number(data.rootPassword) },
  });
  toast('Password reset requested');
});

onForm('create-snapshot', async (data, form) => {
  const id = form.dataset.id;
  await api('/v1/compute/instances/' + encodeURIComponent(id) + '/snapshots', {
    method: 'POST', body: { name: data.name, description: data.description || '' },
  });
  toast('Snapshot created');
});

onForm('create-network', async (data) => {
  await api('/v1/private-networks', { method: 'POST', body: { name: data.name, description: data.description || '', region: data.region } });
  toast('Private network created');
});

onForm('create-firewall', async (data) => {
  await api('/v1/firewalls', { method: 'POST', body: { name: data.name, status: 'active', description: data.description || '' } });
  toast('Firewall created');
});

onForm('create-zone', async (data) => {
  await api('/v1/dns/zones', { method: 'POST', body: { zoneName: data.zoneName } });
  toast('Zone created');
});

onForm('create-record', async (data, form) => {
  const zone = form.dataset.zone;
  await api('/v1/dns/zones/' + encodeURIComponent(zone) + '/records', { method: 'POST', body: recordBody(data) });
  toast('Record created');
});

onForm('edit-record', async (data, form) => {
  const zone = form.dataset.zone, rec = form.dataset.rec;
  await api('/v1/dns/zones/' + encodeURIComponent(zone) + '/records/' + encodeURIComponent(rec), { method: 'PATCH', body: recordBody(data) });
  toast('Record updated');
});

onForm('create-storage', async (data) => {
  await api('/v1/object-storages', {
    method: 'POST',
    body: { region: data.region, totalPurchasedSpaceTB: Number(data.size), displayName: data.displayName || '' },
  });
  toast('Object storage ordered');
});

onForm('rename-storage', async (data, form) => {
  const id = form.dataset.id;
  await api('/v1/object-storages/' + encodeURIComponent(id), { method: 'PATCH', body: { displayName: data.displayName } });
  toast('Storage renamed');
});

onForm('create-tag', async (data) => {
  await api('/v1/tags', { method: 'POST', body: { name: data.name, color: data.color || '#4f7cff' } });
  toast('Tag created');
});

onForm('assign-tag', async (data, form) => {
  const tagId = form.dataset.tag;
  await api('/v1/tags/' + encodeURIComponent(tagId) + '/assignments/' + encodeURIComponent(data.resourceType) + '/' + encodeURIComponent(data.resourceId), { method: 'POST' });
  toast('Tag assigned');
});

onForm('create-secret', async (data) => {
  await api('/v1/secrets', { method: 'POST', body: { name: data.name, type: data.type, value: data.value } });
  toast('Secret created');
});

/* ---------------- action handlers ---------------- */

const actions = {
  logout: () => logout(),
  refresh: () => render(),
  'close-modal': () => closeModal(),

  'inst-create-open': () => modal('New instance',
    '<form data-form="create-instance"><div class="form-grid">' +
    '<div class="field"><label>Display name</label><input name="displayName" placeholder="web-1"></div>' +
    '<div class="field"><label>Plan</label><select name="productId">' + productOptions() + '</select></div>' +
    '<div class="field"><label>Region</label><select name="region">' + regionOptions() + '</select></div>' +
    '<div class="field"><label>Period (months)</label><select name="period"><option>1</option><option>3</option><option>6</option><option>12</option></select></div>' +
    '<div class="field span-2"><label>Image</label><select name="imageId">' + instanceFormImageOptions() + '</select></div>' +
    '<div class="field"><label>Default user</label><select name="defaultUser"><option>root</option><option>admin</option><option>administrator</option></select></div>' +
    '<div class="field"><label>Root password secret</label><select name="rootPassword"><option value="">(none)</option>' + secretOptions('password') + '</select></div>' +
    '<div class="field span-2"><label>userData (cloud-init, optional)</label><textarea name="userData" placeholder="#cloud-config&#10;runcmd:&#10;  - echo hello > /tmp/hello"></textarea></div>' +
    '</div><div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>'),

  'inst-action': async (el) => {
    await api('/v1/compute/instances/' + encodeURIComponent(el.dataset.id) + '/actions/' + encodeURIComponent(el.dataset.name), { method: 'POST', body: {} });
    toast(el.dataset.name + ' requested');
    render();
  },
  'inst-cancel': async (el) => {
    if (!confirm('Cancel instance ' + el.dataset.id + '? It is removed immediately.')) return;
    await api('/v1/compute/instances/' + encodeURIComponent(el.dataset.id) + '/cancel', { method: 'POST', body: {} });
    toast('Instance cancelled');
    location.hash = '#/instances';
    render();
  },
  'inst-reinstall-open': async (el) => {
    const id = el.dataset.id;
    modal('Reinstall instance',
      '<p>Reinstalling replaces the guest filesystem. The password secret is optional.</p><form data-form="reinstall" data-id="' + esc(id) + '">' +
      '<div class="form-grid"><div class="field span-2"><label>Image</label><select name="imageId">' + instanceFormImageOptions() + '</select></div>' +
      '<div class="field"><label>Default user</label><select name="defaultUser"><option>root</option><option>admin</option><option>administrator</option></select></div>' +
      '<div class="field"><label>Root password secret</label><select name="rootPassword"><option value="">(keep current)</option>' + secretOptions('password') + '</select></div>' +
      '<div class="field"><label>Guest runtime</label><select name="guestRuntime"><option value="">(server default)</option><option value="container">container</option><option value="systemd">systemd</option></select></div>' +
      '<div class="field span-2"><label>userData</label><textarea name="userData"></textarea></div></div>' +
      '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Reinstall</button></div></form>', { wide: true });
  },
  'inst-resetpwd-open': (el) => {
    if (!(state.cache.secrets || []).some((s) => s.type === 'password')) {
      toast('Create a password secret first (Secrets page)', 'error');
      return;
    }
    modal('Reset root password',
      '<form data-form="reset-password" data-id="' + esc(el.dataset.id) + '"><div class="field"><label>Password secret</label>' +
      '<select name="rootPassword">' + secretOptions('password') + '</select></div>' +
      '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Reset</button></div></form>');
  },

  'snap-create-open': (el) => modal('Create snapshot',
    '<form data-form="create-snapshot" data-id="' + esc(el.dataset.id) + '"><div class="form-grid">' +
    '<div class="field"><label>Name (max 30)</label><input name="name" maxlength="30" required></div>' +
    '<div class="field span-2"><label>Description</label><input name="description"></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>'),
  'snap-delete': async (el) => {
    if (!confirm('Delete snapshot?')) return;
    await api('/v1/compute/instances/' + encodeURIComponent(el.dataset.id) + '/snapshots/' + encodeURIComponent(el.dataset.snap), { method: 'DELETE' });
    toast('Snapshot deleted'); render();
  },
  'snap-rollback': async (el) => {
    if (!confirm('Rollback to snapshot? The guest is recreated from it.')) return;
    await api('/v1/compute/instances/' + encodeURIComponent(el.dataset.id) + '/snapshots/' + encodeURIComponent(el.dataset.snap) + '/rollback', { method: 'POST', body: {} });
    toast('Rollback started'); render();
  },

  'net-create-open': () => modal('New private network',
    '<form data-form="create-network"><div class="form-grid">' +
    '<div class="field"><label>Name</label><input name="name" required></div>' +
    '<div class="field"><label>Region</label><select name="region">' + regionOptions() + '</select></div>' +
    '<div class="field span-2"><label>Description</label><input name="description"></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>'),
  'net-delete': async (el) => {
    if (!confirm('Delete this private network?')) return;
    await api('/v1/private-networks/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('Network deleted'); location.hash = '#/networks'; render();
  },
  'net-assign': async (el) => {
    const sel = $('#net-inst');
    if (!sel || !sel.value) return;
    await api('/v1/private-networks/' + encodeURIComponent(el.dataset.id) + '/instances/' + encodeURIComponent(sel.value), { method: 'POST' });
    toast('Instance attached'); render();
  },
  'net-unassign': async (el) => {
    await api('/v1/private-networks/' + encodeURIComponent(el.dataset.id) + '/instances/' + encodeURIComponent(el.dataset.iid), { method: 'DELETE' });
    toast('Instance detached'); render();
  },

  'fw-create-open': () => modal('New firewall',
    '<form data-form="create-firewall"><div class="form-grid">' +
    '<div class="field"><label>Name</label><input name="name" required></div>' +
    '<div class="field span-2"><label>Description</label><input name="description"></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>'),
  'fw-delete': async (el) => {
    if (!confirm('Delete this firewall? Rules are removed from its guests.')) return;
    await api('/v1/firewalls/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('Firewall deleted'); location.hash = '#/firewalls'; render();
  },
  'fw-add-rule': () => {
    const box = $('#fw-rules');
    if (box) box.insertAdjacentHTML('beforeend', ruleRow({
      action: 'accept', status: 'active', srcCidr: { ipv4: ['0.0.0.0/0'], ipv6: ['::/0'] },
    }));
  },
  'fw-del-rule': (el) => {
    const row = el.closest('.rule-row');
    if (row) row.remove();
  },
  'fw-preset': (el) => {
    const preset = (state.cache.presets || []).find((p) => p.name === el.dataset.name);
    if (!preset || !preset.macro || !preset.macro.inbound) return;
    const rule = Object.assign({}, preset.macro.inbound[0]);
    const src = rule.srcCidr || {};
    if (!(src.ipv4 || []).length && !(src.ipv6 || []).length) {
      rule.srcCidr = { ipv4: ['0.0.0.0/0'], ipv6: ['::/0'] };
    }
    const box = $('#fw-rules');
    if (box) box.insertAdjacentHTML('beforeend', ruleRow(rule));
  },
  'fw-save-rules': async (el) => {
    const inbound = collectRules();
    await api('/v1/firewalls/' + encodeURIComponent(el.dataset.id), { method: 'PUT', body: { rules: { inbound } } });
    toast('Firewall rules saved and applied to guests'); render();
  },
  'fw-assign': async (el) => {
    const sel = $('#fw-inst');
    if (!sel || !sel.value) return;
    await api('/v1/firewalls/' + encodeURIComponent(el.dataset.id) + '/instances/' + encodeURIComponent(sel.value), { method: 'POST' });
    toast('Instance attached'); render();
  },
  'fw-unassign': async (el) => {
    await api('/v1/firewalls/' + encodeURIComponent(el.dataset.id) + '/instances/' + encodeURIComponent(el.dataset.iid), { method: 'DELETE' });
    toast('Instance detached'); render();
  },

  'zone-create-open': () => modal('New DNS zone',
    '<form data-form="create-zone"><div class="field"><label>Zone name</label><input name="zoneName" placeholder="example.com" required></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>'),
  'zone-delete': async (el) => {
    if (!confirm('Delete zone ' + el.dataset.zone + ' and all its records?')) return;
    await api('/v1/dns/zones/' + encodeURIComponent(el.dataset.zone), { method: 'DELETE' });
    toast('Zone deleted'); location.hash = '#/dns'; render();
  },
  'rec-create-open': (el) => modal('Add DNS record',
    '<form data-form="create-record" data-zone="' + esc(el.dataset.zone) + '">' + recordForm(null) +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Add</button></div></form>', { wide: true }),
  'rec-edit-open': (el) => {
    const rec = (state.cache.zoneRecords || []).find((r) => String(r.recordId) === String(el.dataset.rec));
    if (!rec) return;
    modal('Edit DNS record',
      '<form data-form="edit-record" data-zone="' + esc(el.dataset.zone) + '" data-rec="' + esc(rec.recordId) + '">' + recordForm(rec) +
      '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Save</button></div></form>', { wide: true });
  },
  'rec-delete': async (el) => {
    if (!confirm('Delete this record?')) return;
    await api('/v1/dns/zones/' + encodeURIComponent(el.dataset.zone) + '/records/' + encodeURIComponent(el.dataset.rec), { method: 'DELETE' });
    toast('Record deleted'); render();
  },

  'storage-create-open': () => modal('Order object storage',
    '<form data-form="create-storage"><div class="form-grid">' +
    '<div class="field"><label>Region</label><select name="region"><option>EU</option><option>US-central</option><option>SIN</option></select></div>' +
    '<div class="field"><label>Space (TB)</label><input name="size" type="number" min="1" max="100" value="1"></div>' +
    '<div class="field span-2"><label>Display name</label><input name="displayName" placeholder="backups"></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Order</button></div></form>'),
  'storage-rename': (el) => modal('Rename storage',
    '<form data-form="rename-storage" data-id="' + esc(el.dataset.id) + '"><div class="field"><label>Display name</label>' +
    '<input name="displayName" value="' + esc(el.dataset.name) + '" required></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Save</button></div></form>'),
  'storage-cancel': async (el) => {
    if (!confirm('Cancel this object storage? The metadata is marked cancelled; data stays in s3gw.')) return;
    await api('/v1/object-storages/' + encodeURIComponent(el.dataset.id) + '/cancel', { method: 'PATCH', body: { cancelDate: null } });
    toast('Object storage cancelled'); render();
  },
  'bucket-more': async (el) => {
    const res = await api(objectsUrl(el.dataset.bucket, el.dataset.prefix, el.dataset.token));
    const rows = document.getElementById('bucket-rows');
    if (rows) rows.insertAdjacentHTML('beforeend', objectRows(el.dataset.bucket, res, el.dataset.prefix));
    if (res.nextToken) el.dataset.token = res.nextToken;
    else el.remove();
  },
  'bucket-create-open': () => modal('New bucket',
    '<form data-form="bucket-create"><div class="field"><label>Name</label>' +
    '<input name="name" required placeholder="backups"></div>' +
    '<p class="small muted">Lowercase letters, numbers, dots and hyphens; 3-63 characters.</p>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button>' +
    '<button class="btn primary" type="submit">Create</button></div></form>'),
  'bucket-delete': async (el) => {
    const name = el.dataset.name;
    if (!confirm('Delete bucket ' + name + '? It must be empty.')) return;
    await api('/_contalocal/s3/buckets/' + encodeURIComponent(name), { method: 'DELETE' });
    toast('Bucket deleted');
    location.hash = '#/buckets';
    render();
  },
  'bucket-upload-open': (el) => modal('Upload object',
    '<form data-form="bucket-upload">' +
    '<input type="hidden" name="bucket" value="' + esc(el.dataset.bucket) + '">' +
    '<input type="hidden" name="prefix" value="' + esc(el.dataset.prefix || '') + '">' +
    '<div class="field"><label>File</label><input type="file" name="file" required></div>' +
    '<div class="field"><label>Key (optional, defaults to the file name)</label>' +
    '<input name="key" placeholder="path/to/object"></div>' +
    '<p class="small muted">Uploads through the console are limited to 64 MB. Use <code>aws s3</code> or <code>rclone</code> for larger objects.</p>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button>' +
    '<button class="btn primary" type="submit">Upload</button></div></form>'),
  'bucket-delete-object': async (el) => {
    const key = el.dataset.key;
    if (!confirm('Delete object ' + key + '?')) return;
    await api(objectUrl(el.dataset.bucket, key), { method: 'DELETE' });
    toast('Object deleted');
    render();
  },

  'user-create-open': () => modal('New user', userForm(null), { wide: true }),
  'user-edit': (el) => {
    const user = (state.cache.users || []).find((u) => String(u.userId) === String(el.dataset.id));
    if (user) modal('Edit user', userForm(user), { wide: true });
  },
  'user-delete': async (el) => {
    if (!confirm('Delete this user?')) return;
    await api('/v1/users/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('User deleted');
    render();
  },
  'role-create-open': () => roleModal(null),
  'role-edit': (el) => {
    const role = (state.cache.roles || []).find((r) => String(r.roleId) === String(el.dataset.id));
    if (role) roleModal(role);
  },
  'role-delete': async (el) => {
    if (!confirm('Delete this role?')) return;
    await api('/v1/roles/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('Role deleted');
    render();
  },
  'role-perm-add': () => {
    const host = document.getElementById('role-perms');
    if (host) host.insertAdjacentHTML('beforeend', permissionRow(null));
  },
  'role-perm-remove': (el) => {
    const row = el.closest('.perm-row');
    if (row) row.remove();
  },

  'tag-create-open': () => modal('New tag',
    '<form data-form="create-tag"><div class="form-grid">' +
    '<div class="field"><label>Name</label><input name="name" required></div>' +
    '<div class="field"><label>Color</label><input name="color" type="color" value="#4f7cff"></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>'),
  'tag-delete': async (el) => {
    if (!confirm('Delete this tag and its assignments?')) return;
    await api('/v1/tags/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('Tag deleted'); render();
  },
  'tag-assign-open': (el) => modal('Assign tag',
    '<form data-form="assign-tag" data-tag="' + esc(el.dataset.id) + '"><div class="form-grid">' +
    '<div class="field"><label>Resource type</label><select name="resourceType">' + RESOURCE_TYPES.map((t) => '<option>' + t + '</option>').join('') + '</select></div>' +
    '<div class="field"><label>Resource id</label><input name="resourceId" placeholder="100000001" required></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Assign</button></div></form>'),
  'tag-assign': async (el) => {
    const pick = $('#tag-pick');
    if (!pick || !pick.value) { toast('Choose a tag first', 'error'); return; }
    await api('/v1/tags/' + encodeURIComponent(pick.value) + '/assignments/' + encodeURIComponent(el.dataset.type) + '/' + encodeURIComponent(el.dataset.id), { method: 'POST' });
    toast('Tag assigned'); render();
  },
  'tag-unassign': async (el) => {
    await api('/v1/tags/' + encodeURIComponent(el.dataset.tag) + '/assignments/' + encodeURIComponent(el.dataset.type) + '/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('Tag assignment removed'); render();
  },

  'secret-create-open': () => modal('New secret',
    '<form data-form="create-secret"><div class="form-grid">' +
    '<div class="field"><label>Name</label><input name="name" required></div>' +
    '<div class="field"><label>Type</label><select name="type"><option value="password">password</option><option value="ssh">ssh (public key)</option></select></div>' +
    '<div class="field span-2"><label>Value</label><textarea name="value" required placeholder="password or ssh-ed25519 AAAA…"></textarea></div></div>' +
    '<div class="form-actions"><button type="button" class="btn" data-act="close-modal">Cancel</button><button class="btn primary" type="submit">Create</button></div></form>', { wide: true }),
  'secret-delete': async (el) => {
    if (!confirm('Delete this secret?')) return;
    await api('/v1/secrets/' + encodeURIComponent(el.dataset.id), { method: 'DELETE' });
    toast('Secret deleted'); render();
  },
};

/* ---------------- router ---------------- */

function bindTableRows() {
  document.querySelectorAll('tr[data-href]').forEach((tr) => {
    if (tr.dataset.bound) return;
    tr.dataset.bound = '1';
    tr.addEventListener('click', (e) => {
      if (e.target.closest('a,button,input,select')) return;
      location.hash = tr.dataset.href;
    });
  });
}

const routes = {
  overview: viewOverview,
  instances: viewInstances,
  networks: viewNetworks,
  firewalls: viewFirewalls,
  dns: viewDNS,
  storage: viewStorage,
  tags: viewTags,
  secrets: viewSecrets,
  iam: viewIAM,
  audits: viewAudits,
  api: viewAPI,
};

async function render() {
  if (!state.token) { loginView(); return; }
  const hash = location.hash.replace(/^#\/?/, '');
  const [pathOnly, queryString] = hash.split('?');
  const parts = pathOnly.split('/').filter(Boolean);
  const query = new URLSearchParams(queryString || '');
  state.route = pathOnly;
  const name = parts[0] || 'overview';
  let view;
  try {
    if (name === 'instances' && parts[1]) view = await viewInstance(parts[1]);
    else if (name === 'networks' && parts[1]) view = await viewNetwork(parts[1]);
    else if (name === 'firewalls' && parts[1]) view = await viewFirewall(parts[1]);
    else if (name === 'dns' && parts[1]) view = await viewZone(decodeURIComponent(parts.slice(1).join('/')));
    else if (name === 'buckets' && parts[1]) view = await viewBucket(decodeURIComponent(parts[1]), query.get('prefix') || '');
    else if (name === 'buckets') view = await viewBuckets();
    else if (name === 'instances' || name === 'networks' || name === 'firewalls' || name === 'dns' || name === 'storage' ||
      name === 'tags' || name === 'secrets' || name === 'iam' || name === 'audits' || name === 'api' || name === 'overview') {
      view = await routes[name]();
    } else {
      view = await viewOverview();
    }
  } catch (err) {
    fail(err);
    view = { title: 'Error', body: '<div class="card">' + esc(err.message) + ' <button class="btn small" data-act="refresh">Retry</button></div>' };
  }
  layout(name, view);
  bindTableRows();
}

document.addEventListener('click', async (e) => {
  const el = e.target.closest('[data-act]');
  if (!el) return;
  e.preventDefault();
  const fn = actions[el.dataset.act];
  if (!fn) return;
  try {
    await fn(el);
  } catch (err) {
    fail(err);
  }
});

document.addEventListener('submit', async (e) => {
  const form = e.target.closest('form[data-form]');
  if (!form) return;
  e.preventDefault();
  const fn = formHandlers[form.dataset.form];
  if (!fn) return;
  const data = Object.fromEntries(new FormData(form).entries());
  const button = form.querySelector('button[type="submit"]');
  if (button) button.disabled = true;
  try {
    await fn(data, form);
    if (form.dataset.form !== 'login') { closeModal(); render(); }
  } catch (err) {
    fail(err);
  } finally {
    if (button) button.disabled = false;
  }
});

window.addEventListener('hashchange', () => render());
render();
