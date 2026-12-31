import { api, base, btn, field, fill, h, icon, oops, whenSignedOut } from './lib.js';
import { files } from './files.js';
import { account, links, people } from './pages.js';
import { visitor } from './visitor.js';
import { stopUploads, uploading } from './upload.js';

const app = document.getElementById('app');
const logo = new URL('icon.svg', import.meta.url).href;
export let me = null;
let leave = () => {};
const closeAll = () => document.querySelectorAll('dialog').forEach((d) => d.close());

export function go(path) { history.pushState(null, '', base + path); show(); }
addEventListener('popstate', () => { closeAll(); show(); });
addEventListener('beforeunload', (e) => { if (uploading()) e.preventDefault(); });
document.addEventListener('click', (e) => {
  const a = e.target.closest('a[data-go]');
  if (!a || e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  e.preventDefault();
  go(a.getAttribute('data-go'));
});

function login() {
  me = null;
  leave();
  leave = () => {};
  document.title = 'Log in - Shelflatch';
  const user = h('input', { name: 'username', autocomplete: 'username', autocapitalize: 'none', spellcheck: 'false', required: true });
  const pw = h('input', { name: 'password', type: 'password', autocomplete: 'current-password', required: true });
  const err = h('p', { class: 'error', role: 'alert' });
  const ok = h('button', { class: 'btn main' }, 'Log in');
  fill(app, h('div', { class: 'door' }, h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      ok.disabled = true;
      err.textContent = '';
      try { me = await api('POST', '/api/login', { username: user.value, password: pw.value }, { quiet: true }); show(); } catch (x) {
        err.textContent = x.message;
        pw.value = '';
        pw.focus();
      }
      ok.disabled = false;
    },
  }, h('div', { class: 'row' }, h('img', { src: logo, alt: '' }), h('h1', {}, 'Shelflatch')), field('User name', user), field('Password', pw), err, ok)));
  user.focus();
}
whenSignedOut(() => { stopUploads(); closeAll(); login(); });

function frame(tab) {
  const t = (id, path, ic, label) => h('a', { href: base + path, 'data-go': path, 'aria-current': tab === id && 'page' }, icon(ic), label);
  const main = h('main');
  const out = async () => {
    try { await api('POST', '/api/logout'); } catch (e) { return oops(e); }
    stopUploads();
    login();
  };
  fill(app, h('header', { class: 'top' },
    h('a', { class: 'brand', href: base + '/files/', 'data-go': '/files/' }, h('img', { src: logo, alt: '' }), 'Shelflatch'),
    h('nav', { class: 'tabs', 'aria-label': 'Sections' }, t('files', '/files/', 'folder', 'Files'), me.perm.share && me.perm.download && t('links', '/links', 'link', 'Links'),
      me.perm.admin && t('people', '/people', 'people', 'People'), t('account', '/account', 'user', 'Account')),
    me.passwordLogin && h('div', { class: 'who' }, btn(h('span', { class: 'label' }, 'Log out'), 'out', out, 'bare', { title: 'Log out ' + me.name, 'aria-label': 'Log out' }))), main);
  return main;
}

async function show() {
  leave();
  leave = () => {};
  let p;
  try { p = decodeURIComponent(location.pathname.slice(base.length)); } catch { p = '/'; }
  if (p.startsWith('/share/')) { visitor(app, p.slice(7)); return; }
  if (!me) {
    try { me = await api('GET', '/api/me', undefined, { quiet: true }); } catch (e) {
      if (e.status === 401) {
        const hello = await api('GET', '/api/hello', undefined, { quiet: true }).catch(() => ({ login: 'password' }));
        if (hello.login === 'password') return login();
      }
      fill(app, h('div', { class: 'door' }, h('p', {}, e.message)));
      return;
    }
  }
  const page = { '/links': ['Links', links], '/account': ['Account', account], ...(me.perm.admin && { '/people': ['People', people] }) }[p];
  if (page) {
    document.title = page[0] + ' - Shelflatch';
    page[1](frame(p.slice(1)));
    return;
  }
  leave = files(frame('files'), p.startsWith('/files/') ? p.slice(6).replace(/\/+$/, '') || '/' : '/');
}
show();
