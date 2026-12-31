import { h, icon, api, get, post, whenSignedOut, button, iconButton, menu, dialog, field, input, notice, toast, guard, status } from './lib.js';
import { showJob, jobRow } from './jobs.js';
import dashboard from './pages/dashboard.js';
import disks from './pages/disks.js';
import pools from './pages/pools.js';
import files from './pages/files.js';
import shares from './pages/shares.js';
import deleted from './pages/deleted.js';
import sync from './pages/sync.js';
import docker from './pages/docker.js';
import users from './pages/users.js';
import { network, logs, settings } from './pages/system.js';

const nav = [
  ['', [['', 'Dashboard', 'home', dashboard]]],
  ['Storage', [['disks', 'Disks', 'disk', disks], ['pools', 'Pools', 'layers', pools]]],
  ['Files', [['files', 'Files', 'folder', files], ['shares', 'Shares', 'share', shares]]],
  ['Services', [['sync', 'Sync', 'sync', sync], ['docker', 'Docker', 'box', docker]]],
  ['System', [['users', 'Users', 'users', users], ['network', 'Network', 'net', network], ['logs', 'Logs', 'log', logs], ['settings', 'Settings', 'gear', settings]]],
];
const pages = new Map(nav.flatMap(([, l]) => l.map((i) => [i[0], i])));
// Opened from a share, so not in the menu.
const inner = { deleted: ['files', 'Deleted files', 'trash', deleted] };

let session, view, cleanup, pulse = { alerts: [], running: [] };

export function go(path, replace) {
  history[replace ? 'replaceState' : 'pushState'](null, '', path);
  render();
}
addEventListener('popstate', () => render());
document.addEventListener('click', (e) => {
  const a = e.target.closest?.('a[href^="/"]');
  if (!a || a.target || a.hasAttribute('download') || e.ctrlKey || e.metaKey || e.shiftKey || a.getAttribute('href').startsWith('/api/')) return;
  e.preventDefault();
  go(a.getAttribute('href'));
});

const logo = () => h('div', { class: 'logo' }, icon('layers'), h('div', {}, h('b', {}, 'xNas'), h('span', {}, session.hostname)));

function shell() {
  const side = h('aside', { class: 'side', id: 'side' }, logo(),
    h('nav', { 'aria-label': 'Main' }, nav.map(([group, items]) => h('div', { class: 'group' }, group && h('h3', {}, group),
      items.map(([id, label, ic]) => h('a', { href: '/' + id, 'data-page': id }, icon(ic), label))))),
    h('a', { href: '/', class: 'health', id: 'health' }));
  const bell = h('button', { type: 'button', class: 'icon-btn', id: 'bell', 'aria-label': 'Alerts', onclick: showAlerts }, icon('bell'));
  const jobs = h('button', { type: 'button', class: 'jobs-pill', id: 'jobs-pill', hidden: true, onclick: showJobs });
  const who = h('button', { type: 'button', class: 'who', onclick: () => menu(who, [{ label: 'Change password', run: changePassword }, { label: 'Sign out', run: signOut }]) }, icon('user'), h('span', {}, session.user), icon('down', 'sm'));
  view = h('main', { id: 'main', tabIndex: -1 });
  document.body.replaceChildren(
    h('a', { class: 'skip', href: '#main', onclick: (e) => { e.preventDefault(); view.focus(); } }, 'Skip to content'),
    side, h('div', { class: 'veil', onclick: () => document.body.classList.remove('nav-open') }),
    h('div', { class: 'page' }, h('header', { class: 'top' },
      iconButton('menu', 'Menu', () => document.body.classList.toggle('nav-open'), { kind: 'burger' }),
      h('button', { type: 'button', class: 'searchbox', onclick: palette }, icon('search'), h('span', {}, 'Go to…'), h('kbd', {}, /Mac|iP/.test(navigator.platform) ? '⌘K' : 'Ctrl K')),
      h('div', { class: 'spacer' }), jobs, bell, who), view));
}

