import { h, icon, get, post, put, del, card, status, button, iconButton, menu, dialog, confirm, field, input, select, check, notice, empty, toast, badge, copyable, guard, bytes, table, cell, actions, fill, add } from '../lib.js';
import { follow } from '../jobs.js';

export default async function (ctx) {
  const body = h('div', { class: 'stack' });
  let r, st;
  const load = async () => {
    [r, st] = await Promise.all([get('/shares'), get('/pools')]);
    if (!ctx.alive()) return;
    fill(body,
      ...Object.entries(r.errors || {}).map(([k, e]) => notice('bad', `${k}: ${e}`)),
      card('', {}, r.shares.length ? table(['Share', 'Stored on', 'Access', 'Connect', 'Status', ''], r.shares.map(row)) :
        empty('No shares yet', 'Create a share to open a folder to computers on your network.', button('Create share', () => edit(null), { kind: 'primary' }))),
      r.shares.some((s) => s.nfs) && h('p', { class: 'muted' }, `Files written over NFS belong to the account xnas-share (uid ${r.uid}, gid ${r.gid}). Use these numbers for containers that write to shares.`));
  };
  const addr = location.hostname;
  const row = (s) => {
    const more = iconButton('more', 'Actions for ' + s.name, () => menu(more, [
      { label: 'Open files', run: () => ctx.go('/files/' + s.id) }, s.online && { label: 'Deleted files', run: () => ctx.go('/deleted/' + s.id) }, { label: 'Edit', run: () => edit(s) },
      { label: 'Repair permissions', run: async () => { if (await confirm('Repair permissions on ' + s.name + '?', 'Every file in the share becomes readable and writable for its users. Use this for folders that existed before xNas.', 'Repair', false)) guard(async () => follow(await post(`/shares/${s.id}/permissions`))); } },
      '-', { label: 'Stop sharing', danger: true, run: async () => { if (await confirm(`Stop sharing ${s.name}?`, ['Network access ends at once. The files stay on the disk in:', h('code', {}, s.path)], 'Stop sharing', true, () => del('/shares/' + s.id))) load(); } },
    ]));
    return h('tr', {}, cell('Share', h('a', { href: '/files/' + s.id }, h('b', {}, s.name)), s.desc && h('small', {}, s.desc)),
      cell('Stored on', s.where),
      cell('Access', h('div', {}, s.smb && h('div', {}, badge('SMB'), ' ', s.users.map((u) => u.name + (u.write ? '' : ' (read)')).join(', ')), s.nfs && h('div', {}, badge('NFS'), ' ', s.clients.map((c) => c.net + (c.write ? '' : ' (read)')).join(', ')), !s.smb && !s.nfs && h('span', { class: 'muted' }, 'Local only'))),
      cell('Connect', h('div', {}, s.smb && copyable(`smb://${addr}/${encodeURIComponent(s.name)}`), s.nfs && copyable(`${addr}:${s.path}`))),
      cell('Status', status(s.online ? 'Online' : 'Offline', s.online ? 'ok' : 'bad')), actions(more));
  };
  const edit = async (s) => {
    const { users } = await get('/users');
    const stores = [...st.disks.filter((d) => d.role === 'standalone' && d.status.mounted).map((d) => [d.id, `${d.name} · ${bytes(d.status.free)} free`]), ...st.pools.filter((p) => p.status.mounted).map((p) => [p.id, `Pool ${p.name} · ${bytes(p.free)} free`])];
    if (!s && !stores.length) { await dialog('Set up storage first', h('p', {}, 'A share needs an online disk or pool.'), { view: true }); return ctx.go('/disks'); }
    const name = input(s?.name || '', { placeholder: 'Photos' }), desc = input(s?.desc || ''), where = select(stores), dir = select([['', 'Create a new folder']]);
    const folders = async () => { const l = await get(`/storage/${where.value}/folders`).catch(() => []); dir.replaceChildren(h('option', { value: '' }, 'Create a new folder'), ...l.map((f) => h('option', { value: f }, 'Existing folder: ' + f))); };
    if (!s) { where.addEventListener('change', folders); folders(); }
    const rights = users.map((u) => { const cur = s?.users.find((x) => x.name === u.name); return { name: u.name, el: select([['', 'No access'], ['r', 'Read only'], ['w', 'Read and write']], cur ? (cur.write ? 'w' : 'r') : '', { 'aria-label': 'Access for ' + u.name }) }; });
    const clients = h('textarea', { rows: 3, spellcheck: false, placeholder: '192.168.1.0/24\n192.168.1.20 ro' }, (s?.clients || []).map((c) => c.net + (c.write ? '' : ' ro')).join('\n'));
    const smbBox = h('div', { class: 'sub' }, users.length ? rights.map((x) => h('div', { class: 'inline between' }, h('span', {}, x.name), x.el)) : h('p', { class: 'muted' }, 'No users yet. ', h('a', { href: '/users', onclick: () => document.querySelector('dialog')?.close() }, 'Add a user first.')));
    const nfsBox = h('div', { class: 'sub stack' }, field('Allowed addresses', clients, 'One address or network per line. Add “ro” for read only.'), notice('warn', 'NFS trusts the client address, not a password. Files deleted over NFS are gone at once.'));
    const b = s?.bin || { enabled: true, days: 30, maxGB: 50, exclude: ['*.tmp', '~$*', '.DS_Store', '._*'] };
    const days = input(b.days, { type: 'number', min: 1, max: 3650 }), max = input(b.maxGB, { type: 'number', min: 0 }), ex = input((b.exclude || []).join(', '));
    const binBox = h('div', { class: 'sub stack' }, h('div', { class: 'cols' }, field('Remove after (days)', days), field('Size limit (GB)', max, '0 means no limit.')), field('Never keep', ex, 'File patterns, separated by commas.'));
    const tog = (label, on, box, hint) => { const c = check(label, on, (v) => { box.hidden = !v; }, hint); box.hidden = !on; return c; };
    const smb = tog('SMB', s ? s.smb : true, smbBox, 'For macOS, Windows, Linux and phones'), nfs = tog('NFS', !!s?.nfs, nfsBox, 'For Linux servers and media players'), bin = tog('Keep deleted files', b.enabled, binBox, 'In the hidden folder .recycle inside this share');
    const ok = await dialog(s ? 'Edit ' + s.name : 'Create share', h('div', { class: 'stack' }, field('Name', name), field('Description', desc),
      !s && h('div', { class: 'cols' }, field('Store on', where), field('Folder', dir)), smb, smbBox, nfs, nfsBox, bin, binBox), {
      wide: true, ok: s ? 'Save' : 'Create share', submit: () => {
        const v = {
          name: name.value.trim(), desc: desc.value.trim(), backing: s?.backing || where.value, dir: s ? '' : dir.value, id: '',
          smb: smb.input.checked, users: rights.filter((x) => x.el.value).map((x) => ({ name: x.name, write: x.el.value === 'w' })),
          nfs: nfs.input.checked, clients: clients.value.split('\n').map((l) => l.trim()).filter(Boolean).map((l) => { const [net, m] = l.split(/\s+/); return { net, write: m !== 'ro' }; }),
          bin: { enabled: bin.input.checked, days: +days.value, maxGB: +max.value, exclude: ex.value.split(',').map((x) => x.trim()).filter(Boolean) },
        };
        return s ? put('/shares/' + s.id, v) : post('/shares', v);
      },
    });
    if (ok) { toast(s ? 'Share saved' : 'Share created'); load(); }
  };
  add(ctx.root, ctx.head('Shares', 'Folders that other computers can open', button('Create share', (e) => guard(() => edit(null), e.currentTarget), { icon: 'plus', kind: 'primary' })), body);
  await load();
}
