import { api, ask, btn, field, fill, h, icon, iconBtn, leaf, oops, tick, toast, when } from './lib.js';
import { me } from './app.js';
import { showLink } from './files.js';

const loading = () => h('p', { class: 'soft' }, 'Loading...');
const PERMS = [['download', 'Open and download'], ['create', 'Upload, copy, new folders'], ['modify', 'Edit and replace'], ['rename', 'Rename and move'], ['delete', 'Delete'], ['share', 'Create links'], ['admin', 'Admin: manage people']];

export async function links(main) {
  fill(main, loading());
  let all;
  try { all = await api('GET', '/api/shares'); } catch (e) { return oops(e); }
  const remove = async (s) => {
    if (!await ask({ title: 'Remove this link?', ok: 'Remove', bad: true, body: h('p', { class: 'soft' }, 'It stops working at once. The files stay.') })) return;
    try { await api('DELETE', '/api/shares/' + encodeURIComponent(s.id)); toast('Link removed'); } catch (e) { oops(e); }
    links(main);
  };
  const line = (s) => h('div', { class: 'line' }, icon('link'),
    h('div', { class: 'grow' }, h('b', {}, s.path === '/' ? 'Everything' : leaf(s.path)), h('div', { class: 'soft' }, s.path, s.mine ? '' : ' · by ' + s.owner, s.expires ? ' · until ' + when(s.expires) : ' · no end date')),
    s.password && h('span', { class: 'tag' }, 'password'), h('div', { class: 'row' }, btn('Show link', null, () => showLink(s.id)), btn('Remove', null, () => remove(s), 'bad')));
  fill(main, h('div', { class: 'stack' }, h('h1', {}, 'Links'), h('p', { class: 'soft' }, 'Files and folders that anyone with the link can open.'),
    all.length ? h('div', { class: 'lines' }, all.map(line)) : h('div', { class: 'list' }, h('div', { class: 'empty' }, 'No links yet. Open the menu beside a file and choose Share.'))));
}