export function render() {
  if (!session?.user) return;
  const [id = '', ...rest] = location.pathname.slice(1).split('/').map((s) => { try { return decodeURIComponent(s); } catch { return s; } });
  const page = pages.get(id) || inner[id];
  if (!page) return go('/', true);
  cleanup?.();
  cleanup = null;
  document.body.classList.remove('nav-open');
  document.querySelectorAll('.side a[data-page]').forEach((a) => a.dataset.page === page[0] ? a.setAttribute('aria-current', 'page') : a.removeAttribute('aria-current'));
  document.title = `${page[1]} · ${session.hostname} · xNas`;
  const root = h('div', { class: 'content' });
  view.replaceChildren(root);
  let live = true;
  const timers = [];
  const ctx = {
    root, path: rest.filter(Boolean), session, go,
    alive: () => live,
    every: (ms, fn) => timers.push(setInterval(() => { if (!document.hidden) fn(); }, ms)),
    head: (title, sub, ...act) => h('div', { class: 'head' }, h('div', {}, h('h1', {}, title), sub && h('p', {}, sub)), h('div', { class: 'head-actions' }, act)),
    fail: (e) => { if (live && e.status !== 401) root.replaceChildren(notice('bad', e.message), button('Try again', () => render())); },
  };
  cleanup = () => { live = false; timers.forEach(clearInterval); };
  Promise.resolve(page[3](ctx)).catch(ctx.fail);
}

async function beat() {
  if (!session?.user || document.hidden) return;
  try { pulse = await get('/pulse'); } catch (e) {
    if (e.status !== 401) { const el = document.getElementById('health'); el?.replaceChildren(status('Connection lost', 'bad')); }
    return;
  }
  const bad = pulse.alerts.filter((a) => a.level === 'error').length;
  document.getElementById('health')?.replaceChildren(status(bad ? `${bad} problem${bad > 1 ? 's' : ''}` : pulse.alerts.length ? 'Needs attention' : 'System healthy', bad ? 'bad' : pulse.alerts.length ? 'warn' : 'ok'), icon('right', 'sm'));
  const bell = document.getElementById('bell');
  if (bell) { bell.dataset.count = pulse.alerts.length || ''; bell.classList.toggle('has', pulse.alerts.length > 0); bell.setAttribute('aria-label', `Alerts (${pulse.alerts.length})`); }
  const pill = document.getElementById('jobs-pill');
  if (pill) { pill.hidden = !pulse.running.length; pill.replaceChildren(h('i', { class: 'spin' }), pulse.running.length === 1 ? pulse.running[0].title : `${pulse.running.length} jobs running`); }
  if (pulse.network && !document.querySelector('dialog')) keepNetwork();
  document.dispatchEvent(new CustomEvent('pulse', { detail: pulse }));
}

// A network change is undone by the server unless somebody who can still reach it says so.
async function keepNetwork() {
  const left = h('b', {}), draw = () => { left.textContent = pulse.network ? `${pulse.network.left} seconds` : 'a moment'; };
  draw();
  document.addEventListener('pulse', draw);
  const keep = await dialog('Keep the new network settings?', h('div', { class: 'stack' }, h('p', {}, `You can reach xNas with the new settings of ${pulse.network.iface}.`), h('p', {}, 'Without an answer, the previous settings return in ', left, '.')), { ok: 'Keep settings', cancel: 'Undo now', submit: () => post('/network/keep') });
  document.removeEventListener('pulse', draw);
  if (keep) toast('Network settings kept');
  else if (pulse.network) { pulse.network = null; if (await guard(() => post('/network/undo')) !== undefined) toast('The previous settings are coming back'); }
}

function showAlerts() {
  const m = pulse.alerts;
  const d = dialog('Alerts', m.length ? h('ul', { class: 'plain' }, m.map((a) => h('li', {}, h('a', { href: '/' + a.page, class: 'alert-link', onclick: () => document.querySelector('dialog')?.close() }, status(a.text, a.level === 'error' ? 'bad' : 'warn'))))) : h('p', {}, 'Nothing needs your attention.'), { view: true });
  return d;
}

async function showJobs() {
  const list = await guard(() => get('/jobs'));
  if (list) dialog('Jobs', h('div', { class: 'rows' }, list.slice(0, 40).map((j) => jobRow(j))), { view: true });
}

async function changePassword() {
  const cur = input('', { type: 'password', autocomplete: 'current-password' }), a = input('', { type: 'password', autocomplete: 'new-password' }), b = input('', { type: 'password', autocomplete: 'new-password' });
  if (await dialog('Change password', h('div', { class: 'stack' }, field('Current password', cur), field('New password', a, 'At least 10 characters.'), field('Repeat new password', b)), {
    ok: 'Change password', submit: async () => {
      if (a.value !== b.value) throw new Error('The new passwords do not match.');
      await post('/password', { current: cur.value, new: a.value });
    },
  })) toast('Password changed. Other sessions were signed out.');
}

