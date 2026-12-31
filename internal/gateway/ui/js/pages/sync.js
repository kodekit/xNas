import { h, get, post, put, del, card, status, button, iconButton, menu, dialog, confirm, field, input, select, radios, notice, empty, toast, guard, ago, isZero, schedule, scheduleText, table, cell, actions, copyable, badge, fill, add } from '../lib.js';
import { follow } from '../jobs.js';

export default async function (ctx) {
  const body = h('div', { class: 'stack' });
  let r, shares;
  const load = async () => {
    [r, { shares }] = await Promise.all([get('/tasks'), get('/shares')]);
    if (!ctx.alive()) return;
    fill(body,
      card('Tasks', {}, r.tasks.length ? table(['Task', 'From', 'To', 'Schedule', 'Last run', ''], r.tasks.map(row)) : empty('No sync tasks', 'Copy a share to another disk, another server or a cloud service on a schedule.')),
      h('div', { class: 'split' },
        card('Cloud remotes', { note: 'rclone' }, r.rclone ? h('div', { class: 'stack' }, r.remotes.length ? h('div', { class: 'inline' }, r.remotes.map((x) => badge(x))) : h('p', { class: 'muted' }, 'No remotes yet. Create one with “rclone config” on any computer, then paste the file here.'), h('div', {}, button(r.remotes.length ? 'Replace configuration' : 'Add configuration', remotes))) : h('p', { class: 'muted' }, 'rclone is not installed. Run ', h('code', {}, 'sudo apt install rclone'), '.')),
        card('SSH key', { note: 'rsync to other servers' }, r.sshKey ? h('div', { class: 'stack' }, h('p', { class: 'muted' }, 'Add this line to ~/.ssh/authorized_keys on the other server.'), copyable(r.sshKey)) : h('div', { class: 'stack' }, h('p', { class: 'muted' }, 'rsync signs in to other servers with a key.'), h('div', {}, button('Create key', (e) => guard(async () => { await post('/sshkey'); load(); }, e.currentTarget)))))));
  };
  const end = (e) => e.share ? (shares.find((s) => s.id === e.share)?.name || '?') + (e.path ? '/' + e.path : '') : `${e.remote}:${e.path}`;
  const row = (t) => {
    const run = (dry) => guard(async () => follow(await post(`/tasks/${t.id}/run`, { dry }), load));
    const more = iconButton('more', 'Actions for ' + t.name, () => menu(more, [{ label: 'Preview changes', run: () => run(true) }, { label: 'Edit', run: () => edit(t) }, '-', { label: 'Delete task', danger: true, run: async () => { if (await confirm(`Delete task ${t.name}?`, 'Files that were already copied stay in place.', 'Delete task', true, () => del('/tasks/' + t.id))) load(); } }]));
    return h('tr', {}, cell('Task', h('b', {}, t.name), h('small', {}, `${t.tool} · ${t.mirror ? 'mirror' : 'copy'}`)), cell('From', end(t.src)), cell('To', end(t.dst)), cell('Schedule', scheduleText(t.schedule)),
      cell('Last run', isZero(t.lastRun) ? h('span', { class: 'muted' }, 'Never') : status(ago(t.lastRun), t.lastOK ? 'ok' : 'bad'), !isZero(t.lastRun) && !t.lastOK && h('small', {}, t.lastDetail)), actions(button('Run', () => run(false)), more));
  };
  const edit = async (t) => {
    if (!shares.length) { toast('Create a share first.', 'bad'); return; }
    const v = { tool: t?.tool || 'rsync', mirror: !!t?.mirror };
    const name = input(t?.name || '', { placeholder: 'Photos to backup disk' }), when = schedule(t?.schedule);
    const side = (label, e) => {
      const kind = select([['share', 'Share on this server'], ['remote', 'Remote']], e && !e.share ? 'remote' : 'share', { 'aria-label': label + ' type' }), sh = select(shares.map((s) => [s.id, s.name]), e?.share || shares[0].id, { 'aria-label': 'Share' }), host = input(e?.remote || '', { 'aria-label': 'Remote' }), path = input(e?.path || '', { 'aria-label': 'Folder' });
      const show = () => { const s = kind.value === 'share'; sh.hidden = !s; host.hidden = s; host.placeholder = v.tool === 'rsync' ? 'user@host' : r.remotes[0] || 'remote name'; path.placeholder = s ? 'Folder (optional)' : v.tool === 'rsync' ? '/absolute/path' : 'bucket/folder'; };
      kind.addEventListener('change', show); show();
      return { show, el: h('div', { class: 'field' }, h('span', { class: 'legend' }, label), h('div', { class: 'inline' }, kind, sh, host, path)), get: () => kind.value === 'share' ? { share: sh.value, path: path.value.trim(), remote: '' } : { share: '', path: path.value.trim(), remote: host.value.trim() } };
    };
    const a = side('From', t?.src), b = side('To', t?.dst);
    if (await dialog(t ? 'Edit task' : 'New task', h('div', { class: 'stack' }, field('Name', name),
      h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Tool'), radios('tool', [['rsync', 'rsync', 'Between disks, or to a server over SSH'], ['rclone', 'rclone', 'To and from cloud services']], v.tool, (x) => { v.tool = x; a.show(); b.show(); })), a.el, b.el,
      h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Mode'), radios('mode', [['copy', 'Copy', 'Adds and updates files. Never deletes.'], ['mirror', 'Mirror', 'Also deletes files in the destination that are gone from the source.']], v.mirror ? 'mirror' : 'copy', (x) => { v.mirror = x === 'mirror'; })),
      h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Schedule'), when), notice('warn', 'Run “Preview changes” before the first mirror to see what would be deleted.')), {
      wide: true, ok: t ? 'Save' : 'Create task', submit: () => { const d = { name: name.value.trim(), tool: v.tool, mirror: v.mirror, src: a.get(), dst: b.get(), schedule: when.get() }; return t ? put('/tasks/' + t.id, d) : post('/tasks', d); },
    })) { toast('Task saved'); load(); }
  };
  const remotes = async () => {
    const c = h('textarea', { rows: 10, spellcheck: false, placeholder: '[gdrive]\ntype = drive\n…' });
    if (await dialog('rclone configuration', h('div', { class: 'stack' }, field('Contents of rclone.conf', c, 'This replaces the stored file. It holds access tokens, so xNas never shows it again.')), { submit: () => put('/rclone', { config: c.value }), wide: true })) load();
  };
  add(ctx.root, ctx.head('Sync tasks', 'Copies that run on a schedule', button('New task', () => edit(null), { icon: 'plus', kind: 'primary' })), body);
  await load();
}
