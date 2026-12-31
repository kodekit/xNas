import { h, icon, get, post, card, button, confirm, empty, notice, toast, bytes, ago, when, table, cell, guard, plural, fill, add } from '../lib.js';

export default async function (ctx) {
  const [id, ...at] = ctx.path, { shares } = await get('/shares');
  if (!ctx.alive()) return;
  const share = shares.find((s) => s.id === id), url = (p) => '/deleted/' + [id, ...p].map(encodeURIComponent).join('/');
  if (!share) return ctx.go('/files', true);
  add(ctx.root, ctx.head('Deleted files', `Kept in the hidden folder .recycle of ${share.name}`, button('Back to files', () => ctx.go('/files/' + id), { icon: 'folder' })));
  if (!share.online) { add(ctx.root, card('', {}, empty('This share is offline'))); return; }
  const body = h('div', { class: 'stack' }), chosen = new Set();
  if (at.length) add(ctx.root, h('nav', { class: 'crumbs', 'aria-label': 'Folder' }, h('a', { href: url([]) }, 'Deleted files'), at.slice(1).map((p, i) => [h('span', {}, '/'), h('a', { href: url(at.slice(0, i + 2)) }, p)])));
  add(ctx.root, body);
  const load = async () => {
    const r = await get(`/bin/${id}?path=${encodeURIComponent(at.join('/'))}`);
    if (!ctx.alive()) return;
    chosen.clear();
    const bar = h('div', { class: 'inline' }), boxes = [];
    const sync = () => {
      all.checked = chosen.size > 0 && chosen.size === boxes.length;
      fill(bar, h('span', { class: 'muted' }, chosen.size ? `${chosen.size} selected` : `${plural(r.count, 'item')}, ${bytes(r.size)}`),
        button('Restore', (e) => restore([...chosen], e.currentTarget), { kind: 'primary', disabled: !chosen.size }),
        button('Delete permanently', async () => { if (await confirm(`Delete ${plural(chosen.size, 'item')} permanently?`, 'This cannot be undone.', 'Delete permanently', true, () => post(`/bin/${id}/purge`, { items: [...chosen] }))) load(); }, { kind: 'danger-soft', disabled: !chosen.size }));
    };
    const all = h('input', { type: 'checkbox', 'aria-label': 'Select all', onchange: () => { boxes.forEach((b) => { b.checked = all.checked; b.checked ? chosen.add(b.value) : chosen.delete(b.value); }); sync(); } });
    const rows = r.items.map((i) => {
      const b = h('input', { type: 'checkbox', value: i.id, 'aria-label': 'Select ' + i.path, onchange: () => { b.checked ? chosen.add(i.id) : chosen.delete(i.id); sync(); } });
      boxes.push(b);
      const n = i.path.split('/'), name = n.pop();
      return h('tr', {}, h('td', { class: 'pick' }, b), cell('Name', h('span', { class: 'fname' }, icon(i.dir ? 'folder' : 'file', i.dir ? 'folder' : ''), h('span', {}, i.dir ? h('a', { href: url(i.id.split('/')) }, h('b', {}, name)) : h('b', {}, name), h('small', {}, n.length ? 'from ' + n.join('/') : 'from the top folder')))), cell('Size', bytes(i.size)), cell('Deleted by', i.by), cell('Deleted', h('span', { title: when(i.deleted) }, ago(i.deleted))));
    });
    sync();
    const t = table(['', 'Name', 'Size', 'Deleted by', 'Deleted'], rows);
    t.querySelector('th').replaceChildren(all);
    t.querySelector('th').className = 'pick';
    fill(body, !r.policy.enabled && notice('warn', 'This share does not keep deleted files. New deletions are permanent.'),
      card('', {}, r.items.length ? [h('div', { class: 'bar' }, bar), t] : empty('No deleted files')),
      h('p', { class: 'muted' }, `Files are removed for good ${plural(r.policy.days, 'day')} after they were deleted${r.policy.maxGB ? `, or earlier when they take more than ${r.policy.maxGB} GB` : ''}. Change this under Shares, Edit. Files deleted over NFS never arrive here.`));
  };
  const restore = (items, btn) => guard(async () => {
    const r = await post(`/bin/${id}/restore`, { items });
    toast(r.failed.length ? `${r.restored} restored. Not restored: ${r.failed.join('; ')}` : `${plural(r.restored, 'item')} restored`, r.failed.length ? 'bad' : 'ok');
    load();
  }, btn);
  await load();
}
