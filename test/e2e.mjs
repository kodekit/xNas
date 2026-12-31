// End-to-end test against a running xNas. It drives the real web page, the real
// API and real SMB/NFS clients. See docs/DEVELOPMENT.md for how to start a target.
//
//   XNAS_URL     https://127.0.0.1:8443
//   XNAS_SH      host command that runs a root shell script on the target, read from stdin
//   XNAS_UNPLUG  host command that removes the first disk   (optional)
//   XNAS_PLUG    host command that attaches it again        (optional)
//   XNAS_CLONE   host command that attaches the same content with another serial (optional)
//   XNAS_REBOOT  set to 1 to test a restart of the target   (optional)
import { execSync } from 'node:child_process';
import { mkdirSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import assert from 'node:assert/strict';

process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
process.removeAllListeners('warning');
const { chromium } = createRequire(import.meta.url)('playwright');
const { XNAS_URL: URL_ = 'https://127.0.0.1:8443', XNAS_SH: SH, XNAS_UNPLUG, XNAS_PLUG, XNAS_CLONE, XNAS_REBOOT } = process.env;
const out = process.env.XNAS_OUT || 'test/out';
mkdirSync(out, { recursive: true });

const host = (c) => execSync(c, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 120000 });
const sh = (s) => execSync(SH, { input: 'set -e\n' + s + '\n', encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'], timeout: 240000 }).trim();
const fails = (s) => { try { sh(s); } catch { return true; } return false; };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(what, fn, s = 30) {
  let last;
  for (let i = 0; i < s * 2; i++) { try { const v = await fn(); if (v) return v; last = v; } catch (e) { last = e.message; } await wait(500); }
  throw new Error(`timed out waiting for ${what} (${last})`);
}

let cookie = '';
async function call(method, path, body, raw) {
  const r = await fetch(URL_ + '/api' + path, { method, headers: { cookie, ...(raw || body === undefined ? {} : { 'content-type': 'application/json' }) }, body: raw ? body : body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(120000) });
  const set = r.headers.get('set-cookie');
  if (set) cookie = set.split(';')[0];
  return r;
}
async function api(method, path, body) {
  const r = await call(method, path, body);
  const j = await r.json();
  if (!r.ok) throw Object.assign(new Error(`${method} ${path}: ${j.error}`), { status: r.status });
  return j;
}
const refused = async (method, path, body, why) => {
  const r = await call(method, path, body), j = await r.json();
  assert(r.status >= 400 && r.status < 500, `${method} ${path} should be refused, got ${r.status}`);
  if (why) assert.match(j.error, why);
};
async function job(j) {
  const r = await until('job ' + j.title, async () => { const x = await api('GET', '/jobs/' + j.id); return x.state !== 'running' && x; }, 240);
  return r;
}
const done = async (j) => { const r = await job(j); assert.equal(r.state, 'done', `${r.title}: ${r.error}\n${(r.log || []).slice(-15).join('\n')}`); return r; };
const put = async (root, path, data) => { const r = await call('PUT', `/files/content?root=${root}&path=${encodeURIComponent(path)}`, data, true); assert.equal(r.status, 200, await r.text()); };
const list = async (root, path = '') => (await api('GET', `/files?root=${root}&path=${encodeURIComponent(path)}`)).entries.map((e) => e.name);
const PW = 'Str0ng-pass-1', UPW = 'smb pass word 1';
const smb = (share, cmd, u = 'maria', p = UPW) => sh(`printf 'username = ${u}\\npassword = ${p}\\n' > /tmp/cred; cd /tmp; smbclient "//127.0.0.1/${share}" -A /tmp/cred -m SMB3 -c '${cmd}'`);

const results = [], only = process.env.XNAS_ONLY;
async function step(name, fn) {
  if (only && !name.match(only)) return;
  const t = Date.now();
  try { const note = await fn(); results.push([note === 'skip' ? 'SKIP' : 'PASS', name]); } catch (e) { results.push(['FAIL', name, e.stderr || e.stack]); }
  const r = results.at(-1);
  console.log(`${r[0]}  ${name}  (${((Date.now() - t) / 1000).toFixed(1)}s)${r[2] ? '\n' + r[2] : ''}`);
  if (r[0] === 'FAIL' && process.env.XNAS_BAIL) { await page.screenshot({ path: `${out}/failure.png` }); process.exit(1); }
}

const browser = await chromium.launch({ args: ['--no-proxy-server'] });
const bctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 });
const page = await bctx.newPage();
const problems = [];
page.setDefaultTimeout(12000);
page.on('pageerror', (e) => problems.push('script error: ' + e.message));
page.on('console', (m) => { if (m.type() === 'error' && !/status of 4\d\d|net::ERR_/.test(m.text())) problems.push('console: ' + m.text()); });
let n = 0;
const shot = async (name, full = false) => { await wait(350); await page.screenshot({ path: `${out}/${String(++n).padStart(2, '0')}-${name}.png`, fullPage: full }); };

let disks = {}, photos, docs, media, poolId, arrayId;
const views = async () => Object.fromEntries((await api('GET', '/disks')).disks.map((d) => [d.name, d]));

await step('First setup needs the code from the server', async () => {
  await page.goto(URL_);
  await page.getByLabel('Setup code').fill('0000-0000-0000-0000');
  await page.getByLabel('Administrator name').fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(PW);
  await page.getByLabel('Repeat password').fill(PW);
  await page.getByRole('button', { name: 'Create administrator' }).click();
  await page.getByText('The setup code is not correct').waitFor();
  await shot('setup');
  await page.getByLabel('Setup code').fill(sh('xnas setup-code'));
  await page.getByRole('button', { name: 'Create administrator' }).click();
  await page.getByRole('heading', { name: 'Dashboard' }).waitFor();
  await refused('POST', '/setup', { name: 'evil', password: PW, code: 'x' }, /already complete/);
  await refused('POST', '/login', { name: 'admin', password: 'wrong' }, /wrong name/);
  await api('POST', '/login', { name: 'admin', password: PW });
});

