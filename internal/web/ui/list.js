// The file list, used for own files and for public links.
import { btn, date, fill, h, icon, iconBtn, join, kind, size, when } from './lib.js';

let order = { by: 'name', down: false };
try { order = JSON.parse(localStorage.getItem('order')) || order; } catch { /* keep the default */ }
const names = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' });
const PAGE = 500;

const compare = {
  name: (a, b) => names.compare(a.name, b.name),
  size: (a, b) => a.size - b.size,
  modified: (a, b) => new Date(a.modified) - new Date(b.modified),
};
const sorted = (items) => [...items].sort((a, b) => (b.kind === 'dir') - (a.kind === 'dir') || (order.down ? -1 : 1) * (compare[order.by] || compare.name)(a, b) || compare.name(a, b));

// opt: dir, items, href(item), open(item, all), actions(item, anchor),
// onPick(names), empty, onDrag(el, item)
export function fileList(box, opt) {
  const picked = new Set();
  let filter = '';
  let shown = PAGE;
  const picking = () => opt.onPick?.([...picked]);

  function head(all) {
    const col = (id, label) => h('span', {}, h('button', {
      type: 'button', 'aria-pressed': String(order.by === id),
      onclick: () => { order = { by: id, down: order.by === id ? !order.down : id !== 'name' }; localStorage.setItem('order', JSON.stringify(order)); draw(); },
    }, label, order.by === id ? (order.down ? '↓' : '↑') : ''));
    const every = opt.onPick && h('input', {
      type: 'checkbox', 'aria-label': 'Select all', checked: all.length > 0 && all.every((i) => picked.has(i.name)),
      onchange: (e) => { picked.clear(); if (e.target.checked) all.forEach((i) => picked.add(i.name)); picking(); draw(); },
    });
    return h('div', { class: 'head' }, h('label', { class: 'pick' }, every), col('name', 'Name'), col('size', 'Size'), col('modified', 'Changed'), h('span'));
  }
  function item(i, all) {
    const dir = i.kind === 'dir';
    const odd = i.broken || i.kind === 'special';
    const k = i.kind === 'special' ? 'file' : kind(i.name);
    const note = i.broken ? 'link that leads nowhere' : i.kind === 'special' ? 'device or pipe' : dir ? date(i.modified) : size(i.size) + ' · ' + date(i.modified);
    const click = (e) => {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.button) return;
      e.preventDefault();
      if (!odd) opt.open(i, all);
    };
    const pick = opt.onPick && h('input', {
      type: 'checkbox', 'aria-label': 'Select ' + i.name, checked: picked.has(i.name),
      onchange: (e) => { picked[e.target.checked ? 'add' : 'delete'](i.name); el.classList.toggle('on', e.target.checked); picking(); },
    });
    const el = h('div', { class: 'item' + (dir ? ' dir' : '') + (i.broken ? ' broken' : '') + (picked.has(i.name) ? ' on' : '') },
      h('label', { class: 'pick' }, pick),
      h('a', { class: 'name', href: opt.href(i), title: odd ? note : undefined, onclick: click }, icon(dir ? 'folder' : k === 'pdf' ? 'text' : k), h('span', {}, i.name, h('small', {}, note))),
      h('span', { class: 'num soft size' }, dir || odd ? '' : size(i.size)),
      h('span', { class: 'num soft date', title: when(i.modified) }, date(i.modified)),
      opt.actions ? iconBtn('Actions for ' + i.name, 'more', (e) => opt.actions(i, e.currentTarget)) : h('span'));
    opt.onDrag?.(el, i);
    return el;
  }
  function draw() {
    const all = sorted(opt.items.filter((i) => i.name.toLowerCase().includes(filter)));
    fill(box, h('div', { class: 'list' }, all.length > 0 && head(all), all.slice(0, shown).map((i) => item(i, all)),
      !all.length && h('div', { class: 'empty' }, filter ? 'Nothing here matches.' : opt.empty),
      all.length > shown && h('div', { class: 'empty' }, btn('Show more (' + (all.length - shown) + ' left)', null, () => { shown += PAGE * 4; draw(); }))));
  }
  draw();
  return {
    filter: (s) => { filter = s.trim().toLowerCase(); shown = PAGE; draw(); },
    clear: () => { picked.clear(); picking(); draw(); },
    paths: () => [...picked].map((n) => join(opt.dir, n)),
  };
}

export function crumbs(dir, top, link, drop) {
  const parts = dir.split('/').filter(Boolean);
  if (!parts.length) return h('nav', { class: 'crumbs', 'aria-label': 'Folder' }, h('b', {}, top));
  const step = (p, name) => { const a = h('a', link(p), name); drop?.(a, p); return a; };
  const out = [step('/', top)];
  let p = '';
  parts.forEach((name, n) => { p += '/' + name; out.push(h('i', {}, '/'), n === parts.length - 1 ? h('b', {}, name) : step(p, name)); });
  return h('nav', { class: 'crumbs', 'aria-label': 'Folder' }, out);
}
