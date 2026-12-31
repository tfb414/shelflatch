// The page behind a public link.
import { api, base, btn, esc, field, fill, h, icon, join, kind, size, when } from './lib.js';
import { download, shared } from './source.js';
import { crumbs, fileList } from './list.js';
import { preview } from './preview.js';
import { go } from './app.js';

export function visitor(app, rest) {
  const [id, ...more] = rest.split('/');
  const dir = '/' + more.filter(Boolean).join('/');
  const src = shared(id);
  const url = (p) => '/share/' + encodeURIComponent(id) + (p === '/' ? '' : esc(p));
  const main = h('main');
  document.title = 'Shared files';
  fill(app, h('div', { class: 'public' }, h('header', { class: 'top' }, h('span', { class: 'brand' }, h('img', { src: new URL('icon.svg', import.meta.url).href, alt: '' }), 'Shared with you')), main));

  function locked() {
    const pw = h('input', { type: 'password', required: true, autocomplete: 'off' });
    const err = h('p', { class: 'error', role: 'alert' });
    fill(app, h('div', { class: 'door' }, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        err.textContent = '';
        try { await api('POST', '/api/public/unlock/' + encodeURIComponent(id), { password: pw.value }, { quiet: true }); visitor(app, rest); } catch (x) { err.textContent = x.message; pw.select(); }
      },
    }, h('h1', {}, 'This link has a password'), field('Password', pw), err, h('button', { class: 'btn main' }, 'Open'))));
    pw.focus();
  }

  async function load() {
    let r;
    try { r = await src.info(dir); } catch (e) {
      if (e.status === 401) return locked();
      fill(main, h('div', { class: 'list' }, h('div', { class: 'empty' }, h('h1', {}, 'This link does not work'), h('p', {}, e.status === 404 ? 'It may have expired, or its owner removed it.' : e.message))));
      return;
    }
    document.title = r.item.name;
    if (!r.items) {
      const f = r.item, k = kind(f.name);
      fill(main, h('div', { class: 'card stack' }, h('div', { class: 'row' }, icon(k === 'pdf' ? 'text' : k), h('h1', { class: 'grow' }, f.name)), h('p', { class: 'soft' }, size(f.size) + ', changed ' + when(f.modified)),
        h('div', { class: 'row wrap' }, btn('Download', 'download', () => download(src.raw(dir)), 'main'), k !== 'zip' && btn('View', null, () => preview(src, dir, f, [f], { single: true })))));
      return;
    }
    const box = h('div');
    fill(main, crumbs(dir, dir === '/' ? r.item.name : 'Top', (p) => ({ href: base + url(p), 'data-go': url(p) })),
      h('div', { class: 'tools' }, btn('Download everything here', 'download', () => download(src.raw(dir)), 'main')), box);
    fileList(box, {
      dir, items: r.items, empty: 'This folder is empty.',
      href: (i) => (i.kind === 'dir' ? base + url(join(dir, i.name)) : src.raw(join(dir, i.name), true)),
      open: (i, all) => (i.kind === 'dir' ? go(url(join(dir, i.name))) : preview(src, dir, i, all)),
    });
  }
  load();
}