async function signOut() { await guard(() => post('/logout')); start(); }

async function palette() {
  const q = input('', { placeholder: 'Page, share or container', 'aria-label': 'Go to' });
  const list = h('div', { class: 'palette', role: 'listbox' });
  const items = [...pages.values()].map(([id, label, ic]) => ({ label, note: 'Page', ic, to: '/' + id }));
  let hits = [], sel = 0;
  const pick = (i) => { document.querySelector('dialog')?.close(); go(i.to); };
  const draw = () => {
    const t = q.value.trim().toLowerCase();
    hits = items.filter((i) => i.label.toLowerCase().includes(t)).slice(0, 12);
    sel = Math.min(sel, Math.max(0, hits.length - 1));
    list.replaceChildren(...hits.map((i, n) => h('button', { type: 'button', role: 'option', 'aria-selected': String(n === sel), onclick: () => pick(i) }, icon(i.ic), h('span', {}, i.label), h('small', {}, i.note))));
    if (!hits.length) list.append(h('p', { class: 'muted' }, 'No match.'));
  };
  q.addEventListener('input', () => { sel = 0; draw(); });
  q.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') sel = Math.min(sel + 1, hits.length - 1); else if (e.key === 'ArrowUp') sel = Math.max(sel - 1, 0);
    else if (e.key === 'Enter') { e.preventDefault(); if (hits[sel]) pick(hits[sel]); return; } else return;
    e.preventDefault(); draw();
  });
  draw();
  get('/shares').then((r) => { r.shares.forEach((s) => items.push({ label: s.name, note: 'Share', ic: 'folder', to: '/files/' + s.id })); draw(); }).catch(() => {});
  get('/docker').then((r) => { (r.containers || []).forEach((c) => items.push({ label: c.name, note: 'Container', ic: 'box', to: '/docker/containers/' + c.name })); draw(); }).catch(() => {});
  dialog('Go to', h('div', { class: 'stack' }, q, list), { view: true });
}
addEventListener('keydown', (e) => { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k' && session?.user && !document.querySelector('dialog')) { e.preventDefault(); palette(); } });

function gate(setup) {
  const name = input('', { autocomplete: 'username', autofocus: true, required: true });
  const pw = input('', { type: 'password', autocomplete: setup ? 'new-password' : 'current-password', required: true });
  const pw2 = input('', { type: 'password', autocomplete: 'new-password', required: true });
  const code = input('', { placeholder: 'XXXX-XXXX-XXXX-XXXX', required: true });
  const err = h('p', { class: 'form-error', role: 'alert' });
  const btn = h('button', { type: 'submit', class: 'btn primary block' }, setup ? 'Create administrator' : 'Sign in');
  document.title = 'xNas · ' + session.hostname;
  document.body.replaceChildren(h('main', { class: 'gate' }, h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      err.textContent = '';
      if (setup && pw.value !== pw2.value) { err.textContent = 'The passwords do not match.'; return; }
      btn.disabled = true;
      try { await api('POST', setup ? '/setup' : '/login', { name: name.value.trim(), password: pw.value, code: code.value }); await start(); } catch (x) { err.textContent = x.message; pw.select(); } finally { btn.disabled = false; }
    },
  }, logo(), h('h1', {}, setup ? 'Set up xNas' : 'Sign in'),
  setup && h('p', { class: 'muted' }, 'The setup code proves that you control this server. Run ', h('code', {}, 'sudo xnas setup-code'), ' to see it.'),
  setup && field('Setup code', code), field(setup ? 'Administrator name' : 'Name', name, setup && 'Lowercase letters and digits.'), field('Password', pw, setup && 'At least 10 characters.'), setup && field('Repeat password', pw2), err, btn)));
  document.querySelector('.gate input')?.focus();
}

async function start() {
  cleanup?.();
  cleanup = null;
  try { session = await get('/session'); } catch (e) {
    document.body.replaceChildren(h('main', { class: 'gate' }, h('form', {}, h('h1', {}, 'xNas is not ready'), h('p', {}, e.message), button('Try again', start, { kind: 'primary' }))));
    return;
  }
  if (!session.user) return gate(session.setup);
  shell();
  render();
  beat();
}
whenSignedOut(() => { if (session?.user) { session.user = ''; start(); } });
setInterval(beat, 4000);
document.addEventListener('visibilitychange', beat);
document.addEventListener('job', (e) => { beat(); if (e.detail.show) showJob(e.detail.id); });
start();