await step('Security headers, cookie flags and cross-site protection', async () => {
  const r = await call('POST', '/login', { name: 'admin', password: PW });
  const c = r.headers.get('set-cookie');
  for (const f of ['__Host-xnas=', 'HttpOnly', 'Secure', 'SameSite=Strict']) assert(c.includes(f), f);
  assert.match((await fetch(URL_)).headers.get('content-security-policy'), /script-src 'self'/);
  assert.equal((await fetch(URL_ + '/api/disks')).status, 401);
  assert.equal((await fetch(URL_ + '/api/backup', { method: 'POST', headers: { cookie, origin: 'https://evil.example' } })).status, 403);
  assert.equal(sh("ps -o user= -p $(systemctl show -p MainPID --value xnas-web)"), 'xnas');
  assert(fails('setpriv --reuid xnas --regid xnas --clear-groups curl -sf -X POST --unix-socket /run/xnas/core.sock http://x/local/run/daily'), 'the web account can start root jobs');
});

await step('The system disk and busy disks cannot be erased', async () => {
  const { devices } = await api('GET', '/disks');
  const busy = devices.filter((d) => d.blockers?.length);
  if (!busy.length) return 'skip';
  for (const d of busy.slice(0, 3)) await refused('POST', '/disks/format', { path: d.path, print: d.print, confirm: d.confirm, fstype: 'ext4', name: 'X', role: 'standalone' }, /refusing/);
});

const spare = async () => (await api('GET', '/disks')).devices.filter((d) => !d.blockers?.length && d.size < 5e9 && d.size > 1e8).sort((a, b) => (a.serial || a.name).localeCompare(b.serial || b.name)); // names such as sda change between boots
const format = async (d, name, fstype, role) => done(await api('POST', '/disks/format', { path: d.path, print: d.print, confirm: d.confirm, fstype, name, role }));

await step('Prepare an independent ext4 disk in the browser', async () => {
  const [d] = await spare();
  await refused('POST', '/disks/format', { path: d.path, print: 'stale', confirm: d.confirm, fstype: 'ext4', name: 'X', role: 'standalone' }, /changed/);
  await refused('POST', '/disks/format', { path: d.path, print: d.print, confirm: 'nope', fstype: 'ext4', name: 'X', role: 'standalone' }, /to confirm/);
  await page.goto(URL_ + '/disks');
  await page.locator('.device', { hasText: d.serial || d.name }).getByRole('button', { name: 'Set up' }).click();
  await page.getByLabel('Name').fill('Archive');
  const go = page.getByRole('button', { name: 'Erase and set up' });
  assert(await go.isDisabled(), 'erase must wait for the typed confirmation');
  await page.getByLabel(/to confirm/).fill(d.confirm);
  await shot('disk-setup');
  await go.click();
  await page.locator('.tile', { hasText: 'Archive' }).getByText('Online').waitFor({ timeout: 60000 });
  disks = await views();
  assert(disks.Archive.status.mounted);
  assert.equal(sh(`findmnt -no FSTYPE ${disks.Archive.mount}`), 'ext4');
  assert(fails('ls /etc/snapraid.conf /etc/xnas/snapraid/*.conf'), 'no SnapRAID config may appear');
  assert(!sh('mount').includes('mergerfs'), 'no pool may appear');
});

await step('A second independent Btrfs disk leaves the first unchanged', async () => {
  const before = disks.Archive.uuid;
  const [d] = await spare();
  await format(d, 'Projects', 'btrfs', 'standalone');
  disks = await views();
  assert.equal(disks.Archive.uuid, before);
  assert(disks.Projects.status.mounted && disks.Archive.status.mounted);
});

const bin = { enabled: true, days: 30, maxGB: 1, exclude: ['*.tmp'] };
await step('Users and SMB/NFS shares', async () => {
  await api('POST', '/users', { name: 'maria', desc: 'Family', password: UPW });
  await api('POST', '/users', { name: 'sam', desc: '', password: UPW });
  await refused('POST', '/users', { name: 'root', desc: '', password: UPW }, /exists/);
  await refused('POST', '/shares', { name: 'Open', backing: disks.Archive.id, smb: true, users: [], bin }, /at least one user/);
  await refused('POST', '/shares', { name: 'Open', backing: disks.Archive.id, nfs: true, clients: [{ net: '0.0.0.0/0', write: true }], bin }, /every address/);
  const nfs = sh('command -v exportfs >/dev/null && ls /proc/fs/nfsd/threads 2>/dev/null || true') !== '';
  photos = await api('POST', '/shares', { name: 'Photos', desc: 'Family photos', backing: disks.Archive.id, smb: true, users: [{ name: 'maria', write: true }, { name: 'sam', write: false }], nfs, clients: nfs ? [{ net: '127.0.0.1', write: true }] : [], bin });
  docs = await api('POST', '/shares', { name: 'Documents', desc: 'Work files', backing: disks.Projects.id, smb: true, users: [{ name: 'maria', write: true }], bin });
  await until('smbd', () => smb('Photos', 'ls') || true);
});

