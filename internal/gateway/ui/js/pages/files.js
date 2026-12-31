import { h, icon, get, post, card, button, iconButton, menu, dialog, confirm, field, input, empty, notice, toast, bytes, when, guard, meter, facts, plural, parts, fill, add } from '../lib.js';
import { follow } from '../jobs.js';

const kinds = {
  image: ['jpg', 'jpeg', 'png', 'gif', 'webp', 'avif'], video: ['mp4', 'm4v', 'webm'], audio: ['mp3', 'm4a', 'flac', 'ogg', 'wav'],
  text: ['txt', 'log', 'md', 'nfo', 'srt', 'json', 'yaml', 'yml', 'csv', 'conf', 'ini'],
};
const ext = (n) => (n.includes('.') ? n.split('.').pop().toLowerCase() : '');
const kind = (e) => e.dir ? 'folder' : Object.keys(kinds).find((k) => kinds[k].includes(ext(e.name))) || (['mkv', 'avi', 'mov'].includes(ext(e.name)) ? 'film' : 'file');
const glyph = { folder: 'folder', image: 'image', video: 'film', film: 'film', audio: 'music', text: 'log', file: 'file' };
const typeName = (e) => e.dir ? 'Folder' : e.link ? 'Link' : ext(e.name) ? ext(e.name).toUpperCase() + ' file' : 'File';

