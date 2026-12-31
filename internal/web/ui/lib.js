// Small helpers. Text always goes in as text, never as HTML.
export const base = document.querySelector('meta[name=base]').content;

export function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'value' || (k in el && typeof v !== 'string')) el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  add(el, kids);
  return el;
}
function add(el, kids) {
  for (const k of kids.flat(Infinity)) if (k !== null && k !== undefined && k !== false) el.append(k);
}
export function fill(el, ...kids) { el.replaceChildren(); add(el, kids); return el; }

const paths = {
  folder: 'M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V17a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z',
  file: 'M6 3h8l4 4v14H6zM14 3v4h4', text: 'M6 3h8l4 4v14H6zM14 3v4h4M9 12h6M9 16h6',
  image: 'M4 5h16v14H4zM4 16l4.5-4.5 4 4 2.5-2.5 5 5M15.5 9.5h.01', video: 'M3 6h12v12H3zM15 10.5l6-3.5v10l-6-3.5',
  audio: 'M9 18V6l10-2v12M9 18a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0M19 16a2.5 2.5 0 1 1-5 0 2.5 2.5 0 0 1 5 0',
  zip: 'M5 4h14v16H5zM12 4v3M12 9v2M10.5 13.5h3v3h-3z', upload: 'M12 16V4M7 9l5-5 5 5M4 16v4h16v-4', download: 'M12 4v12M7 11l5 5 5-5M4 16v4h16v-4',
  plus: 'M12 5v14M5 12h14', trash: 'M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13M10 11v5M14 11v5', move: 'M4 12h15M13 6l6 6-6 6', copy: 'M9 9h11v11H9zM5 15H4V4h11v1',
  pencil: 'M4 20l1-4L16 5l3 3L8 19z', link: 'M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1',
  more: 'M12 5.5v.01M12 12v.01M12 18.5v.01', close: 'M6 6l12 12M18 6L6 18', left: 'M15 5l-7 7 7 7', right: 'M9 5l7 7-7 7', up: 'M12 19V6M6 12l6-6 6 6',
  user: 'M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8M4 21a8 8 0 0 1 16 0',
  people: 'M9 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7M2.5 20a6.5 6.5 0 0 1 13 0M16 4.5a3.5 3.5 0 0 1 0 6.5M18 14.5a6.5 6.5 0 0 1 3.5 5.5', out: 'M10 4H5v16h5M15 8l4 4-4 4M19 12H9',
};
export function icon(name) {
  const ns = 'http://www.w3.org/2000/svg';
  const s = document.createElementNS(ns, 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('class', 'i');
  s.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS(ns, 'path');
  p.setAttribute('d', paths[name]);
  if (name === 'more') p.setAttribute('stroke-width', '3');
  s.append(p);
  return s;
}
export function btn(label, ic, onclick, cls = '', props = {}) {
  return h('button', { type: 'button', class: 'btn ' + cls, onclick, ...props }, ic && icon(ic), label);
}
export function iconBtn(label, ic, onclick, cls = '') {
  return h('button', { type: 'button', class: 'btn icon bare ' + cls, onclick, title: label, 'aria-label': label }, icon(ic));
}

export class Failed extends Error {
  constructor(status, message) { super(message); this.status = status; }
}
let onSignedOut = () => {};
export function whenSignedOut(fn) { onSignedOut = fn; }

export async function api(method, path, body, opt = {}) {
  let r;
  try {
    r = await fetch(base + path, { method, body: body === undefined ? undefined : JSON.stringify(body), headers: body === undefined ? {} : { 'Content-Type': 'application/json' } });
  } catch { throw new Failed(0, 'The server cannot be reached.'); }
  const data = r.headers.get('Content-Type')?.startsWith('application/json') ? await r.json() : null;
  if (!r.ok) {
    if (r.status === 401 && !opt.quiet) onSignedOut();
    throw new Failed(r.status, sentence(data?.error || 'The server answered with an error (' + r.status + ').'));
  }
  return data;
}
export const sentence = (s) => { s = s[0].toUpperCase() + s.slice(1); return /[.!?]$/.test(s) ? s : s + '.'; };

export function toast(text, bad) {
  const t = h('div', { class: 'toast' + (bad ? ' bad' : '') }, text);
  document.getElementById('toasts').append(t);
  setTimeout(() => t.remove(), bad ? 7000 : 3500);
}
export const oops = (e) => { if (e.status !== 401) toast(e.message, true); };

// ask shows a dialog with a form. submit may throw; the message is shown and
// the dialog stays open. The promise gives submit's result, or null.
export function ask({ title, body, ok = 'OK', bad, submit, wide }) {
  return new Promise((done) => {
    let result = null;
    const err = h('p', { class: 'error', role: 'alert' });
    const go = h('button', { class: 'btn main' + (bad ? ' danger' : ''), type: 'submit' }, ok);
    const d = h('dialog', { class: wide ? 'wide' : '', 'aria-label': title },
      h('form', {
        onsubmit: async (e) => {
          e.preventDefault();
          go.disabled = true;
          err.textContent = '';
          try { result = (await submit?.()) ?? true; d.close(); } catch (x) { err.textContent = x.message; }
          go.disabled = false;
        },
      }, h('h2', {}, title), body, err, h('div', { class: 'acts' }, btn('Cancel', null, () => d.close()), go)));
    d.addEventListener('close', () => { d.remove(); done(result); });
    document.body.append(d);
    d.showModal();
  });
}
export const field = (label, input, hint) => h('label', { class: 'field' }, label, input, hint && h('small', {}, hint));
export const tick = (label, checked, props = {}) => { const i = h('input', { type: 'checkbox', checked, ...props }); return { input: i, el: h('label', { class: 'tick' }, i, label) }; };

export function menu(anchor, items) {
  const close = () => { veil.remove(); m.remove(); removeEventListener('keydown', key, true); anchor.focus(); };
  const key = (e) => {
    const all = [...m.children];
    const at = all.indexOf(document.activeElement);
    if (e.key === 'Escape') { e.preventDefault(); close(); }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') { e.preventDefault(); all[(at + (e.key === 'ArrowDown' ? 1 : -1) + all.length) % all.length].focus(); }
  };
  const veil = h('div', { class: 'veil', onclick: close });
  const m = h('div', { class: 'menu', role: 'menu' }, items.filter(Boolean).map((i) => btn(i.label, i.icon, () => { close(); i.run(); }, i.bad ? 'bad' : '', { role: 'menuitem' })));
  if (!m.firstChild) return;
  document.body.append(veil, m);
  const a = anchor.getBoundingClientRect(), b = m.getBoundingClientRect();
  m.style.left = Math.max(8, Math.min(a.left, innerWidth - b.width - 8, Math.max(a.left, a.right - b.width))) + 'px';
  if (a.left + b.width > innerWidth - 8) m.style.left = Math.max(8, a.right - b.width) + 'px';
  m.style.top = (a.bottom + b.height + 8 > innerHeight ? Math.max(8, a.top - b.height) : a.bottom + 2) + 'px';
  addEventListener('keydown', key, true);
  m.firstChild.focus();
}

export function size(n) {
  if (n < 1000) return n + ' B';
  let u = -1;
  do { n /= 1000; u++; } while (n >= 999.5 && u < 4);
  return (n < 10 ? n.toFixed(1) : Math.round(n)) + ' ' + ['kB', 'MB', 'GB', 'TB', 'PB'][u];
}
const day = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium' });
const both = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });
export const when = (s) => both.format(new Date(s));
export const date = (s) => day.format(new Date(s));