await step('SMB: read, write, permissions and no guest access', async () => {
  sh('echo "hello from smb" > /tmp/a.txt; mkdir -p /tmp/deep; echo x > /tmp/x.tmp');
  smb('Photos', 'mkdir 2026; cd 2026; mkdir May; cd May; put /tmp/a.txt a.txt; put /tmp/x.tmp x.tmp');
  const p = `${disks.Archive.mount}/shares/Photos/2026/May/a.txt`;
  assert.equal(sh(`stat -c '%U %G %a' ${p}`), 'maria xnas-share 660');
  assert(fails(`cd /tmp; printf 'username = sam\\npassword = ${UPW}\\n' > c2; smbclient //127.0.0.1/Photos -A c2 -c 'put a.txt sam.txt' | tee /dev/stderr | grep -q "putting file" && ! smbclient //127.0.0.1/Photos -A c2 -c 'put a.txt sam.txt' 2>&1 | grep -q DENIED`), 'read-only user could write');
  assert(!(await list('share:' + photos.id)).includes('sam.txt'));
  assert(fails(`cd /tmp; smbclient //127.0.0.1/Documents -A c2 -c ls`), 'a user without access could list a share');
  assert(fails('smbclient -N //127.0.0.1/Photos -c ls'), 'guest access works');
  assert(fails('smbclient -N -L //127.0.0.1 | grep -q Photos'), 'anonymous users can list shares');
});

await step('Deleted files: kept in a hidden folder of the share, listed and restored', async () => {
  smb('Photos', 'cd 2026\\May; del a.txt; del x.tmp');
  const inside = `/bin/${photos.id}?path=maria/2026/May`;
  let b = await api('GET', '/bin/' + photos.id);
  assert.deepEqual(b.items.map((i) => [i.path, i.by, i.dir]), [['2026', 'maria', true]]);
  b = await api('GET', inside);
  assert.deepEqual(b.items.map((i) => i.path), ['2026/May/a.txt'], 'excluded patterns must not be kept');
  assert.match(smb('Photos', 'ls'), /\.recycle +DH/, 'the folder must be there, and hidden');
  assert.match(smb('Photos', 'cd .recycle\\maria\\2026\\May; ls'), /a\.txt/);
  const r = await api('POST', `/bin/${photos.id}/restore`, { items: [b.items[0].id] });
  assert.equal(r.restored, 1);
  assert.equal(sh(`cat ${disks.Archive.mount}/shares/Photos/2026/May/a.txt`), 'hello from smb');
  smb('Photos', 'cd 2026\\May; del a.txt; put /tmp/a.txt a.txt; del a.txt');
  b = await api('GET', inside);
  assert.equal(b.count, 2, 'versions with the same name are kept');
  smb('Photos', 'cd .recycle\\maria\\2026\\May; del a.txt');
  assert.equal((await api('GET', inside)).count, 1, 'deleting inside the folder is final');
  await refused('GET', `/bin/${photos.id}?path=../..`, undefined, /invalid/);
  await api('POST', `/bin/${photos.id}/purge`, { items: ['maria/2026'] });
  assert.equal((await api('GET', '/bin/' + photos.id)).count, 0);
});

await step('File manager: upload, download, move, copy, delete, restore', async () => {
  const root = 'share:' + photos.id, big = Buffer.alloc(9_000_000, 7);
  await put(root, 'Trips/Rome/one.bin', big);
  await put(root, 'Trips/note.txt', 'line one\nline two\n');
  await refused('PUT', `/files/content?root=${root}&path=Trips/note.txt`, undefined);
  const g = await call('GET', `/files/content?root=${root}&path=Trips/Rome/one.bin`);
  assert(Buffer.from(await g.arrayBuffer()).equals(big), 'downloaded bytes differ');
  const rg = await fetch(`${URL_}/api/files/content?root=${root}&path=Trips/note.txt`, { headers: { cookie, range: 'bytes=5-7' } });
  assert.equal(rg.status, 206); assert.equal(await rg.text(), 'one');
  const zip = Buffer.from(await (await call('GET', `/files/content?root=${root}&path=Trips`)).arrayBuffer());
  writeFileSync('/tmp/xnas-e2e.zip', zip);
  assert.match(host('python3 -m zipfile -l /tmp/xnas-e2e.zip'), /Trips\/Rome\/one\.bin/);
  await done(await api('POST', '/files/copy', { root, paths: ['Trips'], to: 'share:' + docs.id, toDir: '' }));
  assert.deepEqual(await list('share:' + docs.id, 'Trips'), ['Rome', 'note.txt']);
  await done(await api('POST', '/files/copy', { root, paths: ['Trips/note.txt'], to: root, toDir: 'Trips' }));
  assert((await list(root, 'Trips')).includes('note (1).txt'));
  await api('POST', '/files/move', { root, paths: ['Trips/note (1).txt'], to: root, toDir: '' });
  await api('POST', '/files/rename', { root, path: 'note (1).txt', name: 'renamed.txt' });
  await refused('POST', '/files/move', { root, paths: ['Trips'], to: root, toDir: 'Trips/Rome' }, /inside itself/);
  await done(await api('POST', '/files/move', { root: 'share:' + docs.id, paths: ['Trips/Rome'], to: root, toDir: '2026' }));
  assert.deepEqual(await list('share:' + docs.id, 'Trips'), ['note.txt']);
  await api('POST', '/files/delete', { root, paths: ['Trips'] });
  assert(!(await list(root)).includes('Trips'));
  const b = await api('GET', '/bin/' + photos.id);
  assert.equal(b.items[0].path, 'Trips'); assert.equal(b.items[0].by, 'admin');
  await api('POST', `/bin/${photos.id}/restore`, { items: [b.items[0].id] });
  assert.deepEqual(await list(root, 'Trips/Rome'), ['one.bin']);
  await put(root, 'gone.txt', 'x'); await api('POST', '/files/delete', { root, paths: ['gone.txt'] });
  smb('Photos', 'cd .recycle\\admin; del gone.txt');
  assert.equal((await api('GET', '/bin/' + photos.id)).count, 0, 'a file deleted from the folder of another user came back as deleted');
  smb('Photos', 'cd Trips; get note.txt /tmp/n.txt');
  assert.match(sh('cat /tmp/n.txt'), /line two/);
});

