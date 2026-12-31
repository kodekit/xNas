import { h, icon, get, post, del, card, status, meter, bytes, button, iconButton, menu, dialog, confirm, field, input, select, radios, notice, empty, facts, guard, toast, badge, when, plural, fill, add } from '../lib.js';
import { follow } from '../jobs.js';
import { diskTone, diskWord, roleWord, health } from './dashboard.js';

export default async function (ctx) {
  const body = h('div', { class: 'stack' });
  const load = async () => {
    const r = await get('/disks');
    if (!ctx.alive()) return;
    const fresh = r.devices.filter((d) => !d.diskIds?.length);
    fill(body,
      card('Your disks', { note: r.disks.length ? plural(r.disks.length, 'disk') : '' },
        r.disks.length ? h('div', { class: 'tiles' }, r.disks.map((d) => tile(d, load))) : empty('No disks are set up', 'Choose an attached device below. Each disk stays independent unless you create a pool.')),
      card('Attached devices', { note: 'Not used by xNas' },
        fresh.length ? h('div', { class: 'rows' }, fresh.map((d) => device(d, load))) : empty('Every attached device is in use')));
  };
  add(ctx.root, ctx.head('Disks', 'Disks are recognised by their identity, never by a name such as sda', button('Rescan', (e) => guard(load, e.currentTarget), { icon: 'sync' })), body);
  await load();
  ctx.every(8000, () => { if (!document.querySelector('dialog, .menu')) load().catch(() => {}); });
}

function tile(d, load) {
  const s = d.status;
  const act = (path, ok) => guard(async () => { await post(`/disks/${d.id}/${path}`); toast(ok); await load(); });
  const more = iconButton('more', 'Actions for ' + d.name, () => menu(more, [
    s.mounted && { label: 'Detach safely', run: async () => { if (await confirm(`Detach ${d.name}?`, d.shares.length ? `These shares go offline: ${d.shares.join(', ')}.` : 'The disk is unmounted so you can remove it.', 'Detach', false, () => post(`/disks/${d.id}/detach`))) { toast(d.name + ' can be removed now'); load(); } } },
    !s.mounted && s.state === 'ok' && { label: 'Attach', run: () => act('attach', d.name + ' is online') },
    s.state === 'mismatch' && { label: 'Review the difference', run: () => review(d, load) },
    !d.shares.length && !d.pool && !d.array && { label: 'Change role', run: () => role(d, load) },
    { label: 'Details', run: () => dialog(d.name, facts([['Mounted at', d.mount], ['Filesystem', d.fstype], ['Filesystem UUID', d.uuid], ['Partition UUID', d.partuuid], ['Model', d.model], ['Serial', d.serial], ['WWN', d.wwn], ['Current device', s.path], ['Hours on', d.smart?.hours], ['Reallocated sectors', d.smart?.realloc], ['Added', when(d.created)]]), { view: true }) },
    !s.mounted && '-',
    !s.mounted && { label: 'Remove from xNas', danger: true, run: async () => { if (await confirm(`Remove ${d.name} from xNas?`, 'Only the saved settings are removed. Files on the disk are not touched, and you can add the disk again later.', 'Remove', true, () => del('/disks/' + d.id))) load(); } },
  ]));
  return h('article', { class: 'tile' },
    h('div', { class: 'tile-head' }, h('span', { class: 'glyph' }, icon(d.role === 'parity' ? 'shield' : 'disk')), h('div', {}, h('h3', {}, d.name), h('small', {}, [d.model || 'Disk', bytes(d.size)].join(' · '))), more),
    h('div', { class: 'inline' }, status(diskWord(d), diskTone(d)), badge(roleWord[d.role]), badge(d.fstype)),
    s.mounted ? h('div', { class: 'use' }, meter(s.used, s.total), h('small', {}, `${bytes(s.used)} used, ${bytes(s.free)} free`)) : h('p', { class: 'muted' }, s.reason),
    h('div', { class: 'tile-foot' }, health(d.smart), d.smart?.temp ? h('span', { class: 'muted' }, d.smart.temp + ' °C') : null, h('span', { class: 'spacer' }), h('small', {}, d.pool ? 'Pool ' + d.pool : d.array ? 'Protects ' + d.array : d.shares.length ? plural(d.shares.length, 'share') : 'No shares')));
}

function flat(d) { return [d, ...(d.children || []).flatMap(flat)]; }

