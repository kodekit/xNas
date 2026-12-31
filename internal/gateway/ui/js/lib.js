// Small helpers. All text goes through textContent, so server data is never parsed as HTML.

export function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k in el && k !== 'list' && k !== 'form') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  add(el, kids);
  return el;
}

export function add(el, ...kids) {
  for (const k of kids.flat(9)) if (k !== null && k !== undefined && k !== false) el.append(k);
  return el;
}

// fill replaces the content of an element and skips empty values such as false.
export const fill = (el, ...kids) => { el.replaceChildren(); return add(el, kids); };

const paths = {
  home: 'M4 11l8-7 8 7v9h-5v-6H9v6H4z',
  disk: 'M4 13l2.5-8h11L20 13v6H4zM4 13h16M16 16h.01',
  layers: 'M12 3L3 7.5l9 4.5 9-4.5zM3 12l9 4.5 9-4.5M3 16.5L12 21l9-4.5',
  folder: 'M3 6h6l2 2h10v11H3z',
  share: 'M3 6h6l2 2h10v11H3zM9 14h6M12 11v6',
  trash: 'M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v5M14 11v5',
  sync: 'M4 12a8 8 0 0 1 14-5l2 2M20 4v5h-5M20 12a8 8 0 0 1-14 5l-2-2M4 20v-5h5',
  box: 'M12 3l8 4.5v9L12 21l-8-4.5v-9zM4 7.5l8 4.5 8-4.5M12 12v9',
  users: 'M9 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7zM2.5 20c0-3.5 3-6 6.500-6s6.500 2.500 6.500 6M16 4.500a3.500 3.500 0 0 1 0 6.500M18 14.500c2 .8 3.500 2.800 3.500 5.500',
  net: 'M12 4v5M12 9a2 2 0 1 0 0 .01M6 20v-4h12v4M12 11v5M4 20h4M16 20h4',
  log: 'M6 3h9l4 4v14H6zM14 3v5h5M9 12h7M9 16h7',
  gear: 'M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM12 2.500v3M12 18.500v3M2.500 12h3M18.500 12h3M5.300 5.300l2.100 2.100M16.600 16.600l2.100 2.100M5.300 18.700l2.100-2.100M16.600 7.400l2.100-2.100',
  menu: 'M4 7h16M4 12h16M4 17h16',
  search: 'M11 18a7 7 0 1 0 0-14 7 7 0 0 0 0 14zM16 16l5 5',
  bell: 'M6 17V11a6 6 0 0 1 12 0v6l2 1H4zM10 21h4',
  user: 'M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM4 21c0-4 3.500-6.500 8-6.500s8 2.500 8 6.500',
  file: 'M6 3h9l4 4v14H6zM14 3v5h5',
  image: 'M4 5h16v14H4zM4 16l5-5 4 4 3-3 4 4M15 9h.01',
  film: 'M4 5h16v14H4zM8 5v14M16 5v14M4 10h4M4 14h4M16 10h4M16 14h4',
  music: 'M9 18V5l11-2v13M9 18a3 3 0 1 1-6 0 3 3 0 0 1 6 0zM20 16a3 3 0 1 1-6 0 3 3 0 0 1 6 0z',
  up: 'M12 19V5M6 11l6-6 6 6', back: 'M19 12H5M11 6l-6 6 6 6', right: 'M9 6l6 6-6 6',
  down: 'M6 9l6 6 6-6',
  upload: 'M12 16V4M7 9l5-5 5 5M4 16v4h16v-4', download: 'M12 4v12M7 11l5 5 5-5M4 16v4h16v-4',
  plus: 'M12 5v14M5 12h14', close: 'M6 6l12 12M18 6L6 18', more: 'M6 12h.01M12 12h.01M18 12h.01',
  check: 'M5 12l5 5 9-10', warn: 'M12 4L2.500 20h19zM12 10v4M12 17h.01',
  play: 'M7 5l12 7-12 7z', stop: 'M6 6h12v12H6z',
  list: 'M4 7h16M4 12h16M4 17h16', grid: 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z',
  shield: 'M12 3l8 3v6c0 5-3.500 8-8 9-4.500-1-8-4-8-9V6z',
};

