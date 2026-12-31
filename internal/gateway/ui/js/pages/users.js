import { h, get, post, put, del, card, button, iconButton, menu, dialog, confirm, field, input, empty, toast, badge, table, cell, actions, fill, add } from '../lib.js';

export default async function (ctx) {
  const body = h('div', { class: 'stack' });
  const load = async () => {
    const r = await get('/users');
    if (!ctx.alive()) return;
    fill(body,
      card('Network users', { note: 'Sign in to SMB shares only' }, r.users.length ? table(['User', 'Access', ''], r.users.map((u) => {
        const more = iconButton('more', 'Actions for ' + u.name, () => menu(more, [{ label: 'Edit', run: () => edit(u) }, '-', { label: 'Delete user', danger: true, run: async () => { if (await confirm(`Delete ${u.name}?`, 'Files that this user created stay in place.', 'Delete user', true, () => del('/users/' + u.name))) load(); } }]));
        return h('tr', {}, cell('User', h('b', {}, u.name), u.desc && h('small', {}, u.desc), u.needsPassword && badge('Needs a password', 'warn')), cell('Access', u.shares.length ? u.shares.map((s) => badge(s.name + (s.write ? '' : ' (read)'))) : h('span', { class: 'muted' }, 'No shares')), actions(more));
      })) : empty('No users yet', 'Each person gets a name and password for the shares you choose.')),
      card('Administrators', { note: 'Sign in to this website' }, h('div', { class: 'rows' }, r.admins.map((a) => h('div', { class: 'row' }, h('b', {}, a), h('small', {}, 'Full control'))))));
  };
  const edit = async (u) => {
    const name = input(u?.name || '', { placeholder: 'maria' }), desc = input(u?.desc || ''), pw = input('', { type: 'password', autocomplete: 'new-password' });
    if (await dialog(u ? 'Edit ' + u.name : 'Add user', h('div', { class: 'stack' }, !u && field('Name', name, 'Lowercase letters, digits, - and _.'), field('Description', desc), field(u ? 'New password' : 'Password', pw, u ? 'Leave empty to keep the current one.' : 'At least 10 characters.')), {
      ok: u ? 'Save' : 'Add user', submit: () => u ? put('/users/' + u.name, { desc: desc.value, password: pw.value }) : post('/users', { name: name.value.trim(), desc: desc.value, password: pw.value }),
    })) { toast('User saved'); load(); }
  };
  add(ctx.root, ctx.head('Users', 'Who can open the shares', button('Add user', () => edit(null), { icon: 'plus', kind: 'primary' })), body);
  await load();
}