await step('A large file goes in through the browser API and out through SMB unchanged', async () => {
  // Sized to the disk. In the small virtual machine this is more than its memory.
  const mb = Math.floor((await views()).Projects.status.free * 0.6 / 1048576);
  sh(`head -c ${mb}M /dev/urandom > /var/tmp/big`);
  sh(`curl -skf -T /var/tmp/big -H 'cookie: ${cookie}' 'https://127.0.0.1:8443/api/files/content?root=share:${docs.id}&path=big.bin'`);
  smb('Documents', 'get big.bin /var/tmp/big.back');
  sh(`cmp /var/tmp/big /var/tmp/big.back; rm /var/tmp/big /var/tmp/big.back ${disks.Projects.mount}/shares/Documents/big.bin`);
  console.log(`      ${mb} MB`);
});

await step('Files outside a share cannot be reached', async () => {
  const root = 'share:' + photos.id, dir = `${disks.Archive.mount}/shares/Photos`;
  sh(`ln -sfn /etc ${dir}/etc-link; ln -sfn /etc/shadow ${dir}/shadow-link`);
  for (const p of ['etc-link/shadow', 'shadow-link', '../../../../../etc/shadow', '.xnas-bin/web', 'shadow-link/']) {
    const r = await call('GET', `/files/content?root=${root}&path=${encodeURIComponent(p)}`);
    assert(r.status >= 400, `${p} answered ${r.status}`);
  }
  let seen = '';
  try { seen = smb('Photos', 'ls etc-link/*'); } catch { /* refused, as it should be */ }
  assert(!seen.includes('shadow'), 'SMB follows a link out of the share');
  sh(`rm ${dir}/etc-link ${dir}/shadow-link`);
});

await step('NFS: mount, write with squashed identity', async () => {
  if (!photos.nfs) return 'skip';
  await until('nfs-server', () => sh('systemctl is-active nfs-server') === 'active');
  sh('exportfs -ra; exportfs -v >&2');
  const p = `${disks.Archive.mount}/shares/Photos`;
  sh(`mkdir -p /mnt/n; mount -t nfs4 127.0.0.1:${p} /mnt/n; echo nfs > /mnt/n/from-nfs.txt; umount /mnt/n`);
  assert.equal(sh(`stat -c '%U:%G' ${p}/from-nfs.txt`), 'xnas-share:xnas-share');
  smb('Photos', 'get from-nfs.txt /tmp/o.txt');
});

await step('Pool with parity from two data disks and one parity disk', async () => {
  for (const [name, role] of [['Pool A', 'data'], ['Pool B', 'data'], ['Parity 1', 'parity']]) { const [d] = await spare(); await format(d, name, 'ext4', role); }
  disks = await views();
  await refused('POST', '/pools', { name: 'Bad', data: [disks.Archive.id], parity: [] }, /pool data role/);
  await refused('POST', `/disks/${disks.Archive.id}/role`, { role: 'data' }, /shares first/);
  await refused('POST', '/shares', { name: 'P', backing: disks['Parity 1'].id, smb: true, users: [{ name: 'maria', write: true }], bin }, /pooled storage/);
  const p = await api('POST', '/pools', { name: 'Tank', data: [disks['Pool A'].id, disks['Pool B'].id], parity: [disks['Parity 1'].id] });
  poolId = p.id;
  const { pools } = await api('GET', '/pools');
  arrayId = pools[0].array.id;
  assert.equal(sh(`findmnt -no FSTYPE ${pools[0].mount}`), 'fuse.mergerfs');
  assert(!sh(`findmnt -no OPTIONS,SOURCE ${pools[0].mount}; systemctl cat "$(systemd-escape -p --suffix=mount ${pools[0].mount})"`).includes(disks['Parity 1'].id), 'the parity disk is in the pool');
  media = await api('POST', '/shares', { name: 'Media', desc: 'Films and music', backing: poolId, smb: true, users: [{ name: 'maria', write: true }], bin });
  await until('Media over SMB', () => smb('Media', 'ls') || true);
  for (let i = 0; i < 6; i++) await put('share:' + media.id, `Films/film-${i}.bin`, Buffer.alloc(6_000_000, i + 1));
  await done(await api('POST', `/arrays/${arrayId}/run`, { op: 'sync', force: false }));
  await done(await api('POST', `/arrays/${arrayId}/run`, { op: 'scrub', force: false }));
  assert(fails(`grep -q '${pools[0].mount}' /etc/xnas/snapraid/${arrayId}.conf`), 'SnapRAID must use the real disks');
});

await step('Files deleted from a pool stay on their disk', async () => {
  const where = () => sh(`cd /srv/xnas/disks; find . -name 'film-0.bin' | cut -d/ -f2`);
  const before = where();
  smb('Media', 'cd Films; del film-0.bin');
  assert.equal(where(), before, 'the delete moved data to another disk');
  const b = await api('GET', '/bin/' + media.id);
  assert.equal(b.items[0].path, 'Films');
  await api('POST', `/bin/${media.id}/restore`, { items: [b.items[0].id] });
  assert.equal(where(), before);
});