export function icon(name, cls = '') {
  const ns = 'http://www.w3.org/2000/svg';
  const s = document.createElementNS(ns, 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('class', 'icon ' + cls);
  s.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS(ns, 'path');
  p.setAttribute('d', paths[name] || paths.file);
  s.append(p);
  return s;
}

// ---- server ----

export class ApiError extends Error {
  constructor(status, msg) { super(msg); this.status = status; }
}

let onSignedOut = () => {};
export const whenSignedOut = (f) => { onSignedOut = f; };

export async function api(method, path, body) {
  let res;
  try {
    res = await fetch('/api' + path, {
      method, headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, 'The server cannot be reached.');
  }
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && path !== '/login') onSignedOut();
  if (!res.ok) throw new ApiError(res.status, sentence(data.error || 'The request failed.'));
  return data;
}
export const get = (p) => api('GET', p);
export const post = (p, b = {}) => api('POST', p, b);
export const put = (p, b = {}) => api('PUT', p, b);
export const del = (p) => api('DELETE', p);

export const sentence = (s) => { s = String(s); return s.charAt(0).toUpperCase() + s.slice(1); };

// ---- formatting ----

export function bytes(n) {
  if (n === undefined || n === null) return '–';
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let i = 0;
  while (n >= 1000 && i < u.length - 1) { n /= 1000; i++; }
  return (i === 0 || n >= 100 ? Math.round(n) : n.toFixed(n >= 10 ? 1 : 2)) + ' ' + u[i];
}
export const isZero = (t) => !t || String(t).startsWith('0001-');
export function when(t) {
  if (isZero(t)) return 'Never';
  return new Date(t).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
}
export function ago(t) {
  if (isZero(t)) return 'Never';
  const s = (Date.now() - new Date(t)) / 1000;
  if (s < 60) return 'Just now';
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  if (s < 86400 * 30) return `${Math.floor(s / 86400)} d ago`;
  return when(t);
}
export function duration(s) {
  s = Math.max(0, Math.round(s));
  const d = Math.floor(s / 86400), hh = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  if (d) return `${d}d ${hh}h`;
  if (hh) return `${hh}h ${m}m`;
  if (m) return `${m}m ${s % 60}s`;
  return `${s}s`;
}
export const plural = (n, w) => `${n} ${w}${n === 1 ? '' : 's'}`;

// ---- pieces ----

export const button = (label, onclick, o = {}) =>
  h('button', { type: 'button', class: 'btn ' + (o.kind || ''), onclick, disabled: o.disabled, title: o.title, 'aria-label': o['aria-label'] }, o.icon && icon(o.icon), label);

export const iconButton = (name, label, onclick, o = {}) =>
  h('button', { type: 'button', class: 'icon-btn ' + (o.kind || ''), 'aria-label': label, title: label, onclick, disabled: o.disabled }, icon(name));

export const badge = (text, tone = '') => h('span', { class: 'badge ' + tone }, text);
export const status = (text, tone) => h('span', { class: 'status ' + tone }, h('i'), text);

export function meter(used, total, label) {
  const pct = total > 0 ? Math.min(100, used / total * 100) : 0;
  const bar = h('i');
  bar.style.width = pct + '%';
  return h('div', { class: 'meter ' + (pct > 95 ? 'bad' : pct > 85 ? 'warn' : ''), role: 'meter', 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-valuenow': Math.round(pct), 'aria-label': label || 'Used space' }, bar);
}

export function card(title, o = {}, ...kids) {
  return h('section', { class: 'card ' + (o.class || '') },
    title && h('header', { class: 'card-head' }, h('h2', {}, title), o.note && h('span', { class: 'muted' }, o.note), h('div', { class: 'spacer' }), o.actions),
    ...kids);
}

export const empty = (title, text, action) =>
  h('div', { class: 'empty' }, h('strong', {}, title), text && h('p', {}, text), action);

export function table(heads, rows, o = {}) {
  return h('div', { class: 'table-wrap' }, h('table', { class: o.class || '' },
    h('thead', {}, h('tr', {}, heads.map((x) => h('th', { scope: 'col', class: x === '' ? 'act' : '' }, x || h('span', { class: 'sr' }, 'Actions'))))),
    h('tbody', {}, rows)));
}
export const cell = (label, ...kids) => h('td', { 'data-label': label }, h('div', {}, ...kids));
export const actions = (...kids) => h('td', { class: 'act' }, h('div', { class: 'row-actions' }, ...kids));

export function notice(tone, ...kids) {
  return h('div', { class: 'notice ' + tone, role: tone === 'bad' ? 'alert' : 'note' }, icon(tone === 'ok' ? 'check' : 'warn'), h('div', {}, ...kids));
}

export function facts(pairs) {
  return h('dl', { class: 'facts' }, pairs.filter(Boolean).map(([k, v]) => [h('dt', {}, k), h('dd', {}, v === '' || v === undefined ? '–' : v)]));
}

export function spark(values, max, tone = '') {
  const ns = 'http://www.w3.org/2000/svg', W = 160, H = 36;
  const s = document.createElementNS(ns, 'svg');
  s.setAttribute('viewBox', `0 0 ${W} ${H}`);
  s.setAttribute('preserveAspectRatio', 'none');
  s.setAttribute('class', 'spark ' + tone);
  s.setAttribute('aria-hidden', 'true');
  if (values.length > 1) {
    const top = Math.max(max || 0, ...values, 1e-9);
    const pts = values.map((v, i) => `${(i / (values.length - 1) * W).toFixed(1)},${(H - 2 - v / top * (H - 4)).toFixed(1)}`);
    const area = document.createElementNS(ns, 'path');
    area.setAttribute('d', `M0,${H} L${pts.join(' L')} L${W},${H} Z`);
    area.setAttribute('class', 'area');
    const line = document.createElementNS(ns, 'polyline');
    line.setAttribute('points', pts.join(' '));
    s.append(area, line);
  }
  return s;
}

// ---- toasts, menus, dialogs ----

export function toast(msg, tone = 'ok') {
  let box = document.querySelector('.toasts');
  if (!box) document.body.append(box = h('div', { class: 'toasts', role: 'status', popover: 'manual' }));
  // The top layer keeps messages visible above an open dialog.
  try { box.hidePopover(); } catch { /* not open yet */ }
  const t = h('div', { class: 'toast ' + tone }, h('span', {}, msg), iconButton('close', 'Dismiss', () => t.remove()));
  box.append(t);
  try { box.showPopover(); } catch { /* old browser: still in the page */ }
  setTimeout(() => t.remove(), tone === 'bad' ? 9000 : 4000);
}

// guard runs an action, disables its button meanwhile and reports failures.
export async function guard(fn, btn) {
  if (btn) btn.disabled = true;
  try { return await fn(); } catch (e) { if (e.status !== 401) toast(e.message, 'bad'); } finally { if (btn) btn.disabled = false; }
}

let openMenu;
export function menu(anchor, items) {
  if (openMenu) openMenu.remove();
  const m = h('div', { class: 'menu', role: 'menu' }, items.filter(Boolean).map((i) => i === '-' ? h('hr') :
    h('button', { type: 'button', role: 'menuitem', class: i.danger ? 'danger' : '', disabled: i.disabled, onclick: () => { close(); i.run(); } }, i.icon && icon(i.icon), i.label)));
  const close = () => { m.remove(); openMenu = null; document.removeEventListener('pointerdown', out, true); document.removeEventListener('keydown', key, true); };
  const out = (e) => { if (!m.contains(e.target)) close(); };
  const key = (e) => {
    const all = [...m.querySelectorAll('button:not(:disabled)')], i = all.indexOf(document.activeElement);
    if (e.key === 'Escape') { close(); anchor.focus(); e.stopPropagation(); } else if (e.key === 'ArrowDown') all[(i + 1) % all.length].focus();
    else if (e.key === 'ArrowUp') all[(i - 1 + all.length) % all.length].focus();
    else if (e.key === 'Tab') close(); else return;
    if (e.key !== 'Tab') e.preventDefault();
  };
  document.body.append(m);
  const r = anchor.getBoundingClientRect();
  m.style.top = Math.max(8, r.bottom + 4 + m.offsetHeight > innerHeight ? r.top - m.offsetHeight - 4 : r.bottom + 4) + 'px';
  m.style.left = Math.max(8, Math.min(r.right - m.offsetWidth, innerWidth - m.offsetWidth - 8)) + 'px';
  document.addEventListener('pointerdown', out, true);
  document.addEventListener('keydown', key, true);
  openMenu = m;
  m.querySelector('button:not(:disabled)')?.focus();
}

// dialog resolves when closed. body(form) may return values through o.submit.
export function dialog(title, body, o = {}) {
  return new Promise((resolve) => {
    let result = null;
    const err = h('p', { class: 'form-error', role: 'alert' });
    const ok = h('button', { type: 'submit', class: 'btn ' + (o.danger ? 'danger' : 'primary') }, o.ok || 'Save');
    const d = h('dialog', { class: o.wide ? 'wide' : '', 'aria-label': title },
      h('form', {
        method: 'dialog', onsubmit: async (e) => {
          e.preventDefault();
          if (!o.submit) { result = true; d.close(); return; }
          err.textContent = '';
          ok.disabled = true;
          try { result = (await o.submit()) ?? true; d.close(); } catch (x) { err.textContent = x.message; err.scrollIntoView({ block: 'nearest' }); } finally { ok.disabled = false; sync(); }
        },
      },
      h('header', {}, h('h2', {}, title), iconButton('close', 'Close', () => d.close())),
      h('div', { class: 'dialog-body' }, body),
      h('footer', {}, err, h('div', { class: 'spacer' }), button(o.cancel || (o.view ? 'Close' : 'Cancel'), () => d.close()), o.view ? null : ok)));
    const sync = () => { if (o.valid) ok.disabled = !o.valid(); };
    d.addEventListener('input', sync);
    d.addEventListener('close', () => { o.closed?.(); d.remove(); resolve(result); });
    document.body.append(d);
    sync();
    d.showModal();
    d.querySelector('[autofocus], .dialog-body input:not([type=checkbox]):not([type=radio]), .dialog-body select, .dialog-body textarea')?.focus();
  });
}

export const confirm = (title, text, ok, danger = true, submit) =>
  dialog(title, h('div', { class: 'stack' }, [text].flat().map((t) => typeof t === 'string' ? h('p', {}, t) : t)), { ok, danger, submit });

// ---- form fields ----

let fid = 0;
export function field(label, input, hint) {
  const id = 'f' + (++fid);
  input.id = id;
  const hid = hint && id + 'h';
  if (hid) input.setAttribute('aria-describedby', hid);
  return h('div', { class: 'field' }, h('label', { htmlFor: id }, label), input, hint && h('small', { id: hid }, hint));
}
export const input = (value = '', o = {}) => h('input', { type: 'text', value, autocomplete: 'off', spellcheck: false, ...o });
export const select = (options, value, o = {}) => {
  const s = h('select', o, options.map(([v, l]) => h('option', { value: v }, l)));
  if (value !== undefined) s.value = value;
  return s;
};
export function check(label, checked, onchange, hint) {
  const i = h('input', { type: 'checkbox', checked, onchange: () => onchange?.(i.checked) });
  return Object.assign(h('label', { class: 'check' }, i, h('span', {}, label, hint && h('small', {}, hint))), { input: i });
}
export function radios(name, options, value, onchange) {
  return h('div', { class: 'radios', role: 'radiogroup' }, options.map(([v, l, hint]) =>
    h('label', { class: 'radio' }, h('input', { type: 'radio', name, value: v, checked: v === value, onchange: () => onchange(v) }), h('span', {}, h('strong', {}, l), hint && h('small', {}, hint)))));
}
export function schedule(value) {
  const v = { every: value?.every || 'off', time: value?.time || '03:00', day: value?.day || 'Sun' };
  const day = select(['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'].map((d) => [d, d]), v.day, { 'aria-label': 'Day', onchange: () => { v.day = day.value; } });
  const time = h('input', { type: 'time', value: v.time, 'aria-label': 'Time', onchange: () => { v.time = time.value; } });
  const ev = select([['off', 'Off'], ['hourly', 'Every hour'], ['daily', 'Every day'], ['weekly', 'Every week']], v.every, { 'aria-label': 'Repeat', onchange: () => { v.every = ev.value; show(); } });
  const show = () => { day.hidden = v.every !== 'weekly'; time.hidden = v.every !== 'daily' && v.every !== 'weekly'; };
  show();
  return Object.assign(h('div', { class: 'inline' }, ev, day, time), { get: () => ({ ...v }) });
}
export const scheduleText = (s) => ({ off: 'Off', hourly: 'Every hour', daily: `Daily at ${s.time}`, weekly: `${s.day} at ${s.time}` })[s.every] || 'Off';

export async function copyText(t) {
  try { await navigator.clipboard.writeText(t); toast('Copied'); } catch { toast('Copying is not available. Select the text instead.', 'bad'); }
}
export const copyable = (t) => h('span', { class: 'copyable' }, h('code', {}, t), h('button', { type: 'button', class: 'link', onclick: () => copyText(t) }, 'Copy'));

export const parts = (p) => p.split('/').filter(Boolean);