function browser(agent) {
  const find = (list, other) => (list.find(([re]) => re.test(agent)) || [0, other])[1];
  const b = find([[/Edg\//, 'Edge'], [/OPR\//, 'Opera'], [/Firefox\//, 'Firefox'], [/Chrome\//, 'Chrome'], [/Safari\//, 'Safari']], agent.split('/')[0] || 'Unknown browser');
  const o = find([[/iPhone|iPad/, 'iOS'], [/Android/, 'Android'], [/Windows/, 'Windows'], [/Mac OS/, 'macOS'], [/Linux/, 'Linux']], '');
  return o ? b + ' on ' + o : b;
}
async function sessions(box, all) {
  let list;
  try { list = await api('GET', '/api/sessions' + (all ? '?all=1' : '')); } catch (e) { return oops(e); }
  const end = async (s) => { try { await api('DELETE', '/api/sessions/' + s.id); toast('Logged out'); } catch (e) { oops(e); } sessions(box, all); };
  fill(box, h('div', { class: 'lines' }, list.map((s) => h('div', { class: 'line' },
    h('div', { class: 'grow' }, h('b', {}, all ? s.user + ', ' : '', browser(s.agent)), h('div', { class: 'soft' }, s.addr + ' · last used ' + when(s.seen))),
    s.current ? h('span', { class: 'tag' }, 'this one') : btn('Log out', null, () => end(s), 'bad')))));
}

export function account(main) {
  const old = h('input', { type: 'password', autocomplete: 'current-password', required: true });
  const now = h('input', { type: 'password', autocomplete: 'new-password', required: true, minlength: String(me.minPassword) });
  const err = h('p', { class: 'error', role: 'alert' });
  const box = h('div');
  const change = async (e) => {
    e.preventDefault();
    err.textContent = '';
    try { await api('POST', '/api/password', { current: old.value, new: now.value }); toast('Password changed. Other browsers were logged out.'); account(main); } catch (x) { err.textContent = x.message; }
  };
  fill(main, h('div', { class: 'stack' }, h('h1', {}, me.name),
    me.passwordLogin && (me.lockPassword ? h('p', { class: 'soft' }, 'Your password can only be changed by an admin.') : h('form', { class: 'card stack', onsubmit: change },
      h('h2', {}, 'Change password'), field('Current password', old), field('New password', now, 'At least ' + me.minPassword + ' characters.'), err, h('div', {}, h('button', { class: 'btn main' }, 'Change password')))),
    me.passwordLogin && h('h2', {}, 'Where you are logged in'), me.passwordLogin && box, h('p', { class: 'soft' }, 'Shelflatch ' + me.version)));
  if (me.passwordLogin) sessions(box, false);
}

function rulesEditor(rules) {
  const box = h('div');
  const add = (r = { allow: false, regex: false, path: '' }) => {
    const hint = () => { path.placeholder = regex.value ? '\\.key$' : '/folder'; };
    const path = h('input', { value: r.path, 'aria-label': 'Path', spellcheck: 'false', autocapitalize: 'none' });
    const allow = h('select', { 'aria-label': 'Allow or deny' }, h('option', { value: '' }, 'Deny'), h('option', { value: '1', selected: r.allow }, 'Allow'));
    const regex = h('select', { 'aria-label': 'Kind of rule', onchange: hint }, h('option', { value: '' }, 'Path'), h('option', { value: '1', selected: r.regex }, 'Regex'));
    const row = h('div', { class: 'rule' }, allow, regex, path, iconBtn('Remove rule', 'close', () => row.remove()));
    hint();
    row.read = () => ({ allow: !!allow.value, regex: !!regex.value, path: path.value });
    box.append(row);
  };
  rules.forEach((r) => add(r));
  return { el: h('div', {}, box, btn('Add rule', 'plus', () => add())), value: () => [...box.children].map((r) => r.read()) };
}
const confirmField = () => {
  const i = h('input', { type: 'password', autocomplete: 'current-password', required: true });
  return { input: i, el: me.passwordLogin && field('Your own password, to confirm', i) };
};

export async function people(main) {
  fill(main, loading());
  let users, set;
  try { [users, set] = await Promise.all([api('GET', '/api/users'), api('GET', '/api/settings')]); } catch (e) { return oops(e); }
  const box = h('div');
  const again = () => people(main);

  async function edit(u) {
    const name = h('input', { value: u?.name || '', required: true, autocomplete: 'off', autocapitalize: 'none' });
    const scope = h('input', { value: u?.scope || '/', required: true, spellcheck: 'false', autocapitalize: 'none' });
    const pw = h('input', { type: 'text', autocomplete: 'off', required: !u, placeholder: u ? 'Leave as it is' : '' });
    const perm = PERMS.map(([k, label]) => [k, tick(label, u ? u.perm[k] : k !== 'admin')]);
    const dots = tick('Hide names that start with a dot', u?.hideDotfiles), lock = tick('May not change the password', u?.lockPassword), off = tick('Switched off: cannot log in, links stop', u?.disabled);
    const rules = rulesEditor(u?.rules || []);
    const mine = confirmField();
    const ok = await ask({
      title: u ? 'Change ' + u.name : 'Add a person', ok: u ? 'Save' : 'Add', wide: true,
      body: h('div', { class: 'stack' }, u?.note && h('p', { class: 'error' }, u.note), field('User name', name), field('Folder', scope, '/ is everything. /photos keeps this person inside photos.'), field('Password', pw, 'At least ' + me.minPassword + ' characters.'),
        h('div', {}, h('h3', {}, 'May'), h('div', { class: 'perms' }, perm.map(([, t]) => t.el))), h('div', {}, dots.el, lock.el, off.el),
        h('div', { class: 'stack' }, h('h3', {}, 'Rules'), h('p', { class: 'soft' }, 'Read from top to bottom; the last one that fits decides. Paths start at this person\'s folder.'), rules.el), mine.el),
      submit: () => api(u ? 'PUT' : 'POST', '/api/users' + (u ? '/' + u.id : ''), {
        name: name.value, scope: scope.value, password: pw.value, perm: Object.fromEntries(perm.map(([k, t]) => [k, t.input.checked])), rules: rules.value(),
        hideDotfiles: dots.input.checked, lockPassword: lock.input.checked, disabled: off.input.checked, currentPassword: mine.input.value,
      }),
    });
    if (ok) { toast(u ? 'Saved. ' + name.value + ' has to log in again.' : name.value + ' added'); again(); }
  }
  async function remove(u) {
    const mine = confirmField();
    const submit = () => api('DELETE', '/api/users/' + u.id, { currentPassword: mine.input.value });
    if (await ask({ title: 'Delete ' + u.name + '?', ok: 'Delete', bad: true, body: h('div', { class: 'stack' }, h('p', { class: 'soft' }, 'The account and its links are removed. The files stay.'), mine.el), submit })) again();
  }
  async function everyone() {
    const rules = rulesEditor(set.rules), mine = confirmField();
    const submit = () => api('PUT', '/api/settings', { rules: rules.value(), currentPassword: mine.input.value });
    if (await ask({ title: 'Rules for everyone', ok: 'Save', wide: true, body: h('div', { class: 'stack' }, h('p', { class: 'soft' }, 'These come before each person\'s own rules. They apply to admins too.'), rules.el, mine.el), submit })) { toast('Rules saved'); again(); }
  }
  const may = (p) => { const on = PERMS.filter(([k]) => p[k] && k !== 'admin').map(([k]) => k); return on.length === 6 ? 'full access' : on.join(', ') || 'look only'; };
  const line = (u) => h('div', { class: 'line' }, h('div', { class: 'grow' }, h('b', {}, u.name), h('div', { class: 'soft' }, u.scope === '/' ? 'all files' : u.scope, ' · ', may(u.perm), u.rules.length ? ' · ' + u.rules.length + (u.rules.length === 1 ? ' rule' : ' rules') : '')),
    u.disabled && h('span', { class: 'tag off' }, 'switched off'), u.perm.admin && h('span', { class: 'tag' }, 'admin'),
    h('div', { class: 'row' }, btn('Change', null, () => edit(u)), u.id !== me.id && btn('Delete', null, () => remove(u), 'bad')));
  fill(main, h('div', { class: 'stack' }, h('div', { class: 'row' }, h('h1', { class: 'grow' }, 'People'), btn('Add a person', 'plus', () => edit(), 'main')),
    h('div', { class: 'lines' }, users.map(line)),
    h('div', { class: 'row' }, h('h2', { class: 'grow' }, 'Rules for everyone'), btn('Change', null, everyone)),
    set.rules.length ? h('div', { class: 'lines' }, set.rules.map((r) => h('div', { class: 'line' }, h('span', { class: 'tag' }, r.allow ? 'allow' : 'deny'), h('code', {}, (r.regex ? 'regex ' : '') + r.path)))) : h('p', { class: 'soft' }, 'None.'),
    me.passwordLogin && h('h2', {}, 'Logged in now'), me.passwordLogin && box));
  if (me.passwordLogin) sessions(box, true);
}
