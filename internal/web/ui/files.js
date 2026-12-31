import { api, ask, base, btn, copyText, esc, field, fill, h, icon, iconBtn, join, leaf, menu, oops, parent, toast } from './lib.js';
import { go, me } from './app.js';
import { download, own } from './source.js';
import { crumbs, fileList } from './list.js';
import { preview } from './preview.js';
import { fromDrop, onUploaded, upload } from './upload.js';

const MOVING = 'application/x-shelflatch';
const url = (p) => '/files' + (p === '/' ? '/' : esc(p));
const link = (p) => ({ href: base + url(p), 'data-go': url(p) });

export function files(main, dir) {
  document.title = (dir === '/' ? 'Files' : leaf(dir)) + ' - Shelflatch';
  const can = me.perm;
  let items = [];
  let list = null;
  let gone = false;
  const box = h('div', {}, h('div', { class: 'list' }, h('div', { class: 'empty' }, 'Loading...')));
  const bar = h('div', { class: 'bar', hidden: true });
  const search = h('input', { type: 'search', placeholder: 'Filter this folder', 'aria-label': 'Filter this folder', oninput: () => list?.filter(search.value) });
  const picker = (props) => {
    const i = h('input', { type: 'file', multiple: true, hidden: true, ...props, onchange: () => { upload(dir, [...i.files].map((file) => ({ file, path: file.webkitRelativePath || file.name }))); i.value = ''; } });
    return i;
  };
  const pickFiles = picker({}), pickFolder = picker({ webkitdirectory: '' });
  const uploadMenu = (e) => menu(e.currentTarget, [{ label: 'Files', icon: 'file', run: () => pickFiles.click() }, { label: 'A whole folder', icon: 'folder', run: () => pickFolder.click() }]);
  fill(main, crumbs(dir, 'Files', link, can.rename && dropOn),
    h('div', { class: 'tools' }, can.create && btn('Upload', 'upload', uploadMenu, 'main'), can.create && btn('New folder', 'plus', newFolder), search), pickFiles, pickFolder, box, bar);

  async function load() {
    try { items = await own.list(dir); } catch (e) {
      if (gone || e.status === 401) return;
      fill(box, h('div', { class: 'list' }, h('div', { class: 'empty' }, h('p', {}, e.message), dir !== '/' && h('a', { class: 'btn', ...link(parent(dir)) }, icon('up'), 'Go up'))));
      return;
    }
    if (gone) return;
    pick([]);
    list = fileList(box, {
      dir, items, onPick: pick, onDrag: can.rename && drag,
      href: (i) => (i.kind === 'dir' ? base + url(join(dir, i.name)) : own.raw(join(dir, i.name), true)),
      open: (i, all) => (i.kind === 'dir' ? go(url(join(dir, i.name))) : preview(own, dir, i, all, { canRead: can.download, canEdit: can.modify, maxText: me.maxText, changed: load })),
      actions: (i, a) => menu(a, actions([join(dir, i.name)], i)),
      empty: h('div', { class: 'stack' }, h('p', {}, 'This folder is empty.'), can.create && h('p', {}, 'Drop files here, or press Upload.')),
    });
    if (search.value) list.filter(search.value);
  }

  function actions(sel, one) {
    const plain = !one || (!one.broken && one.kind !== 'special');
    const single = sel.length === 1;
    return [
      can.download && plain && { label: 'Download', icon: 'download', run: () => download(one?.kind === 'file' ? own.raw(sel[0]) : own.zip(sel)) },
      single && can.share && can.download && plain && { label: 'Share', icon: 'link', run: () => share(sel[0]) },
      single && can.rename && { label: 'Rename', icon: 'pencil', run: () => rename(sel[0]) },
      can.rename && { label: 'Move', icon: 'move', run: () => relocate(sel, 'move') },
      can.create && plain && { label: 'Copy', icon: 'copy', run: () => relocate(sel, 'copy') },
      can.delete && { label: 'Delete', icon: 'trash', bad: true, run: () => remove(sel) },
    ].filter(Boolean);
  }
  function pick(names) {
    bar.hidden = !names.length;
    if (!names.length) return;
    const one = names.length === 1 ? items.find((i) => i.name === names[0]) : null;
    fill(bar, h('b', {}, names.length + ' selected'), actions(names.map((n) => join(dir, n)), one).map((a) => btn(a.label, a.icon, a.run)), iconBtn('Clear selection', 'close', () => list.clear()));
  }

  // each runs a step for every path, and says what failed.
  async function each(sel, step, word) {
    let bad = 0;
    for (const p of sel) {
      try { await step(p); } catch (e) {
        if (e.status === 401) return;
        bad++;
        toast(leaf(p) + ': ' + e.message, true);
      }
    }
    if (sel.length - bad) toast((sel.length === 1 ? leaf(sel[0]) : sel.length - bad + ' items') + ' ' + word);
    load();
  }
  const nameField = (value) => {
    const i = h('input', { value, required: true, autocomplete: 'off', maxlength: '255' });
    setTimeout(() => { i.focus(); const dot = value.lastIndexOf('.'); i.setSelectionRange(0, dot > 0 ? dot : value.length); });
    return i;
  };
  const checked = (n) => { if (!n.trim() || n === '.' || n === '..' || n.includes('/')) throw new Error('That name cannot be used.'); return n; };
  async function newFolder() {
    const n = nameField('');
    if (await ask({ title: 'New folder', ok: 'Create', body: field('Name', n), submit: () => api('POST', '/api/mkdir', { path: join(dir, checked(n.value)) }) })) load();
  }
  async function rename(p) {
    const n = nameField(leaf(p));
    const submit = () => { const to = join(dir, checked(n.value)); return to === p || api('POST', '/api/move', { from: p, to, overwrite: false }); };
    if (await ask({ title: 'Rename', ok: 'Rename', body: field('New name', n), submit })) load();
  }
  async function remove(sel) {
    const what = sel.length === 1 ? leaf(sel[0]) : sel.length + ' items';
    if (await ask({ title: 'Delete ' + what + '?', ok: 'Delete', bad: true, body: h('p', { class: 'soft' }, 'This cannot be undone.') })) each(sel, (p) => api('DELETE', '/api/files?path=' + encodeURIComponent(p)), 'deleted');
  }
  async function relocate(sel, how) {
    const to = await chooseFolder(how === 'move' ? 'Move to' : 'Copy to', how === 'move' ? 'Move here' : 'Copy here', dir);
    if (to) send(sel, to, how);
  }
  function send(sel, to, how) {
    return each(sel, async (p) => {
      const body = { from: p, to: join(to, leaf(p)), overwrite: false };
      try { await call(how, body); } catch (e) {
        if (e.status !== 409 || !/already exists/.test(e.message) || body.from === body.to) throw e;
        if (!can.modify || !await ask({ title: leaf(p) + ' is already there', ok: 'Replace', bad: true, body: h('p', { class: 'soft' }, 'Replace the one in ' + (to === '/' ? 'Files' : leaf(to)) + '?') })) throw new Error('Skipped.');
        await call(how, { ...body, overwrite: true });
      }
    }, how === 'move' ? 'moved' : 'copied');
  }
  async function call(how, body) {
    const r = await api('POST', '/api/' + how, body);
    if (r?.skipped) toast(r.skipped + ' special files were left out.');
  }

  // dragging inside the list moves things
  function drag(el, i) {
    el.draggable = true;
    el.addEventListener('dragstart', (e) => {
      const p = join(dir, i.name), sel = list.paths();
      e.dataTransfer.setData(MOVING, JSON.stringify(sel.includes(p) ? sel : [p]));
      e.dataTransfer.effectAllowed = 'move';
    });
    if (i.kind === 'dir') dropOn(el, join(dir, i.name));
  }
  function dropOn(el, to) {
    const mine = (e) => e.dataTransfer.types.includes(MOVING);
    el.addEventListener('dragover', (e) => { if (mine(e)) { e.preventDefault(); el.classList.add('over'); } });
    el.addEventListener('dragleave', () => el.classList.remove('over'));
    el.addEventListener('drop', (e) => {
      el.classList.remove('over');
      if (!mine(e)) return;
      e.preventDefault();
      const sel = JSON.parse(e.dataTransfer.getData(MOVING)).filter((p) => p !== to);
      if (sel.length) send(sel, to, 'move');
    });
  }
  // dropping files from the computer uploads them
  const outside = (e) => can.create && e.dataTransfer?.types.includes('Files');
  const on = {
    dragover: (e) => { if (outside(e)) { e.preventDefault(); document.body.classList.add('drop'); } },
    dragleave: (e) => { if (!e.relatedTarget) document.body.classList.remove('drop'); },
    drop: async (e) => {
      document.body.classList.remove('drop');
      if (!outside(e)) return;
      e.preventDefault();
      const got = await fromDrop(e.dataTransfer);
      upload(dir, got.files);
      for (const d of got.dirs) await makeDirs(dir, d);
      if (got.dirs.length) load();
    },
  };
  for (const [k, fn] of Object.entries(on)) addEventListener(k, fn);
  let timer;
  onUploaded((where) => { if (where === dir || where.startsWith(dir === '/' ? '/' : dir + '/')) { clearTimeout(timer); timer = setTimeout(load, 250); } });
  load();
  return () => { gone = true; clearTimeout(timer); onUploaded(() => {}); for (const [k, fn] of Object.entries(on)) removeEventListener(k, fn); };
}

