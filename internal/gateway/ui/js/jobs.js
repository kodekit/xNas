import { h, get, post, dialog, button, guard, duration, ago, status, toast, isZero } from './lib.js';

const tone = { running: 'info', done: 'ok', failed: 'bad', cancelled: 'warn' };
const word = { running: 'Running', done: 'Completed', failed: 'Failed', cancelled: 'Cancelled' };
const took = (j) => duration(((isZero(j.ended) ? new Date() : new Date(j.ended)) - new Date(j.started)) / 1000);

export const jobRow = (j) => h('button', { type: 'button', class: 'job-row', onclick: () => showJob(j.id) },
  h('span', { class: 'job-title' }, h('b', {}, j.title), h('small', {}, j.error || ago(j.started))), status(word[j.state], tone[j.state]), h('small', { class: 'num' }, took(j)));

export async function showJob(id) {
  const bar = h('i'), meter = h('div', { class: 'meter', hidden: true }, bar), info = h('div', { class: 'inline' }), log = h('pre', { class: 'log', tabIndex: 0, 'aria-label': 'Output' }), err = h('p', { class: 'form-error' });
  let t, open = true;
  const stop = button('Stop', () => guard(() => post(`/jobs/${id}/stop`), stop), { kind: 'danger-soft' });
  const draw = async () => {
    let j;
    try { j = await get('/jobs/' + id); } catch { if (open) t = setTimeout(draw, 3000); return; }
    if (!open) return;
    title.textContent = j.title;
    info.replaceChildren(status(word[j.state], tone[j.state]), h('span', { class: 'muted' }, took(j)));
    stop.hidden = j.state !== 'running' || !j.canStop;
    meter.hidden = j.state !== 'running' || j.progress < 0;
    bar.style.width = j.progress + '%';
    err.textContent = j.error || '';
    const end = log.scrollTop + log.clientHeight >= log.scrollHeight - 8;
    log.textContent = (j.log || []).join('\n') || 'No output.';
    if (end) log.scrollTop = log.scrollHeight;
    if (j.state === 'running') t = setTimeout(draw, 1000);
  };
  const title = h('h3', {});
  draw();
  await dialog('Job', h('div', { class: 'stack' }, title, h('div', { class: 'inline between' }, info, stop), meter, err, log), { view: true, wide: true, closed: () => { open = false; clearTimeout(t); } });
}

// follow waits for a job to finish and reports the result once.
export async function follow(job, done) {
  if (!job?.id) { done?.(); return; }
  document.dispatchEvent(new CustomEvent('job', { detail: { id: job.id } }));
  for (;;) {
    await new Promise((r) => setTimeout(r, 900));
    let j;
    try { j = await get('/jobs/' + job.id); } catch (e) { if (e.status === 401 || e.status === 404) return; continue; }
    if (j.state === 'running') continue;
    toast(j.state === 'done' ? `${j.title}: completed` : `${j.title}: ${j.error}`, j.state === 'done' ? 'ok' : 'bad');
    document.dispatchEvent(new CustomEvent('job', { detail: { id: job.id } }));
    done?.(j);
    return j;
  }
}
