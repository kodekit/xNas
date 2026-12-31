import { h, get, card, status, meter, spark, bytes, duration, plural, empty, facts, notice, table, cell, fill, add } from '../lib.js';
import { jobRow } from '../jobs.js';

export const diskTone = (d) => d.status.mounted ? 'ok' : d.detached ? 'off' : 'bad';
export const diskWord = (d) => d.status.mounted ? 'Online' : d.detached ? 'Detached' : ({ missing: 'Missing', mismatch: 'Needs review', conflict: 'Duplicate' })[d.status.state] || 'Not mounted';
export const roleWord = { standalone: 'Independent', data: 'Pool data', parity: 'Parity' };

export default async function (ctx) {
  const body = h('div', { class: 'grid' });
  const draw = async () => {
    const o = await get('/overview');
    if (!ctx.alive()) return;
    const last = o.history.at(-1) || { cpu: 0, rx: 0, tx: 0 };
    const col = (k) => o.history.map((s) => s[k]);
    const kpi = (label, value, sub, sp) => h('section', { class: 'card kpi' }, h('span', { class: 'label' }, label), h('strong', {}, value), h('small', {}, sub), sp);
    fill(body,
      h('div', { class: 'kpis' },
        kpi('Processor', Math.round(last.cpu) + '%', plural(o.cores, 'core'), spark(col('cpu'), 100)),
        kpi('Memory', bytes(o.memUsed), 'of ' + bytes(o.memTotal), spark(col('mem'), 100, 'green')),
        kpi('Download', bytes(last.rx) + '/s', 'received by the server', spark(col('rx'), 1e5)),
        kpi('Upload', bytes(last.tx) + '/s', 'sent by the server', spark(col('tx'), 1e5, 'violet'))),
      ...(o.alerts.length ? [h('div', { class: 'stack span' }, o.alerts.slice(0, 4).map((a) => notice(a.level === 'error' ? 'bad' : 'warn', a.text + ' ', h('a', { href: '/' + a.page }, 'Review'))))] : []),
      card('Storage', { class: 'wide', actions: h('a', { href: '/disks' }, 'Manage disks') },
        o.disks.length ? table(['Disk', 'Used', 'Temperature', 'Health', 'Status'], o.disks.map((d) => h('tr', {},
          cell('Disk', h('b', {}, d.name), h('small', {}, `${roleWord[d.role]} · ${d.model || d.fstype}`)),
          cell('Used', d.status.mounted ? h('div', { class: 'use' }, meter(d.status.used, d.status.total), h('small', {}, `${bytes(d.status.used)} of ${bytes(d.status.total)}`)) : '–'),
          cell('Temperature', d.smart?.temp ? d.smart.temp + ' °C' : '–'),
          cell('Health', health(d.smart)),
          cell('Status', status(diskWord(d), diskTone(d)))))) :
          empty('No disks yet', 'Prepare a disk to start sharing files.', h('a', { class: 'btn primary', href: '/disks' }, 'Add a disk'))),
      card('Services', { actions: h('a', { href: '/settings' }, 'Manage') }, h('div', { class: 'rows' },
        o.services.map((s) => h('div', { class: 'row' }, h('b', {}, s.name), status({ running: 'Running', stopped: 'Stopped', missing: 'Not installed' }[s.state], s.state === 'running' ? 'ok' : 'off'))),
        o.pools.map((p) => h('div', { class: 'row' }, h('b', {}, 'Pool ' + p.name), status(p.status.mounted ? `${bytes(p.free)} free` : p.detached ? 'Detached' : 'Offline', p.status.mounted ? 'ok' : p.detached ? 'off' : 'bad'))))),
      card('Shares', { actions: h('a', { href: '/shares' }, 'Manage') }, o.shares.length ? h('div', { class: 'rows' }, o.shares.slice(0, 7).map((s) => h('a', { class: 'row', href: '/files/' + s.id }, h('span', {}, h('b', {}, s.name), h('small', {}, [s.smb && 'SMB', s.nfs && 'NFS'].filter(Boolean).join(' · ') || 'Local only')), status(s.online ? 'Online' : 'Offline', s.online ? 'ok' : 'bad')))) : empty('No shares yet', 'A share makes a folder available on your network.')),
      card('Recent jobs', {}, o.jobs.length ? h('div', { class: 'rows' }, o.jobs.map(jobRow)) : empty('Nothing has run yet')),
      card('Server', {}, facts([['Name', o.hostname], ['System', o.os], ['Running for', duration(o.uptime)], ['xNas', o.version]])));
  };
  add(ctx.root, ctx.head('Dashboard', 'Storage, shares and services at a glance'), body);
  await draw();
  ctx.every(5000, () => draw().catch(() => {}));
}

export function health(s) {
  if (!s || s.state === 'unknown') return h('span', { class: 'muted' }, 'Not reported');
  if (s.state === 'asleep') return h('span', { class: 'muted' }, 'Asleep');
  if (s.state === 'failing') return status('Failing', 'bad');
  return s.realloc || s.pending ? status('Watch', 'warn') : status('Passed', 'ok');
}