async function makeDirs(dir, rel) {
  let p = dir;
  for (const n of rel.split('/')) {
    p = join(p, n);
    try { await api('POST', '/api/mkdir', { path: p }); } catch (e) { if (e.status !== 409) return oops(e); }
  }
}

function chooseFolder(title, ok, start) {
  let at = start;
  const where = h('b'), box = h('div', { class: 'folders' });
  async function load(p) {
    let items;
    try { items = await own.list(p); } catch (e) { return oops(e); }
    at = p;
    where.textContent = p === '/' ? 'Files' : p;
    const dirs = items.filter((i) => i.kind === 'dir').sort((a, b) => a.name.localeCompare(b.name));
    fill(box, p !== '/' && btn('Up', 'up', () => load(parent(p))), dirs.map((i) => btn(i.name, 'folder', () => load(join(p, i.name)))), !dirs.length && h('p', { class: 'empty' }, 'No folders in here.'));
  }
  load(at);
  return ask({ title, ok, body: h('div', { class: 'stack' }, where, box), submit: () => at });
}

async function share(p) {
  const pw = h('input', { type: 'text', autocomplete: 'off', placeholder: 'No password', maxlength: '72' });
  const end = h('select', {}, [['0', 'Never'], ['1', 'After a day'], ['7', 'After a week'], ['30', 'After 30 days'], ['365', 'After a year']].map(([v, t]) => h('option', { value: v, selected: v === '7' }, t)));
  const made = await ask({
    title: 'Share ' + leaf(p), ok: 'Create link',
    body: h('div', { class: 'stack' }, h('p', { class: 'soft' }, 'Anyone with the link can look and download. They cannot change anything.'), field('Password', pw), field('Stops working', end)),
    submit: () => api('POST', '/api/shares', { path: p, password: pw.value, ...(end.value !== '0' && { expires: new Date(Date.now() + end.value * 864e5).toISOString() }) }),
  });
  if (made) showLink(made.id);
}
export function showLink(id) {
  const i = h('input', { readonly: '', value: location.origin + base + '/share/' + encodeURIComponent(id), 'aria-label': 'Link', onfocus: () => i.select() });
  const d = h('dialog', { 'aria-label': 'Link' }, h('div', { class: 'stack' }, h('h2', {}, 'Share this link'), i, h('div', { class: 'acts' }, btn('Close', null, () => d.close()), btn('Copy link', 'copy', () => copyText(i.value, i), 'main'))));
  d.addEventListener('close', () => d.remove());
  document.body.append(d);
  d.showModal();
}