export const join = (dir, name) => (dir === '/' ? '/' : dir + '/') + name;
export const parent = (p) => p.replace(/\/[^/]*$/, '') || '/';
export const leaf = (p) => p.slice(p.lastIndexOf('/') + 1);
export const esc = (p) => p.split('/').map(encodeURIComponent).join('/');
export const ext = (name) => (/\.([^.]+)$/.exec(name)?.[1] || '').toLowerCase();
const kinds = {
  image: 'png jpg jpeg jfif gif webp avif bmp ico', video: 'mp4 m4v webm ogv mov mkv', audio: 'mp3 m4a aac ogg oga opus flac wav', pdf: 'pdf', zip: 'zip tar gz tgz bz2 xz 7z rar zst',
  text: 'txt md log csv tsv json yaml yml toml ini conf cfg env xml html htm css js mjs ts tsx jsx py go rs c h cpp hpp java kt rb php sh bash zsh fish sql srt vtt svg tex diff patch gitignore dockerfile makefile',
};
const byExt = Object.create(null);
for (const [k, v] of Object.entries(kinds)) for (const e of v.split(' ')) byExt[e] = k;
export const kind = (name) => byExt[ext(name)] || byExt[name.toLowerCase().replace(/^\./, '')] || 'file';

export async function copyText(text, input) {
  try { await navigator.clipboard.writeText(text); } catch {
    input.focus(); input.select(); // plain http has no clipboard access
    if (!document.execCommand('copy')) { toast('Press Ctrl+C or Cmd+C to copy.'); return; }
  }
  toast('Link copied');
}