function device(d, load) {
  const usable = flat(d).filter((n) => (n.fstype === 'ext4' || n.fstype === 'btrfs') && n.uuid && !n.mountpoints?.length);
  const content = flat(d).filter((n) => n.fstype).map((n) => `${n.name}: ${n.fstype}${n.label ? ` “${n.label}”` : ''}`);
  return h('div', { class: 'row device' }, h('span', { class: 'glyph' }, icon('disk')),
    h('div', { class: 'grow' }, h('b', {}, d.model || d.name), h('small', {}, [d.name, bytes(d.size), d.serial && 'serial ' + d.serial, d.tran].filter(Boolean).join(' · ')),
      h('small', {}, d.blockers?.length ? 'Not available: ' + d.blockers.join('; ') : content.length ? 'Contains ' + content.join(', ') : 'Empty')),
    usable.length && !d.blockers?.some((b) => b.includes('mounted at')) ? button('Use existing files', () => adopt(usable, load)) : null,
    button('Set up', () => format(d, load), { kind: 'primary', disabled: d.blockers?.length > 0, title: d.blockers?.join('; ') }));
}

async function adopt(nodes, load) {
  const pick = select(nodes.map((n) => [n.uuid, `${n.name} · ${n.fstype} · ${bytes(n.size)}${n.label ? ' · ' + n.label : ''}`]));
  const name = input(nodes[0].label || '', { placeholder: 'Archive' });
  if (await dialog('Use existing files', h('div', { class: 'stack' }, h('p', {}, 'The disk is mounted as it is. Nothing is erased. You can then share folders that already exist on it.'), field('Filesystem', pick), field('Name', name)), { ok: 'Add disk', submit: () => post('/disks/adopt', { uuid: pick.value, name: name.value.trim() }) })) { toast('Disk added'); load(); }
}

async function format(d, load) {
  const v = { role: 'standalone', fstype: 'ext4' };
  const name = input('', { placeholder: 'Media' });
  const typed = input('', { placeholder: d.confirm });
  const old = flat(d).filter((n) => n.fstype);
  const r = await dialog('Set up ' + (d.model || d.name), h('div', { class: 'stack' },
    facts([['Device', `${d.name} · ${bytes(d.size)}`], ['Model', d.model], ['Serial', d.serial], ['Contains now', old.length ? old.map((n) => `${n.name} (${n.fstype}${n.label ? ', ' + n.label : ''})`).join(', ') : 'No known filesystem']]),
    field('Name', name),
    h('div', { class: 'field' }, h('span', { class: 'legend' }, 'How will you use it?'), radios('role', [['standalone', 'Independent disk', 'Share folders directly from this disk. No pool is created.'], ['data', 'Data disk for a pool', 'Combined with other disks through mergerfs.'], ['parity', 'Parity disk', 'Dedicated to SnapRAID. It never holds your files.']], v.role, (x) => { v.role = x; })),
    h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Filesystem'), radios('fs', [['ext4', 'ext4', 'Simple and proven. A good default.'], ['btrfs', 'Btrfs', 'Checksums for data. Needed for parity above 16 TB.']], v.fstype, (x) => { v.fstype = x; })),
    notice('bad', h('b', {}, `Everything on ${d.name} will be erased.`), ' This cannot be undone.'),
    field(`Type ${d.confirm} to confirm`, typed)), {
    ok: 'Erase and set up', danger: true, wide: true, valid: () => typed.value === d.confirm && name.value.trim() !== '',
    submit: () => post('/disks/format', { path: d.path, print: d.print, confirm: typed.value, fstype: v.fstype, role: v.role, name: name.value.trim() }),
  });
  if (r?.id) follow(r, load);
}

async function review(d, load) {
  if (await confirm(`Is this really ${d.name}?`, [notice('warn', `The filesystem matches, but the hardware does not: ${d.status.reason}.`), 'This is normal after moving the drive to another enclosure or adapter. If you did not do that, a clone or a different drive may be attached. Its shares stay offline until you accept it.'], 'Accept this hardware', false, () => post(`/disks/${d.id}/accept`))) load();
}

async function role(d, load) {
  let v = d.role;
  if (await dialog('Change role of ' + d.name, radios('role', [['standalone', 'Independent disk'], ['data', 'Data disk for a pool'], ['parity', 'Parity disk']], v, (x) => { v = x; }), { submit: () => post(`/disks/${d.id}/role`, { role: v }) })) load();
}
