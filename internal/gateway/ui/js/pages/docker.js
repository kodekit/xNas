import { h, icon, get, post, put, del, card, status, button, iconButton, menu, dialog, confirm, field, input, select, check, notice, empty, toast, bytes, ago, guard, table, cell, actions, facts, plural, spark, fill, add } from '../lib.js';
import { follow } from '../jobs.js';

const tabs = [['overview', 'Overview'], ['containers', 'Containers'], ['stacks', 'Stacks'], ['images', 'Images'], ['volumes', 'Volumes'], ['networks', 'Networks']];
const tone = (s) => ({ running: 'ok', exited: 'off', created: 'off', paused: 'warn', restarting: 'warn', dead: 'bad' })[s] || 'off';
const word = (s) => ({ exited: 'Stopped' })[s] || s.charAt(0).toUpperCase() + s.slice(1);
const hist = new Map();

export default async function (ctx) {
  const tab = tabs.some(([t]) => t === ctx.path[0]) ? ctx.path[0] : 'overview';
  const body = h('div', { class: 'stack' }), bar = h('div', { class: 'head-actions' });
  add(ctx.root, h('div', { class: 'head' }, h('div', {}, h('h1', {}, 'Docker'), h('p', {}, 'Containers, stacks and their storage')), bar),
    h('nav', { class: 'tabs', 'aria-label': 'Docker' }, tabs.map(([t, l]) => h('a', { href: '/docker' + (t === 'overview' ? '' : '/' + t), 'aria-current': t === tab ? 'page' : undefined }, l))), body);
  let d, stats = {}, open = tab === 'containers' && ctx.path[1];
  const load = async () => {
    d = await get('/docker');
    if (!ctx.alive()) return;
    if (d.running) { stats = await get('/docker/stats').catch(() => ({})); if (!ctx.alive()) return; }
    for (const [id, s] of Object.entries(stats)) { const l = hist.get(id) || []; l.push(s.cpu); hist.set(id, l.slice(-40)); }
    fill(bar, ...(d.running ? [button('New stack', () => stack(null), { icon: 'plus' }), button('Add container', addContainer, { icon: 'plus', kind: 'primary' })] : []));
    draw();
  };
  const draw = () => {
    if (!d.running) { fill(body, card('', {}, empty(d.installed ? 'Docker is stopped' : 'Docker is not installed', d.installed ? 'Start the service to manage containers.' : 'Run “sudo apt install docker.io docker-cli docker-compose”.', d.installed && button('Start Docker', (e) => guard(async () => { await post('/services/docker/start'); load(); }, e.currentTarget), { kind: 'primary' })))); return; }
    fill(body, ...({ overview, containers: () => [cont(d.containers)], stacks: () => [stacks()], images: () => [images()], volumes: () => [volumes()], networks: () => [networks()] })[tab]());
    if (open) { const c = d.containers.find((x) => x.name === open); open = null; if (c) show(c); }
  };
  const overview = () => {
    const run = d.containers.filter((c) => c.state === 'running');
    const kpi = (l, v, s, to) => h('a', { class: 'card kpi', href: '/docker/' + to }, h('span', { class: 'label' }, l), h('strong', {}, v), h('small', {}, s));
    return [h('div', { class: 'kpis' }, kpi('Containers', d.containers.length, `${run.length} running`, 'containers'), kpi('Stacks', d.stacks.length, 'Compose projects', 'stacks'), kpi('Images', d.images.length, bytes(d.images.reduce((a, i) => a + i.size, 0)), 'images'), kpi('Memory', bytes(Object.values(stats).reduce((a, s) => a + s.mem, 0)), 'used by containers', 'containers')),
      cont(d.containers), stacks()];
  };
  const act = (c, a) => guard(async () => { await post(`/docker/containers/${c.id}/${a}`); toast(`${c.name}: ${a} done`); await load(); });
  const cont = (list) => card('Containers', { note: plural(list.length, 'container') }, list.length ? table(['Name', 'Image', 'Status', 'CPU', 'Memory', 'Ports', ''], list.map((c) => {
    const s = stats[c.id], on = c.state === 'running' || c.state === 'restarting';
    const more = iconButton('more', 'More actions for ' + c.name, () => menu(more, [{ label: 'Details', run: () => show(c) }, { label: 'Logs', run: () => logs(c) }, on ? { label: 'Pause', run: () => act(c, 'pause') } : c.state === 'paused' ? { label: 'Resume', run: () => act(c, 'unpause') } : null, '-', { label: 'Remove', danger: true, disabled: on, run: async () => { if (await confirm(`Remove ${c.name}?`, 'The container is deleted. Named volumes and shared folders are kept.', 'Remove', true, () => del('/docker/containers/' + c.id))) load(); } }]));
    return h('tr', {}, cell('Name', h('button', { type: 'button', class: 'link strong', onclick: () => show(c) }, c.name), c.stack && h('small', {}, 'Stack ' + c.stack)), cell('Image', h('span', { class: 'clip', title: c.image }, c.image)), cell('Status', status(word(c.state), tone(c.state)), h('small', {}, c.status)), cell('CPU', s ? s.cpu.toFixed(1) + '%' : '–'), cell('Memory', s ? bytes(s.mem) : '–'), cell('Ports', c.ports.filter((p) => p.includes('→')).join(', ') || '–'),
      actions(on ? iconButton('stop', 'Stop ' + c.name, () => act(c, 'stop')) : iconButton('play', 'Start ' + c.name, () => act(c, 'start')), iconButton('sync', 'Restart ' + c.name, () => act(c, 'restart'), { disabled: !on }), more));
  })) : empty('No containers', 'Add a container, or create a stack from a compose file.'));
  const show = (c) => {
    const s = stats[c.id];
    dialog(c.name, h('div', { class: 'stack' }, h('div', { class: 'inline' }, status(word(c.state), tone(c.state)), h('span', { class: 'muted' }, c.status)), s && h('div', { class: 'kpis two' }, h('div', { class: 'kpi' }, h('span', { class: 'label' }, 'CPU'), h('strong', {}, s.cpu.toFixed(1) + '%'), spark(hist.get(c.id) || [], 5)), h('div', { class: 'kpi' }, h('span', { class: 'label' }, 'Memory'), h('strong', {}, bytes(s.mem)))),
      facts([['Image', c.image], ['Stack', c.stack || 'None'], ['Ports', c.ports.join(', ')], ['Networks', c.networks.join(', ')], ['Storage', c.mounts.length ? h('div', {}, c.mounts.map((m) => h('div', {}, h('code', {}, m)))) : 'None'], ['ID', h('code', {}, c.id.slice(0, 12))]]), h('div', {}, button('Show logs', () => logs(c)))), { view: true, wide: true });
  };
  const logs = async (c) => { const r = await guard(() => get(`/docker/containers/${c.id}/logs`)); if (r) dialog('Logs of ' + c.name, h('pre', { class: 'log' }, r.text || 'No output.'), { view: true, wide: true }); };
  const stacks = () => card('Stacks', { note: 'Compose projects' }, !d.compose && notice('warn', 'Docker Compose is not installed. Run ', h('code', {}, 'sudo apt install docker-compose'), '.'), d.stacks.length ? table(['Name', 'Containers', 'Status', ''], d.stacks.map((s) => {
    const go = (op) => guard(async () => follow(await post(`/docker/stacks/${s.name}/${op}`), load));
    const more = iconButton('more', 'Actions for ' + s.name, () => menu(more, [{ label: 'Edit compose file', run: () => stack(s) }, { label: 'Update images and redeploy', run: () => go('update') }, { label: 'Restart', run: () => go('restart') }, { label: 'Take down', run: async () => { if (await confirm(`Take down ${s.name}?`, 'Its containers are removed. The compose file and named volumes are kept.', 'Take down', true)) go('down'); } }, '-', { label: 'Delete stack', danger: true, run: async () => { if (await confirm(`Delete stack ${s.name}?`, 'Its containers and compose file are removed. Named volumes are kept.', 'Delete stack', true)) go('delete'); } }]));
    return h('tr', {}, cell('Name', h('b', {}, s.name), !s.managed && h('small', {}, 'Created outside xNas')), cell('Containers', `${s.running} of ${s.total} running`), cell('Status', status(s.running && s.running === s.total ? 'Running' : s.running ? 'Partly running' : 'Stopped', s.running && s.running === s.total ? 'ok' : s.running ? 'warn' : 'off')), actions(...(s.managed ? [s.running ? button('Stop', () => go('stop')) : button('Start', () => go('up')), more] : [])));
  })) : empty('No stacks', 'A stack is one compose file that describes several containers.'));
  const stack = async (s) => {
    const name = input(s?.name || '', { placeholder: 'media' }), y = h('textarea', { rows: 18, spellcheck: false, class: 'code', placeholder: 'services:\n  web:\n    image: nginx:stable\n    ports:\n      - "8080:80"\n    restart: unless-stopped' });
    if (s) { const r = await guard(() => get('/docker/stacks/' + s.name)); if (!r) return; y.value = r.compose; }
    const dep = check('Deploy now', true);
    const { shares } = await get('/shares');
    const r = await dialog(s ? 'Edit ' + s.name : 'New stack', h('div', { class: 'stack' }, !s && field('Name', name), field('Compose file', y, 'The file is checked before it is saved.'), shares.length > 0 && h('details', {}, h('summary', {}, 'Paths of your shares'), h('ul', {}, shares.map((x) => h('li', {}, `${x.name}: `, h('code', {}, x.path))))), dep, notice('warn', 'A compose file can give a container full access to this server. Only use files that you trust.')), { wide: true, submit: () => put('/docker/stacks/' + encodeURIComponent(s?.name || name.value.trim() || '-'), { compose: y.value, deploy: dep.input.checked, new: !s }) });
    if (r) { toast('Stack saved'); if (r.id) follow(r, load); load(); }
  };
  const drop = (kind, id, label, text) => async () => { if (await confirm(`Delete ${label}?`, text, 'Delete', true, () => del(`/docker/${kind}/${encodeURIComponent(id)}`))) load(); };
  const images = () => card('Images', { actions: [button('Remove unused', async (e) => { const b = e.currentTarget; if (await confirm('Remove unused images?', 'Untagged images that no container uses are deleted.', 'Remove')) guard(async () => { const r = await post('/docker/prune'); toast(bytes(r.freed) + ' freed'); load(); }, b); }), button('Pull image', pull, { icon: 'download' })] }, d.images.length ? table(['Image', 'Size', 'Created', ''], d.images.map((i) => h('tr', {}, cell('Image', h('b', {}, i.tag)), cell('Size', bytes(i.size)), cell('Created', ago(i.created)), actions(iconButton('trash', 'Delete ' + i.tag, drop('images', i.id, i.tag, 'It can be pulled again later.')))))) : empty('No images'));
  const pull = async () => { const n = input('', { placeholder: 'jellyfin/jellyfin:latest' }); const r = await dialog('Pull image', field('Image', n), { ok: 'Pull', submit: () => post('/docker/pull', { image: n.value.trim() }) }); if (r?.id) follow(r, load); };
  const make = (kind, label) => async () => { const n = input(''); if (await dialog('Create ' + label, field('Name', n), { ok: 'Create', submit: () => post('/docker/new/' + kind, { name: n.value.trim() }) })) load(); };
  const volumes = () => card('Volumes', { actions: button('Create volume', make('volumes', 'volume'), { icon: 'plus' }) }, d.volumes.length ? table(['Name', 'Used by', 'Created', ''], d.volumes.map((v) => h('tr', {}, cell('Name', h('a', { class: 'clip', title: v.name, href: '/files/volume:' + v.name }, v.name)), cell('Used by', v.usedBy?.join(', ') || h('span', { class: 'muted' }, 'Nothing')), cell('Created', ago(v.created)), actions(iconButton('trash', 'Delete ' + v.name, drop('volumes', v.name, v.name, 'All data in this volume is lost. This cannot be undone.'), { disabled: v.usedBy?.length > 0 }))))) : empty('No volumes'));
  const networks = () => card('Networks', { actions: button('Create network', make('networks', 'network'), { icon: 'plus' }) }, table(['Name', 'Driver', 'Subnet', ''], d.networks.map((n) => h('tr', {}, cell('Name', h('b', {}, n.name)), cell('Driver', n.driver), cell('Subnet', n.subnet || '–'), actions(!n.builtin && iconButton('trash', 'Delete ' + n.name, drop('networks', n.id, n.name, 'Containers must be disconnected first.')))))));

  async function addContainer() {
    const { shares } = await get('/shares');
    const name = input('', { placeholder: 'jellyfin' }), image = input('', { placeholder: 'jellyfin/jellyfin:latest' }), env = h('textarea', { rows: 3, spellcheck: false, class: 'code', placeholder: 'TZ=Asia/Kolkata' }), restart = select([['unless-stopped', 'Unless stopped by hand'], ['always', 'Always'], ['no', 'Never']]);
    const ports = h('div', { class: 'stack tight' }), mounts = h('div', { class: 'stack tight' });
    const line = (box, els) => { const l = h('div', { class: 'inline line' }, els, iconButton('close', 'Remove line', () => l.remove())); box.append(l); els[0].focus?.(); };
    const addPort = () => line(ports, [input('', { type: 'number', min: 1, max: 65535, placeholder: 'Server port', 'aria-label': 'Server port' }), '→', input('', { type: 'number', min: 1, max: 65535, placeholder: 'Container port', 'aria-label': 'Container port' }), select([['tcp', 'TCP'], ['udp', 'UDP']], 'tcp', { 'aria-label': 'Protocol' })]);
    const addMount = () => line(mounts, [select([...shares.filter((s) => s.online).map((s) => ['s:' + s.id, 'Share ' + s.name]), ...d.volumes.map((v) => ['v:' + v.name, 'Volume ' + v.name.slice(0, 24)]), ['n:', 'New volume']], undefined, { 'aria-label': 'Source' }), input('', { placeholder: 'Folder or volume name', 'aria-label': 'Folder in the share, or name of the new volume' }), '→', input('', { placeholder: '/media', 'aria-label': 'Path in the container' }), check('Read only', false)]);
    const r = await dialog('Add container', h('div', { class: 'stack' }, h('div', { class: 'cols' }, field('Name', name), field('Image', image)),
      h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Ports'), ports, button('Add port', addPort, { icon: 'plus' })), h('div', { class: 'field' }, h('span', { class: 'legend' }, 'Storage'), mounts, button('Add storage', addMount, { icon: 'plus' })), field('Environment', env, 'One NAME=value per line.'), field('Restart', restart)), {
      wide: true, ok: 'Create and start', submit: () => post('/docker/containers', {
        name: name.value.trim(), image: image.value.trim(), restart: restart.value, env: env.value.split('\n').map((x) => x.trim()).filter(Boolean),
        ports: [...ports.children].map((l) => { const [a, b, p] = l.querySelectorAll('input, select'); return { host: +a.value, container: +b.value, proto: p.value }; }),
        mounts: [...mounts.children].map((l) => { const [s, p, t, ro] = l.querySelectorAll('input, select'); const [k, id] = [s.value[0], s.value.slice(2)]; return k === 's' ? { share: id, path: p.value.trim(), target: t.value.trim(), ro: ro.checked } : { volume: k === 'n' ? p.value.trim() || '-' : id, target: t.value.trim(), ro: ro.checked }; }),
      }),
    });
    if (r?.id) follow(r, load);
  }
  await load();
  ctx.every(6000, () => { if (!document.querySelector('dialog, .menu')) load().catch(() => {}); });
}