await step('Parity really recovers a lost file, and mass deletion stops a sync', async () => {
  const f = sh(`find /srv/xnas/disks -path '*pool/Media/Films/film-3.bin'`), sum = sh(`md5sum < ${f}`);
  sh(`rm ${f}`);
  sh(`snapraid -c /etc/xnas/snapraid/${arrayId}.conf fix -m >/tmp/fix.log 2>&1 || (tail -5 /tmp/fix.log >&2; exit 1)`);
  assert.equal(sh(`md5sum < ${f}`), sum);
  await api('PUT', '/arrays/' + arrayId, { syncAt: { every: 'daily', time: '03:00', day: '' }, scrubAt: { every: 'weekly', time: '05:00', day: 'Sun' }, maxRemoved: 1 });
  await api('POST', '/files/delete', { root: 'share:' + media.id, paths: ['Films/film-4.bin', 'Films/film-5.bin'] });
  const j = await job(await api('POST', `/arrays/${arrayId}/run`, { op: 'sync', force: false }));
  assert.equal(j.state, 'failed'); assert.match(j.error, /above the limit/);
  const b = await api('GET', '/bin/' + media.id);
  await api('POST', `/bin/${media.id}/restore`, { items: b.items.map((i) => i.id) });
  await done(await api('POST', `/arrays/${arrayId}/run`, { op: 'sync', force: false }));
});

await step('Schedules become systemd timers', async () => {
  assert.match(sh('systemctl list-timers --all --no-pager'), /xnas-job-sync/);
  assert(sh(`systemctl is-active xnas-job-sync.${arrayId}.timer xnas-job-scrub.${arrayId}.timer xnas-daily.timer`).split('\n').every((x) => x === 'active'));
  sh('systemctl start xnas-run@daily.service');
  await until('daily job', async () => (await api('GET', '/jobs')).some((j) => j.kind === 'maintenance' && j.state === 'done'));
  assert((await api('GET', '/settings')).backups.length > 0);
});

await step('Sync task: preview, copy, mirror and empty-source guard', async () => {
  const t = await api('POST', '/tasks', { name: 'Photos to projects', tool: 'rsync', mirror: true, src: { share: photos.id, path: 'Trips', remote: '' }, dst: { share: docs.id, path: 'Backup/Trips', remote: '' }, schedule: { every: 'daily', time: '01:30', day: '' } });
  await put('share:' + docs.id, 'Backup/Trips/stale.txt', 'x');
  await done(await api('POST', `/tasks/${t.id}/run`, { dry: true }));
  assert((await list('share:' + docs.id, 'Backup/Trips')).includes('stale.txt'), 'a preview changed files');
  await done(await api('POST', `/tasks/${t.id}/run`, { dry: false }));
  assert.deepEqual(await list('share:' + docs.id, 'Backup/Trips'), ['Rome', 'note.txt']);
  await api('POST', '/files/mkdir', { root: 'share:' + photos.id, path: '', name: 'Empty' });
  await api('PUT', '/tasks/' + t.id, { name: 'Photos to projects', tool: 'rsync', mirror: true, src: { share: photos.id, path: 'Empty', remote: '' }, dst: { share: docs.id, path: 'Backup/Trips', remote: '' }, schedule: { every: 'off', time: '', day: '' } });
  assert.equal((await job(await api('POST', `/tasks/${t.id}/run`, { dry: false }))).state, 'failed');
  assert.equal((await list('share:' + docs.id, 'Backup/Trips')).length, 2);
  await api('PUT', '/tasks/' + t.id, { name: 'Photos to projects', tool: 'rsync', mirror: false, src: { share: photos.id, path: 'Trips', remote: '' }, dst: { share: docs.id, path: 'Backup/Trips', remote: '' }, schedule: { every: 'daily', time: '01:30', day: '' } });
  await done(await api('POST', `/tasks/${t.id}/run`, { dry: false }));
  if ((await api('GET', '/tasks')).rclone) {
    await refused('PUT', '/rclone', { config: '[broken' });
    const r = await api('PUT', '/rclone', { config: '[copybox]\ntype = local\n' });
    assert.deepEqual(r.remotes, ['copybox']);
    const c = await api('POST', '/tasks', { name: 'Documents to cloud', tool: 'rclone', mirror: false, src: { share: docs.id, path: 'Backup', remote: '' }, dst: { share: '', path: '/var/lib/xnas-sync/box', remote: 'copybox' }, schedule: { every: 'weekly', time: '04:00', day: 'Sat' } });
    await done(await api('POST', `/tasks/${c.id}/run`, { dry: false }));
    assert.equal(sh('stat -c %U /var/lib/xnas-sync/box/Trips/note.txt'), 'xnas-share', 'transfers must not run as root');
  }
});

