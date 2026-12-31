import { h, get, post, put, card, status, button, select, confirm, dialog, notice, empty, toast, guard, bytes, when, table, cell, actions, facts, field, input, radios, fill, add } from '../lib.js';

export async function network(ctx) {
  const body = h('div', { class: 'stack' });
  const load = async () => {
    const r = await get('/network');
    if (!ctx.alive()) return;
    const mode = (i) => !i.editable ? h('span', { class: 'muted' }, i.why) : i.config.mode === 'dhcp' ? 'Automatic (DHCP)' : 'Fixed address';
    const row = (i, port) => h('tr', {}, cell('Interface', h('b', {}, i.name), h('small', {}, i.mac)), cell('Addresses', i.addrs.length ? i.addrs.map((a) => h('div', {}, h('code', {}, a))) : '–'), port && cell('Setup', mode(i)), cell('Link', status(i.up ? (i.speed > 0 ? `${i.speed} Mb/s` : 'Up') : 'Down', i.up ? 'ok' : 'off')), cell('Received', bytes(i.rx)), cell('Sent', bytes(i.tx)), port && actions(i.editable && button('Edit', () => edit(i, r), { 'aria-label': 'Edit ' + i.name })));
    const heads = ['Interface', 'Addresses', 'Link', 'Received', 'Sent'], isPort = (i) => i.physical || i.editable, ports = r.interfaces.filter(isPort), virt = r.interfaces.filter((i) => !isPort(i));
    fill(body, r.error && notice('warn', r.error),
      card('Ports', {}, ports.length ? table(['Interface', 'Addresses', 'Setup', 'Link', 'Received', 'Sent', ''], ports.map((i) => row(i, true))) : empty('No network ports', virt[0]?.why)),
      virt.length > 0 && card('Virtual interfaces', { note: 'Docker and others' }, table(heads, virt.map((i) => row(i)))),
      card('Routing', {}, facts([['Gateway', r.gateway], ['DNS servers', r.dns.join(', ')], ['Name', ctx.session.hostname]])));
  };
  const edit = async (i, r) => {
    const v = { mode: i.config.mode };
    const address = input(i.config.address, { placeholder: '192.168.1.10/24' }), gateway = input(i.config.gateway || (i.config.mode === 'dhcp' ? r.gateway : ''), { placeholder: '192.168.1.1' });
    const dns = input(i.config.dns.join(', '), { placeholder: '192.168.1.1, 1.1.1.1' }), auto = h('p', { class: 'muted' }, 'Leave DNS empty to use the servers your router offers.');
    const fixed = h('div', { class: 'cols' }, field('Address and prefix length', address, '/24 is the usual home network, 255.255.255.0.'), field('Gateway', gateway, 'Usually your router. Leave empty if another port reaches the internet.'));
    const show = () => { fixed.hidden = v.mode === 'dhcp'; auto.hidden = v.mode !== 'dhcp'; };
    show();
    const ok = await dialog('Edit ' + i.name, h('div', { class: 'stack' }, radios('mode', [['dhcp', 'Automatic (DHCP)', 'The router assigns the address'], ['static', 'Fixed address', 'Pick one outside the range your router assigns']], v.mode, (m) => { v.mode = m; show(); }), fixed, field('DNS servers', dns, 'Up to three, separated by commas.'), auto,
      notice('info', 'Connections to this port are interrupted for a few seconds. You then have 2 minutes to confirm the change. Otherwise the previous settings return by themselves.')), {
      wide: true, ok: 'Apply', submit: () => put('/network/' + encodeURIComponent(i.name), { mode: v.mode, address: address.value.trim(), gateway: gateway.value.trim(), dns: dns.value.split(/[\s,]+/).filter(Boolean) }),
    });
    if (!ok) return;
    const ip = address.value.trim().split('/')[0];
    if (v.mode === 'static' && ip !== i.config.address.split('/')[0]) {
      const to = `https://${ip}${location.port ? ':' + location.port : ''}/network`;
      await dialog('Continue at the new address', h('div', { class: 'stack' }, h('p', {}, 'Wait a few seconds, then open ', h('a', { href: to, target: '_blank', rel: 'noopener' }, to), ', sign in and choose “Keep settings”.'), h('p', {}, 'If that page does not open, do nothing. The previous settings return after 2 minutes.')), { view: true });
    } else toast(v.mode === 'dhcp' ? 'Applying. If the address changes, look it up in your router.' : 'Applying the new settings');
  };
  add(ctx.root, ctx.head('Network', 'Addresses, gateway and DNS servers', button('Refresh', (e) => guard(load, e.currentTarget), { icon: 'sync' })), body);
  await load();
  ctx.every(5000, () => { if (!document.querySelector('dialog')) load().catch(() => {}); });
}