export default async function (ctx) {
  const [{ shares }, dk] = await Promise.all([get('/shares'), get('/docker').catch(() => ({}))]);
  if (!ctx.alive()) return;
  const vols = ctx.path[0]?.startsWith('volume:') || ctx.path[0] === 'volumes';
  const places = vols ? (dk.volumes || []).map((v) => ({ ref: 'volume:' + v.name, url: 'volume:' + v.name, name: v.name, note: v.usedBy?.join(', ') || 'Not in use', online: true })) :
    shares.map((s) => ({ ref: 'share:' + s.id, url: s.id, name: s.name, note: s.online ? [s.smb && 'SMB', s.nfs && 'NFS'].filter(Boolean).join(' · ') || 'Local only' : 'Offline', online: s.online, share: s }));
  const cur = places.find((p) => p.url === ctx.path[0]) || (ctx.path[0] && ctx.path[0] !== 'volumes' ? null : places.find((p) => p.online));
  const tabs = h('div', { class: 'tabs' }, h('a', { href: '/files', 'aria-current': vols ? undefined : 'page' }, 'Shares'), dk.running && h('a', { href: '/files/volumes', 'aria-current': vols ? 'page' : undefined }, 'Docker volumes'));
  ctx.root.classList.add('full');
  add(ctx.root, ctx.head('Files', vols ? 'Docker volumes are read-only here' : 'Browse and manage files in your shares', cur?.share && cur.online && button('Deleted files', () => ctx.go('/deleted/' + cur.share.id), { icon: 'trash' })), tabs);
  if (!places.length) { add(ctx.root, card('', {}, empty(vols ? 'No volumes' : 'No shares yet', vols ? '' : 'Create a share to store files.', !vols && h('a', { class: 'btn primary', href: '/shares' }, 'Create a share')))); return; }
  if (!cur || !cur.online) { add(ctx.root, notice('warn', cur ? `${cur.name} is offline because its disk is not available.` : 'That location does not exist.'), h('a', { href: '/files' }, 'Show all shares')); return; }

  const root = cur.ref, dir = ctx.path.slice(1).join('/');
  const urlOf = (d) => '/files/' + [cur.url, ...parts(d)].map(encodeURIComponent).join('/');
  const join = (a, b) => (a ? a + '/' + b : b);
  const link = (paths, inline) => '/api/files/content?root=' + encodeURIComponent(root) + paths.map((p) => '&path=' + encodeURIComponent(p)).join('') + (inline ? '&inline=1' : '');

  let data, sort = ['name', 1], grid = localStorage.getItem('xnas-grid') === '1', chosen = new Set(), filter = '';
  const listing = h('div', { class: 'listing', tabIndex: -1 }), bar = h('div', { class: 'toolbar' }), foot = h('div', { class: 'list-foot' }), side = h('aside', { class: 'details' }), usage = h('div', { class: 'usage' });
  const crumbs = h('nav', { class: 'crumbs', 'aria-label': 'Folder' }, h('a', { href: urlOf('') }, cur.name), parts(dir).map((p, i, a) => [h('span', {}, '/'), h('a', { href: urlOf(a.slice(0, i + 1).join('/')) }, p)]));
  const search = input('', { placeholder: 'Filter this folder', 'aria-label': 'Filter this folder', type: 'search', oninput: () => { filter = search.value.toLowerCase(); draw(); } });
  const layout = iconButton(grid ? 'list' : 'grid', 'Switch layout', () => { grid = !grid; localStorage.setItem('xnas-grid', grid ? '1' : '0'); layout.replaceChildren(icon(grid ? 'list' : 'grid')); draw(); });
  const pane = h('section', { class: 'card browser' }, h('div', { class: 'pathbar' }, dir && iconButton('up', 'Parent folder', () => ctx.go(urlOf(parts(dir).slice(0, -1).join('/')))), crumbs, h('div', { class: 'spacer' }), search, layout), bar, listing, foot);
  add(ctx.root, h('div', { class: 'files' }, h('div', { class: 'card places' }, h('nav', { 'aria-label': 'Locations' }, places.map((p) => h('a', { href: '/files/' + encodeURIComponent(p.url), 'aria-current': p === cur ? 'true' : undefined, class: p.online ? '' : 'off' }, icon(vols ? 'box' : 'folder'), h('span', {}, h('b', {}, p.name), h('small', {}, p.note))))), usage), pane, side));

  const picked = () => data.entries.filter((e) => chosen.has(e.name));
  const pathsOf = () => picked().map((e) => join(dir, e.name));
  const reload = async () => {
    data = await get(`/files?root=${encodeURIComponent(root)}&path=${encodeURIComponent(dir)}`);
    if (!ctx.alive()) return;
    chosen = new Set([...chosen].filter((n) => data.entries.some((e) => e.name === n)));
    fill(usage, ...(data.total ? [h('b', {}, 'Storage'), meter(data.used, data.total), h('small', {}, `${bytes(data.free)} free of ${bytes(data.total)}`)] : []));
    draw();
  };
  const open = (e) => e.dir ? ctx.go(urlOf(join(dir, e.name))) : preview(e);

  function draw() {
    const shown = data.entries.filter((e) => e.name.toLowerCase().includes(filter));
    const [k, d] = sort;
    shown.sort((a, b) => (b.dir - a.dir) || d * (k === 'name' ? a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' }) : k === 'size' ? a.size - b.size : new Date(a.mtime) - new Date(b.mtime)));
    const mark = (e, on, only) => { if (only) chosen.clear(); on ? chosen.add(e.name) : chosen.delete(e.name); paint(); };
    const click = (e) => (ev) => { if (ev.target.closest('input, a, button')) return; mark(e, ev.ctrlKey || ev.metaKey ? !chosen.has(e.name) : true, !(ev.ctrlKey || ev.metaKey)); };
    const box = (e) => h('input', { type: 'checkbox', 'aria-label': 'Select ' + e.name, checked: chosen.has(e.name), onchange: (ev) => mark(e, ev.target.checked) });
    const name = (e) => h('button', { type: 'button', class: 'name', disabled: e.link, onclick: () => (e.dir ? open(e) : mark(e, true, true)), ondblclick: () => open(e) }, icon(glyph[kind(e)], kind(e)), h('span', {}, e.name));
    if (!shown.length) fill(listing, empty(filter ? 'Nothing matches the filter' : 'This folder is empty', !filter && !data.readOnly ? 'Drop files here to upload them.' : ''));
    else if (grid) fill(listing, h('div', { class: 'icons' }, shown.map((e) => h('div', { class: 'cellbox', 'data-name': e.name, onclick: click(e), ondblclick: () => !e.link && open(e) }, box(e),
      kind(e) === 'image' && e.size < 8e6 ? h('img', { src: link([join(dir, e.name)], true), loading: 'lazy', alt: '' }) : h('span', { class: 'thumb' }, icon(glyph[kind(e)], kind(e))), name(e)))));
    else {
      const th = (id, l, c = '') => h('th', { scope: 'col', class: c, 'aria-sort': k === id ? (d > 0 ? 'ascending' : 'descending') : undefined }, h('button', { type: 'button', class: 'sort', onclick: () => { sort = [id, k === id ? -d : 1]; draw(); } }, l, k === id && (d > 0 ? ' ↑' : ' ↓')));
      const all = h('input', { type: 'checkbox', 'aria-label': 'Select all', checked: shown.every((e) => chosen.has(e.name)), onchange: () => { chosen = new Set(all.checked ? shown.map((e) => e.name) : []); paint(); } });
      fill(listing, h('table', {}, h('thead', {}, h('tr', {}, h('th', { class: 'pick' }, all), th('name', 'Name'), th('size', 'Size', 'num'), h('th', { class: 'type' }, 'Type'), th('mtime', 'Modified', 'mod'))),
        h('tbody', {}, shown.map((e) => h('tr', { 'data-name': e.name, onclick: click(e), ondblclick: (ev) => !ev.target.closest('.name, input') && !e.link && open(e) }, h('td', { class: 'pick' }, box(e)), h('td', {}, name(e)), h('td', { class: 'num' }, e.dir ? '–' : bytes(e.size)), h('td', { class: 'type' }, typeName(e)), h('td', { class: 'mod' }, when(e.mtime)))))));
    }
    paint();
  }

  // paint updates the selection without rebuilding the list.
  function paint() {
    listing.querySelectorAll('[data-name]').forEach((r) => { const on = chosen.has(r.dataset.name); r.classList.toggle('sel', on); r.querySelector('input').checked = on; });
    const sel = picked(), n = sel.length, ro = data.readOnly;
    fill(bar, ...[
      !ro && up, !ro && button('New folder', newFolder, { icon: 'plus' }),
      button('Download', () => { location.href = link(pathsOf()); }, { icon: 'download', disabled: !n || sel.some((e) => e.link) }),
      !ro && button('Move', () => transfer(true), { disabled: !n }), !ro && button('Copy', () => transfer(false), { disabled: !n }), !ro && button('Rename', rename, { disabled: n !== 1 }),
      !ro && button('Delete', remove, { icon: 'trash', kind: 'danger-soft', disabled: !n }),
    ].filter(Boolean));
    const size = data.entries.reduce((a, e) => a + (e.dir ? 0 : e.size), 0);
    fill(foot, h('span', {}, n ? `${n} selected, ${bytes(sel.reduce((a, e) => a + (e.dir ? 0 : e.size), 0))}` : ''), h('span', {}, `${plural(data.entries.length, 'item')} · ${bytes(size)}${data.truncated ? ' (first 10,000 shown)' : ''}`));
    details(n === 1 ? sel[0] : null);
  }

  let shownFor;
  function details(e) {
    side.classList.toggle('open', !!e);
    if (e?.name === shownFor) return;
    shownFor = e?.name;
    if (!e) { fill(side, h('div', { class: 'card' }, empty('Nothing selected', 'Select one item to see its details.'))); return; }
    const p = join(dir, e.name), k = kind(e);
    fill(side, h('div', { class: 'card' }, k === 'image' && e.size < 3e7 ? h('img', { class: 'hero', src: link([p], true), alt: 'Preview of ' + e.name }) : h('div', { class: 'hero' }, icon(glyph[k], k)),
      h('h3', {}, e.name), h('p', { class: 'muted' }, typeName(e) + (e.dir ? '' : ' · ' + bytes(e.size))),
      h('div', { class: 'inline' }, e.dir ? button('Open', () => open(e), { kind: 'primary' }) : ['image', 'video', 'audio', 'text'].includes(k) && button(k === 'video' || k === 'audio' ? 'Play' : 'View', () => preview(e), { kind: 'primary' }), !e.link && button('Download', () => { location.href = link([p]); })),
      facts([['Location', '/' + [cur.name, ...parts(dir)].join('/')], !e.dir && ['Size', `${e.size.toLocaleString()} bytes`], ['Modified', when(e.mtime)], ['Owner', e.owner], ['Group', e.group], ['Permissions', h('code', {}, e.mode.slice(1))]])));
  }

  async function preview(e) {
    const k = kind(e), src = link([join(dir, e.name)], true);
    if (k === 'image') return dialog(e.name, h('img', { class: 'viewer', src, alt: e.name }), { view: true, wide: true });
    if (k === 'video' || k === 'audio') return dialog(e.name, h(k, { class: 'viewer', src, controls: true, autoplay: true }), { view: true, wide: true });
    if (k === 'text') {
      if (e.size > 1e6) { toast('This file is too large to view. Download it instead.', 'bad'); return; }
      const res = await fetch(src);
      return dialog(e.name, h('pre', { class: 'log' }, res.ok ? await res.text() : 'The file could not be read.'), { view: true, wide: true });
    }
    toast('There is no viewer for this type. Download it instead.', 'bad');
  }

  async function newFolder() {
    const n = input('');
    if (await dialog('New folder', field('Name', n), { ok: 'Create folder', submit: () => post('/files/mkdir', { root, path: dir, name: n.value.trim() }) })) reload();
  }
  async function rename() {
    const e = picked()[0], n = input(e.name);
    if (await dialog('Rename', field('New name', n), { ok: 'Rename', submit: () => post('/files/rename', { root, path: join(dir, e.name), name: n.value.trim() }) })) { chosen.clear(); reload(); }
  }
  async function remove() {
    const n = chosen.size, what = n === 1 ? picked()[0].name : plural(n, 'item'), keep = cur.share.bin.enabled;
    const purge = async () => { const j = await post('/files/delete', { root, paths: pathsOf(), purge: true }); follow(j, reload); };
    if (!keep) return confirm(`Delete ${what} permanently?`, 'This share does not keep deleted files. This cannot be undone.', 'Delete permanently', true, purge);
    if (await confirm(`Delete ${what}?`, `It stays in the hidden .recycle folder of this share for ${plural(cur.share.bin.days, 'day')}.`, 'Delete', true, () => post('/files/delete', { root, paths: pathsOf() }))) { toast('Moved to deleted files'); chosen.clear(); reload(); }
  }

  async function transfer(move) {
    let to = cur.ref, at = dir;
    const list = h('div', { class: 'chooser' }), where = h('b', {});
    const targets = shares.filter((s) => s.online);
    const show = async () => {
      const s = targets.find((x) => 'share:' + x.id === to);
      where.textContent = '/' + [s.name, ...parts(at)].join('/');
      const r = await get(`/files?root=${encodeURIComponent(to)}&path=${encodeURIComponent(at)}`).catch((e) => { toast(e.message, 'bad'); return { entries: [] }; });
      list.replaceChildren(at ? h('button', { type: 'button', onclick: () => { at = parts(at).slice(0, -1).join('/'); show(); } }, icon('up'), 'Parent folder') : '', ...r.entries.filter((e) => e.dir).map((e) => h('button', { type: 'button', onclick: () => { at = join(at, e.name); show(); } }, icon('folder', 'folder'), e.name)));
      if (!list.textContent) list.append(h('p', { class: 'muted' }, 'No folders here.'));
    };
    const pick = h('select', { onchange: () => { to = pick.value; at = ''; show(); } }, targets.map((s) => h('option', { value: 'share:' + s.id, selected: 'share:' + s.id === to }, s.name)));
    show();
    const r = await dialog(`${move ? 'Move' : 'Copy'} ${chosen.size === 1 ? picked()[0].name : plural(chosen.size, 'item')}`, h('div', { class: 'stack' }, field('Share', pick), h('div', {}, 'To ', where), list), { ok: move ? 'Move here' : 'Copy here', submit: () => post('/files/' + (move ? 'move' : 'copy'), { root, paths: pathsOf(), to, toDir: at }) });
    if (!r) return;
    chosen.clear();
    if (r.id) follow(r, reload); else { toast('Moved'); reload(); }
  }

  // ---- uploads ----
  const pickFiles = h('input', { type: 'file', multiple: true, hidden: true, onchange: () => { send([...pickFiles.files].map((f) => [f, f.name])); pickFiles.value = ''; } });
  const pickDir = h('input', { type: 'file', hidden: true, webkitdirectory: true, onchange: () => { send([...pickDir.files].map((f) => [f, f.webkitRelativePath])); pickDir.value = ''; } });
  const up = button('Upload', () => menu(up, [{ label: 'Files', icon: 'file', run: () => pickFiles.click() }, { label: 'Folder', icon: 'folder', run: () => pickDir.click() }]), { icon: 'upload', kind: 'primary' });
  pane.append(pickFiles, pickDir);

  async function send(list) {
    if (!list.length) return;
    const bar = h('i'), text = h('span', {}), abort = new AbortController();
    const box = h('div', { class: 'upload', role: 'status' }, h('div', { class: 'inline between' }, text, h('button', { type: 'button', class: 'link', onclick: () => abort.abort() }, 'Cancel')), h('div', { class: 'meter' }, bar));
    document.body.append(box);
    const total = list.reduce((a, [f]) => a + f.size, 0) || 1;
    let done = 0, ok = 0, all = null;
    const errs = [];
    const leave = (e) => e.preventDefault();
    addEventListener('beforeunload', leave);
    for (const [f, rel] of list) {
      if (abort.signal.aborted) break;
      text.textContent = `Uploading ${rel} (${ok + 1} of ${list.length})`;
      const put = (over) => new Promise((res, rej) => {
        const x = new XMLHttpRequest();
        x.open('PUT', `/api/files/content?root=${encodeURIComponent(root)}&path=${encodeURIComponent(join(dir, rel))}&mtime=${f.lastModified}${over ? '&overwrite=1' : ''}`);
        x.upload.onprogress = (e) => { bar.style.width = (done + e.loaded) / total * 100 + '%'; };
        x.onload = () => { if (x.status === 200) return res(); let m = 'The upload failed.'; try { m = JSON.parse(x.responseText).error; } catch { /* keep default */ } rej(Object.assign(new Error(m), { status: x.status })); };
        x.onerror = () => rej(new Error('The connection was lost.'));
        x.onabort = () => rej(new Error('Cancelled'));
        abort.signal.addEventListener('abort', () => x.abort());
        x.send(f);
      });
      try { await put(false); ok++; } catch (e) {
        if (e.status === 409 && e.message.endsWith('already exists')) {
          if (all === null) all = !!(await confirm(`${rel} already exists`, 'Replace files that have the same name? The old versions are not kept.', 'Replace', true));
          if (all) { try { await put(true); ok++; } catch (e2) { errs.push(`${rel}: ${e2.message}`); } }
        } else if (!abort.signal.aborted) errs.push(`${rel}: ${e.message}`);
      }
      done += f.size;
    }
    removeEventListener('beforeunload', leave);
    box.remove();
    if (errs.length) toast(`${errs.length} not uploaded. ${errs[0]}`, 'bad'); else if (ok) toast(`${plural(ok, 'file')} uploaded`);
    if (ctx.alive()) reload();
  }

  async function dropped(items) {
    const out = [];
    const step = async (en, base) => {
      if (en.isFile) out.push([await new Promise((r, j) => en.file(r, j)), base + en.name]);
      else { const rd = en.createReader(); for (;;) { const b = await new Promise((r, j) => rd.readEntries(r, j)); if (!b.length) break; for (const x of b) await step(x, base + en.name + '/'); } }
    };
    for (const en of items) await step(en, '');
    return out;
  }
  if (!vols) {
    pane.addEventListener('dragover', (e) => { if (e.dataTransfer.types.includes('Files')) { e.preventDefault(); pane.classList.add('drop'); } });
    pane.addEventListener('dragleave', (e) => { if (!pane.contains(e.relatedTarget)) pane.classList.remove('drop'); });
    pane.addEventListener('drop', (e) => { e.preventDefault(); pane.classList.remove('drop'); const es = [...e.dataTransfer.items].map((i) => i.webkitGetAsEntry()).filter(Boolean); guard(async () => send(await dropped(es))); });
  }
  await reload();
}