await step('Broken or edited configuration never replaces a working one', async () => {
  sh('cp -p /etc/xnas/samba/shares.conf /tmp/keep; echo "# edited" >> /etc/xnas/samba/shares.conf');
  await api('PUT', '/shares/' + docs.id, { ...docs, desc: 'Changed' }).catch((e) => assert.match(e.message, /outside xNas/));
  assert.match(sh('cat /etc/xnas/samba/shares.conf'), /# edited/);
  assert((await api('GET', '/settings')).drift.length === 1);
  await api('POST', '/settings/drift');
  assert(!sh('cat /etc/xnas/samba/shares.conf').includes('# edited'));
  assert.match(sh('cat /etc/xnas/samba/shares.conf'), /comment = Changed/);
  sh('mv /usr/bin/testparm /usr/bin/testparm.real; printf "#!/bin/sh\\necho rejected >&2; exit 1\\n" > /usr/bin/testparm; chmod +x /usr/bin/testparm');
  try {
    await refused('PUT', '/shares/' + docs.id, { ...docs, desc: 'Never applied' }, /rejected/);
    assert.match(sh('cat /etc/xnas/samba/shares.conf'), /comment = Changed/);
    smb('Documents', 'ls');
  } finally { sh('mv /usr/bin/testparm.real /usr/bin/testparm'); }
  await api('PUT', '/shares/' + docs.id, docs);
});

await step('Docker: container on a share, busy-disk guard, stack, logs', async () => {
  const d = await api('GET', '/docker');
  if (!d.running) return 'skip';
  // Public registries limit shared addresses, so a rate limit (and nothing else) moves on to the next one.
  const images = (process.env.XNAS_IMAGE || 'busybox:stable').split(' ');
  let img;
  for (img of images) {
    try {
      await done(await api('POST', '/docker/containers', { name: 'web', image: img, restart: 'unless-stopped', env: ['TZ=UTC'], ports: [], mounts: [{ share: photos.id, path: '', target: '/data', ro: true }] }));
      break;
    } catch (e) { if (!/toomanyrequests/.test(e.message) || img === images.at(-1)) throw e; }
  }
  let c = (await api('GET', '/docker')).containers.find((x) => x.name === 'web');
  assert(c, 'container missing');
  await refused('POST', '/docker/containers', { name: 'bad', image: img, restart: 'no', env: [], ports: [], mounts: [{ share: photos.id, path: '../../..', target: '/', ro: false }] });
  const y = `services:\n  app:\n    image: ${img}\n    command: sh -c "echo stack-ready; ls /data; exec sleep 100000"\n    init: true\n    volumes:\n      - ${disks.Archive.mount}/shares/Photos:/data:ro\n      - keep:/keep\n  helper:\n    image: ${img}\n    command: sleep 100000\n    init: true\nvolumes:\n  keep:\n`;
  await refused('PUT', '/docker/stacks/media', { compose: 'services: [', deploy: true, new: true });
  await done(await api('PUT', '/docker/stacks/media', { compose: y, deploy: true, new: true }));
  const o = await api('GET', '/docker');
  assert.deepEqual(o.stacks.filter((s) => s.name === 'media').map((s) => [s.running, s.total]), [[2, 2]]);
  c = o.containers.find((x) => x.name === 'media-app-1');
  await until('container log', async () => /stack-ready[\s\S]*Trips/.test((await api('GET', `/docker/containers/${c.id}/logs`)).text));
  await refused('POST', `/disks/${disks.Archive.id}/detach`, {}, /stop these containers/);
  await api('GET', '/docker/stats'); await wait(1500);
  assert((await api('GET', '/docker/stats'))[c.id].mem > 0);
  await page.goto(URL_ + '/docker'); await page.getByText('media-app-1').first().waitFor(); await wait(7000); await shot('docker', true);
  await page.goto(URL_ + '/docker/containers/media-app-1'); await page.locator('dialog').getByText('Networks').waitFor(); await shot('docker-container');
  await done(await api('POST', '/docker/stacks/media/stop'));
  const w = (await api('GET', '/docker')).containers.find((x) => x.name === 'web');
  if (w.state !== 'exited') await api('POST', `/docker/containers/${w.id}/stop`);
  await api('DELETE', '/docker/containers/' + w.id);
});

const tour = async (prefix) => {
  for (const [path, name, ready] of [['/', 'dashboard', 'Recent jobs'], ['/disks', 'disks', 'Your disks'], ['/pools', 'pools', 'Parity protection'], ['/files/' + photos.id, 'files', 'Trips'], ['/shares', 'shares', 'Photos'], ['/deleted/' + photos.id + '/maria/2026', 'deleted-files', 'plan.txt'], ['/sync', 'sync', 'Photos to projects'], ['/users', 'users', 'maria'], ['/network', 'network', 'Gateway'], ['/logs', 'logs', 'Action'], ['/settings', 'settings', 'Configuration backup']]) {
    await page.goto(URL_ + path);
    await page.getByText(ready).first().waitFor({ state: 'attached' });
    const over = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert(over <= 0, `${name} is ${over}px wider than the screen`);
    assert(!/^(false|null|undefined|NaN)$/m.test(await page.innerText('body')), `${name} shows a raw value`);
    if (name === 'files') { await page.locator('[data-name="renamed.txt"]').click({ position: { x: 5, y: 5 } }).catch(() => {}); }
    await shot(prefix + name, prefix === '');
  }
};
await step('Every page works on a desktop and on a phone', async () => {
  smb('Photos', 'cd 2026; put /tmp/a.txt plan.txt; put /tmp/a.txt list.txt; del plan.txt; del list.txt');
  await tour('');
  await page.setViewportSize({ width: 390, height: 844 });
  await tour('phone-');
  await page.setViewportSize({ width: 1440, height: 900 });
});

await step('Browser flows: share, upload, delete, search', async () => {
  await page.goto(URL_ + '/shares');
  await page.locator('.head').getByRole('button', { name: 'Create share' }).click();
  const d = page.locator('dialog');
  await d.getByLabel('Name', { exact: true }).fill('Scans');
  await d.getByLabel('Access for maria').selectOption('w');
  await shot('share-form');
  await d.getByRole('button', { name: 'Create share' }).click();
  await page.getByRole('link', { name: 'Scans' }).click();
  await page.getByText('This folder is empty').waitFor();
  await page.locator('input[type=file]').first().setInputFiles([{ name: 'one.txt', mimeType: 'text/plain', buffer: Buffer.from('1') }, { name: '<img src=x onerror=alert(1)>.txt', mimeType: 'text/plain', buffer: Buffer.from('2') }]);
  await page.getByText('2 files uploaded').waitFor();
  await page.locator('[data-name="one.txt"] input').check();
  await page.locator('.toolbar').getByRole('button', { name: 'Delete' }).click();
  await page.locator('dialog').getByRole('button', { name: 'Delete' }).click();
  await page.locator('[data-name="one.txt"]').waitFor({ state: 'detached' });
  await page.getByRole('button', { name: 'Deleted files' }).click();
  await page.getByLabel('Select one.txt').check();
  await page.getByRole('button', { name: 'Restore' }).click();
  await page.getByText('No deleted files').waitFor();
  await page.getByRole('button', { name: 'Back to files' }).click();
  await page.locator('[data-name="one.txt"]').waitFor();
  await page.keyboard.press('Control+k');
  await page.getByLabel('Go to', { exact: true }).last().fill('pools');
  await page.keyboard.press('Enter');
  await page.getByRole('heading', { name: 'Pools' }).waitFor();
  assert.equal(await page.locator('.side').getByText('Recycle bin').count(), 0);
});

await step('Missing disk: shares close and nothing beneath is exposed', async () => {
  if (!XNAS_UNPLUG) return 'skip';
  host(XNAS_UNPLUG);
  await until('missing state', async () => { disks = await views(); return disks.Archive.status.state === 'missing'; });
  const { shares } = await api('GET', '/shares');
  assert(!shares.find((s) => s.name === 'Photos').online && shares.find((s) => s.name === 'Documents').online);
  await until('unmount', () => fails(`mountpoint -q ${disks.Archive.mount}`));
  assert(fails(`cd /tmp; smbclient //127.0.0.1/Photos -A /tmp/cred -c ls`), 'the share still answers');
  smb('Documents', 'ls');
  assert.equal(sh(`ls -A ${disks.Archive.mount}`), '');
  assert(fails(`touch ${disks.Archive.mount}/stray`), 'files can be written beneath the missing disk');
  assert(!sh('cat /etc/exports.d/xnas.exports 2>/dev/null || true').includes('Photos'));
  await refused('GET', `/files?root=share:${photos.id}&path=`, undefined, /offline/);
  assert((await api('GET', '/pulse')).alerts.some((a) => /Archive is missing/.test(a.text)));
  await page.goto(URL_ + '/'); await page.getByText('Disk Archive is missing').first().waitFor(); await shot('missing-disk');
});

await step('Wrong hardware with the same filesystem stays offline', async () => {
  if (!XNAS_CLONE) return 'skip';
  host(XNAS_CLONE);
  await until('mismatch', async () => (await views()).Archive.status.state === 'mismatch');
  assert(fails(`mountpoint -q ${disks.Archive.mount}`), 'an unverified disk was mounted');
  assert(fails('cd /tmp; smbclient //127.0.0.1/Photos -A /tmp/cred -c ls'));
  host(XNAS_UNPLUG);
  await until('missing', async () => (await views()).Archive.status.state === 'missing');
});

await step('Reattached disk returns with its shares and data', async () => {
  if (!XNAS_PLUG) return 'skip';
  host(XNAS_PLUG);
  await until('return', async () => (await views()).Archive.status.mounted);
  await until('SMB', () => smb('Photos', 'ls').includes('Trips'));
  assert.match(sh(`cat ${disks.Archive.mount}/shares/Photos/Trips/note.txt`), /line two/);
});

await step('Detach and attach on request', async () => {
  await api('POST', `/disks/${disks.Projects.id}/detach`);
  assert(fails(`mountpoint -q ${disks.Projects.mount}`));
  assert(fails('cd /tmp; smbclient //127.0.0.1/Documents -A /tmp/cred -c ls'));
  await wait(1500);
  assert(!(await views()).Projects.status.mounted, 'a detached disk came back by itself');
  await api('POST', `/disks/${disks.Projects.id}/attach`);
  await until('SMB', () => smb('Documents', 'ls').includes('Backup'));
  await refused('POST', `/disks/${disks['Pool A'].id}/detach`, {}, /detach pool/);
});

await step('Backup, damage, restore', async () => {
  const { name } = await api('POST', '/backup');
  const b = await (await call('GET', '/backup/' + name)).json();
  assert(!JSON.stringify(b).includes('pbkdf2') && b.state.disks.length === 5);
  const { shares } = await api('GET', '/shares');
  await api('DELETE', '/shares/' + shares.find((s) => s.name === 'Scans').id);
  await refused('POST', '/backup/restore', { ...b, state: { ...b.state, users: [...b.state.users, { name: 'www-data', desc: '', needsPassword: false }] } }, /system account/);
  await api('POST', '/backup/restore', b);
  assert((await api('GET', '/shares')).shares.find((s) => s.name === 'Scans').online);
  smb('Photos', 'ls'); // existing passwords keep working
});

let port;
const net = async () => { const n = await api('GET', '/network'); return { ...n, port: n.interfaces.find((i) => i.name === port) }; };
const answers = async () => (await fetch(URL_ + '/api/session', { headers: { cookie }, signal: AbortSignal.timeout(3000) })).ok;
const change = async (cfg) => { await api('PUT', '/network/' + port, cfg); await wait(3000); };
const settled = (what) => until(what, async () => (await answers()) && !(await api('GET', '/pulse')).network && (await net()), 90);
const waiting = () => until('the question', async () => (await answers()) && (await api('GET', '/pulse')).network, 60);
const kept = async () => { await waiting(); await api('POST', '/network/keep'); };
await step('Network: a wrong address is undone, also when xNas restarts', async () => {
  const n = await api('GET', '/network');
  const p = n.interfaces.find((i) => i.editable);
  if (!XNAS_REBOOT) { await page.goto(URL_ + '/network'); await page.getByText('This is a container').first().waitFor(); assert(!p && /container/.test(n.interfaces[0].why), 'a container has no network of its own to edit'); return 'skip'; }
  port = p.name;
  assert.equal(p.config.mode, 'dhcp');
  const wrong = { mode: 'static', address: '10.0.2.77/24', gateway: '10.0.2.2', dns: ['10.0.2.3'] };
  await refused('PUT', '/network/' + port, { ...wrong, gateway: '10.9.9.9' }, /gateway/);
  await refused('PUT', '/network/lo', wrong);
  await change({ ...wrong, seconds: 20 });
  assert(!(await answers().catch(() => false)), 'the address did not change');
  let s = await settled('the old address');
  assert.match(s.error, /Nobody confirmed/); assert.equal(s.port.config.mode, 'dhcp'); assert.deepEqual(s.port.addrs.filter((a) => a.includes('.')), p.addrs.filter((a) => a.includes('.')));
  sh('systemd-run -q --on-active=15 systemctl restart xnas-core');
  await change({ ...wrong, seconds: 600 });
  await until('loss of the connection', async () => !(await answers().catch(() => false)), 10);
  await until('sign-in after the restart', async () => (await answers()) && (await call('POST', '/login', { name: 'admin', password: PW })).ok, 90);
  s = await until('the old address after a restart', async () => { const x = await net(); return x.error && x; }, 60);
  assert.match(s.error, /restarted/); assert.equal(s.port.config.mode, 'dhcp');
  assert.match(sh('getent hosts deb.debian.org'), /debian/);
});

await step('Network: fixed address and DNS servers, set in the browser', async () => {
  if (!XNAS_REBOOT) return 'skip';
  await page.goto(URL_ + '/network');
  await page.getByLabel('Name', { exact: true }).fill('admin');
  await page.getByLabel('Password', { exact: true }).fill(PW);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.getByRole('button', { name: 'Edit ' + port }).click();
  const d = page.locator('dialog');
  await d.getByText('Fixed address', { exact: true }).click();
  assert.equal(await d.getByLabel('Gateway').inputValue(), '10.0.2.2');
  await d.getByLabel('DNS servers').fill('10.0.2.3, 1.1.1.1');
  await shot('network-edit');
  await d.getByRole('button', { name: 'Apply' }).click();
  await page.getByRole('button', { name: 'Keep settings' }).waitFor({ timeout: 60000 });
  await shot('network-keep');
  await page.getByRole('button', { name: 'Keep settings' }).click();
  await page.getByText('Network settings kept').waitFor();
  const n = await settled('the fixed address');
  assert.equal(n.port.config.mode, 'static'); assert.deepEqual(n.port.config.dns, ['10.0.2.3', '1.1.1.1']); assert.equal(n.port.config.address, '10.0.2.15/24');
  assert.match(sh('getent hosts deb.debian.org'), /debian/);
});

await step('Core restart and full reboot bring everything back', async () => {
  // Files deleted with xNas 0.1.0 move to the new folder.
  sh(`cd ${disks.Projects.mount}/shares/Documents; mkdir -p .xnas-bin/smb/maria/Old; echo old > .xnas-bin/smb/maria/Old/x.txt`);
  sh('systemctl restart xnas-core');
  await until('core', async () => (await call('POST', '/login', { name: 'admin', password: PW })).ok);
  await until('the upgrade', async () => (await api('GET', `/bin/${docs.id}?path=maria/Old`)).count === 1);
  assert(fails(`test -e ${disks.Projects.mount}/shares/Documents/.xnas-bin`));
  if (!XNAS_REBOOT) return;
  try { sh('systemctl reboot'); } catch { /* connection closes */ }
  await wait(5000);
  await until('server', async () => (await call('POST', '/login', { name: 'admin', password: PW })).ok, 180);
  await until('shares', async () => (await api('GET', '/shares')).shares.every((s) => s.online), 60);
  await until('SMB', () => smb('Media', 'ls').includes('Films') && smb('Photos', 'ls').includes('Trips'), 60);
  assert.equal(sh('systemctl --failed --no-legend --plain | grep -i xnas || true'), '');
});

await step('Network: DHCP with chosen DNS servers, then plain DHCP', async () => {
  if (!XNAS_REBOOT) return 'skip';
  assert.equal((await net()).port.config.mode, 'static', 'the fixed address did not survive the reboot');
  const servers = () => sh('cat /etc/resolv.conf; resolvectl dns 2>/dev/null || true');
  await change({ mode: 'dhcp', dns: ['1.1.1.1'] }); await kept();
  let n = await settled('DHCP');
  assert.equal(n.port.config.mode, 'dhcp'); assert.match(servers(), /1\.1\.1\.1/); assert(!servers().includes('10.0.2.3'), servers());
  await change({ mode: 'dhcp', dns: [] }); await kept();
  n = await settled('plain DHCP');
  if (/1\.1\.1\.1/.test(servers())) console.log(sh("ps axo pid,lstart,args | grep '[d]hc'; grep -v '^#' /etc/dhcpcd.conf /etc/dhcp/dhclient.conf; ls -l /etc/resolv.conf /run/dhcpcd /run/dhcpcd/hook-state/*; journalctl -o short-precise -b --no-pager | grep -iE 'dhc|ifup|ifdown|resolv' | tail -60; true"));
  assert(!servers().includes('1.1.1.1'), servers()); assert(servers().includes('10.0.2.3'), servers());
});

await step('Pool removal keeps the files', async () => {
  await api('DELETE', '/shares/' + media.id);
  await api('DELETE', '/pools/' + poolId);
  assert.equal(sh("find /srv/xnas/disks -path '*pool/Media/Films/*.bin' | wc -l"), '6');
});

await step('No script errors in the browser', async () => { assert.deepEqual(problems, []); });

await browser.close();
const bad = results.filter((r) => r[0] === 'FAIL').length;
const sum = ['| Result | Check |', '| --- | --- |', ...results.map(([r, t]) => `| ${r} | ${t} |`)].join('\n');
writeFileSync(`${out}/results.md`, sum + '\n');
console.log(`\n${results.filter((r) => r[0] === 'PASS').length} passed, ${bad} failed, ${results.filter((r) => r[0] === 'SKIP').length} skipped`);
process.exit(bad ? 1 : 0);