const sources = [['audit', 'Activity'], ['xnas', 'xNas'], ['smb', 'SMB'], ['nfs', 'NFS'], ['docker', 'Docker'], ['kernel', 'Kernel'], ['system', 'System warnings']];
export async function logs(ctx) {
  const src = sources.some(([s]) => s === ctx.path[0]) ? ctx.path[0] : 'audit', body = h('div', {});
  const load = async () => {
    const r = await get('/logs?source=' + src);
    if (!ctx.alive()) return;
    if (r.entries) fill(body, card('', {}, r.entries.length ? table(['Time', 'Who', 'Action', 'Result'], r.entries.map((e) => h('tr', {}, cell('Time', when(e.time)), cell('Who', e.user, e.ip && h('small', {}, e.ip)), cell('Action', h('code', {}, e.action.replace(/^\w+ \/api\//, (m) => ({ POST: '', PUT: 'save ', DELETE: 'delete ' })[m.split(' ')[0]] ?? m).replace(/([0-9a-f]{12})[0-9a-f]{52}/, '$1'))), cell('Result', status(e.ok ? 'OK' : e.detail, e.ok ? 'ok' : 'bad'))))) : empty('Nothing recorded yet')));
    else { const p = h('pre', { class: 'log tall', tabIndex: 0 }, r.text || 'No entries.'); fill(body, p); p.scrollTop = p.scrollHeight; }
  };
  add(ctx.root, ctx.head('Logs', 'Every change made through xNas is recorded under Activity', button('Refresh', (e) => guard(load, e.currentTarget), { icon: 'sync' })),
    h('nav', { class: 'tabs', 'aria-label': 'Log' }, sources.map(([s, l]) => h('a', { href: '/logs/' + s, 'aria-current': s === src ? 'page' : undefined }, l))), body);
  await load();
}

export async function settings(ctx) {
  const body = h('div', { class: 'split' });
  const load = async () => {
    const r = await get('/settings');
    if (!ctx.alive()) return;
    const disk = select([['', 'Only on the system disk'], ...r.disks.filter((d) => d.role === 'standalone').map((d) => [d.id, 'Also on ' + d.name])], r.settings.backupDisk, { onchange: () => guard(async () => { await put('/settings', { backupDisk: disk.value }); toast('Saved'); }) });
    const pick = h('input', { type: 'file', accept: '.json', hidden: true, onchange: async () => {
      const f = pick.files[0]; pick.value = '';
      if (!f) return;
      let b; try { b = JSON.parse(await f.text()); } catch { toast('That file is not a backup.', 'bad'); return; }
      const s = b.state || {};
      if (await confirm('Restore this configuration?', [facts([['Created', when(b.created)], ['Disks', (s.disks || []).length], ['Shares', (s.shares || []).length], ['Users', (s.users || []).length], ['Tasks', (s.tasks || []).length]]), 'It replaces the current shares, users, pools and tasks. Disks are recognised by identity and never formatted. The current configuration is backed up first.'], 'Restore', true, () => post('/backup/restore', b))) { toast('Configuration restored'); load(); }
    } });
    fill(body,
      card('Services', {}, h('div', { class: 'rows' }, r.services.map((s) => h('div', { class: 'row' }, h('div', { class: 'grow' }, h('b', {}, s.name), status({ running: 'Running', stopped: 'Stopped', missing: 'Not installed' }[s.state], s.state === 'running' ? 'ok' : 'off')), s.state !== 'missing' && [
        s.state === 'running' && button('Restart', (e) => guard(async () => { await post(`/services/${s.unit}/restart`); toast(s.name + ' restarted'); load(); }, e.currentTarget)),
        s.state === 'running' ? button('Stop', async () => { if (await confirm(`Stop ${s.name}?`, 'Connected devices lose access until you start it again.', 'Stop', true, () => post(`/services/${s.unit}/stop`))) load(); }) : button('Start', (e) => guard(async () => { await post(`/services/${s.unit}/start`); load(); }, e.currentTarget), { kind: 'primary' })])))),
      card('Configuration backup', { note: 'Every night, 14 kept' }, h('div', { class: 'stack' }, h('p', { class: 'muted' }, 'Contains disks, shares, users, pools, tasks and stacks. It does not contain your files or any passwords.'), field('Copies', disk), h('div', { class: 'inline' }, button('Back up now', (e) => guard(async () => { await post('/backup'); toast('Backup written'); load(); }, e.currentTarget), { kind: 'primary' }), button('Restore from file', () => pick.click()), pick),
        r.backups.length ? h('ul', { class: 'plain' }, r.backups.slice(0, 5).map((n) => h('li', {}, h('a', { href: '/api/backup/' + n, download: n }, n)))) : null)),
      r.drift.length > 0 && card('Changed files', {}, h('div', { class: 'stack' }, notice('warn', 'These files were edited outside xNas. They are left alone and no longer updated.'), h('ul', { class: 'plain' }, r.drift.map((p) => h('li', {}, h('code', {}, p)))), h('div', {}, button('Use the managed versions', async () => { if (await confirm('Replace the edited files?', 'Your edits are kept next to each file with the ending .edited.', 'Replace', true, () => post('/settings/drift'))) load(); })))),
      card('Power', {}, h('div', { class: 'inline' }, button('Restart server', async () => { if (await confirm('Restart the server?', 'Shares and containers are unavailable until it is back.', 'Restart', true, () => post('/power/reboot'))) toast('Restarting'); }), button('Shut down', async () => { if (await confirm('Shut down the server?', 'You need physical access to turn it on again.', 'Shut down', true, () => post('/power/poweroff'))) toast('Shutting down'); }, { kind: 'danger-soft' }))),
      card('About', {}, facts([['xNas', r.version], ['Certificate', 'Put cert.pem and key.pem in /etc/xnas/tls to replace the self-signed one']])));
  };
  add(ctx.root, ctx.head('Settings', 'Services, backups and power'), body);
  await load();
}
