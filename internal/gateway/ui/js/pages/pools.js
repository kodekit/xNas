import { h, icon, get, post, put, del, card, status, meter, bytes, button, iconButton, menu, dialog, confirm, field, input, select, check, notice, empty, facts, guard, toast, ago, schedule, scheduleText, plural, fill, add } from '../lib.js';
import { follow } from '../jobs.js';

export default async function (ctx) {
  const body = h('div', { class: 'stack' });
  const createBtn = button('Create pool', () => create(state, load), { icon: 'plus', kind: 'primary' });
  let state;
  const load = async () => {
    state = await get('/pools');
    if (!ctx.alive()) return;
    createBtn.disabled = !state.mergerfs;
    fill(body,
      !state.mergerfs && notice('warn', 'mergerfs is not installed. Run ', h('code', {}, 'sudo apt install mergerfs snapraid'), ' to use pools.'),
      ...(state.pools.length ? state.pools.map((p) => pool(p, state, load)) : [card('', {}, empty('No pools', 'A pool shows several data disks as one folder tree. It is optional: independent disks work without one. Set up disks with the pool data role first.', h('a', { class: 'btn', href: '/disks' }, 'Go to disks')))]));
  };
  add(ctx.root, ctx.head('Pools and parity', 'mergerfs combines disks. SnapRAID protects them. They are configured separately.', createBtn), body);
  await load();
  ctx.every(8000, () => { if (!document.querySelector('dialog, .menu')) load().catch(() => {}); });
}

function pool(p, st, load) {
  const a = p.array, name = (id) => st.disks.find((d) => d.id === id)?.name || id;
  const run = (op, force = false) => guard(async () => follow(await post(`/arrays/${a.id}/run`, { op, force }), load).then(load));
  const more = iconButton('more', 'Actions for ' + p.name, () => menu(more, [
    { label: 'Add a data disk', run: () => grow(p, st, load) },
    p.status.mounted ? { label: 'Detach', run: async () => { if (await confirm(`Detach pool ${p.name}?`, p.shares.length ? `These shares go offline: ${p.shares.join(', ')}.` : 'The pool is unmounted.', 'Detach', false, () => post(`/pools/${p.id}/detach`))) load(); } } : { label: 'Attach', run: () => guard(async () => { await post(`/pools/${p.id}/attach`); load(); }) },
    '-', { label: 'Delete pool', danger: true, run: async () => { if (await confirm(`Delete pool ${p.name}?`, 'The pool and its parity settings are removed. Files stay on the individual disks.', 'Delete pool', true, () => del('/pools/' + p.id))) load(); } },
  ]));
  return card(p.name, { note: `${plural(p.disks.length, 'data disk')}${a ? ` + ${plural(a.parity.length, 'parity disk')}` : ''}`, actions: [status(p.status.mounted ? 'Online' : p.detached ? 'Detached' : 'Offline', p.status.mounted ? 'ok' : p.detached ? 'off' : 'bad'), more] },
    h('div', { class: 'split' },
      h('div', { class: 'stack' }, p.status.mounted ? h('div', { class: 'use big' }, meter(p.used, p.total), h('small', {}, `${bytes(p.used)} used of ${bytes(p.total)}, ${bytes(p.free)} free`)) : notice('bad', `Offline: ${p.status.reason}.`),
        facts([['Folder', h('code', {}, p.mount)], ['Data disks', p.disks.map(name).join(', ')], ['Shares', p.shares.join(', ') || 'None'], ['New files go to', 'the disk with the most free space']])),
      a ? h('div', { class: 'stack' }, h('h3', {}, 'Parity protection'),
        facts([['Parity disks', a.parity.map(name).join(', ')], ['Last sync', ago(a.lastSync)], ['Last scrub', ago(a.lastScrub)], ['Sync schedule', scheduleText(a.syncAt)], ['Scrub schedule', scheduleText(a.scrubAt)]]),
        a.lastProblem && notice('bad', a.lastProblem),
        h('p', { class: 'muted' }, 'Files changed since the last sync are not protected yet. Parity is not a backup.'),
        h('div', { class: 'inline' }, button('Sync now', () => run('sync'), { kind: 'primary', disabled: p.busy }), button('Scrub', () => run('scrub'), { disabled: p.busy }), button('Status', () => run('status'), { disabled: p.busy }), button('Settings', () => edit(a, load)),
          a.lastProblem.includes('removed') && button('Sync anyway', async () => { if (await confirm('Sync despite the removed files?', 'After this sync the removed files can no longer be recovered from parity.', 'Sync anyway')) run('sync', true); }, { kind: 'danger-soft' })),
        h('small', { class: 'muted' }, 'To recover a failed disk, use ', h('code', {}, `sudo snapraid -c /etc/xnas/snapraid/${a.id}.conf fix`), ' in a terminal. xNas never starts a recovery by itself.')) :
        notice('warn', 'This pool has no parity. If a disk fails, the files on that disk are lost.')));
}

async function create(st, load) {
  const mk = (role) => st.disks.filter((d) => d.role === role && d.status.mounted && !d.pool && !d.array).map((d) => ({ d, el: check(`${d.name} · ${bytes(d.size)}`, false, () => count()) }));
  const data = mk('data'), par = mk('parity'), name = input('', { placeholder: 'Storage' }), sum = h('p', { class: 'muted' });
  const on = (l) => l.filter((x) => x.el.input.checked).map((x) => x.d.id);
  const count = () => { const a = on(data).length, b = on(par).length; sum.textContent = `${a} data + ${b} parity = ${a + b} physical disks`; };
  count();
  if (await dialog('Create pool', h('div', { class: 'stack' }, field('Name', name),
    h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Data disks'), data.length ? data.map((x) => x.el) : h('p', { class: 'muted' }, 'None available. Set up a disk with the pool data role first.')),
    h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Parity disks (optional, one per four data disks)'), par.length ? par.map((x) => x.el) : h('p', { class: 'muted' }, 'None available. A parity disk must be at least as large as the largest data disk.')),
    sum), { ok: 'Create pool', submit: () => post('/pools', { name: name.value.trim(), data: on(data), parity: on(par) }) })) { toast('Pool created'); load(); }
}

async function grow(p, st, load) {
  const free = st.disks.filter((d) => d.role === 'data' && d.status.mounted && !d.pool);
  if (!free.length) { toast('Set up a disk with the pool data role first.', 'bad'); return; }
  const s = select(free.map((d) => [d.id, `${d.name} · ${bytes(d.size)}`]));
  if (await dialog('Add a data disk to ' + p.name, h('div', { class: 'stack' }, field('Disk', s), h('p', { class: 'muted' }, 'The pool goes offline for a moment. Run a parity sync afterwards.')), { ok: 'Add disk', submit: () => post(`/pools/${p.id}/grow`, { disk: s.value }) })) load();
}

async function edit(a, load) {
  const sy = schedule(a.syncAt), sc = schedule(a.scrubAt), max = input(a.maxRemoved, { type: 'number', min: 0 });
  if (await dialog('Parity settings', h('div', { class: 'stack' }, h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Sync'), sy), h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Scrub'), sc), field('Stop a sync when more files were removed than', max, 'Protects you from making an accidental deletion permanent.')), { submit: () => put('/arrays/' + a.id, { syncAt: sy.get(), scrubAt: sc.get(), maxRemoved: +max.value }) })) load();
}
