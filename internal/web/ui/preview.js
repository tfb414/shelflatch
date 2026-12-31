import { api, btn, fill, h, icon, iconBtn, join, kind, oops, size, toast } from './lib.js';
import { download } from './source.js';

// preview shows one file and lets the user step through its neighbours.
export function preview(src, dir, item, items, { canEdit, canRead = true, maxText = 1 << 20, changed, single } = {}) {
  const files = items.filter((i) => i.kind === 'file' && !i.broken);
  let at = files.indexOf(item);
  let dirty = false;
  const title = h('b', { class: 'grow' });
  const acts = h('div', { class: 'row' });
  const stage = h('div', { class: 'stage' });
  const leaving = () => !dirty || confirm('Discard your changes?');
  const step = (n) => { if (!leaving()) return; at = (at + n + files.length) % files.length; load(); };
  const close = () => { if (!leaving()) return; dirty = false; d.close(); };
  const d = h('dialog', { class: 'view', 'aria-label': 'Preview' }, h('div', { class: 'viewtop' }, title, acts,
    files.length > 1 && iconBtn('Previous file', 'left', () => step(-1)), files.length > 1 && iconBtn('Next file', 'right', () => step(1)), iconBtn('Close', 'close', close)), stage);
  d.addEventListener('cancel', (e) => { e.preventDefault(); close(); });
  d.addEventListener('close', () => { stage.replaceChildren(); d.remove(); });
  d.addEventListener('keydown', (e) => {
    if (/TEXTAREA|VIDEO|AUDIO/.test(e.target.tagName) || files.length < 2) return;
    if (e.key === 'ArrowLeft') step(-1);
    if (e.key === 'ArrowRight') step(1);
  });

  const path = () => (single ? '/' : join(dir, files[at].name));
  const none = (why) => h('div', { class: 'empty' }, icon('file'), h('p', {}, why), canRead && btn('Download', 'download', () => download(src.raw(path(), false)), 'main'));

  async function load() {
    dirty = false;
    const f = files[at];
    title.textContent = f.name;
    fill(acts, canRead && iconBtn('Download', 'download', () => download(src.raw(path(), false))));
    if (!canRead) return fill(stage, none('You may see this file but not open it.'));
    const url = src.raw(path(), true);
    const failed = () => { if (files[at] === f) fill(stage, none('This browser cannot show the file.')); };
    switch (kind(f.name)) {
      case 'image': return fill(stage, h('img', { src: url, alt: f.name, onerror: failed }));
      case 'video': return fill(stage, h('video', { src: url, controls: true, autoplay: true, playsinline: '', onerror: failed }));
      case 'audio': return fill(stage, h('audio', { src: url, controls: true, autoplay: true, onerror: failed }));
      case 'pdf':
        if (navigator.pdfViewerEnabled === false) return fill(stage, h('div', { class: 'empty' }, h('a', { class: 'btn main', href: url, target: '_blank' }, 'Open the PDF')));
        return fill(stage, h('iframe', { src: url, title: f.name }));
      case 'zip': return fill(stage, none('Archives cannot be opened here.'));
    }
    if (f.size > maxText) return fill(stage, none(kind(f.name) === 'text' ? 'This file is too large to show (' + size(f.size) + ').' : 'There is no preview for this kind of file.'));
    fill(stage, h('p', { class: 'soft' }, 'Loading...'));
    let t;
    try { t = await src.text(path()); } catch (e) {
      if (files[at] === f && d.isConnected) fill(stage, none(kind(f.name) === 'text' ? e.message : 'There is no preview for this kind of file.'));
      return;
    }
    if (files[at] !== f || !d.isConnected) return;
    fill(stage, h('pre', { tabindex: '0' }, t.text));
    if (canEdit) acts.prepend(btn('Edit', 'pencil', () => edit(f, t)));
  }

  function edit(f, t) {
    const crlf = t.text.includes('\r\n');
    const area = h('textarea', { spellcheck: 'false', 'aria-label': 'Content of ' + f.name, oninput: () => { dirty = true; } });
    area.value = t.text;
    const save = btn('Save', null, async () => {
      const text = crlf ? area.value.replace(/\n/g, '\r\n') : area.value;
      save.disabled = true;
      try {
        await api('PUT', '/api/text', { path: path(), text, tag: t.tag });
        f.size = new Blob([text]).size;
        toast('Saved');
        changed?.();
        load();
      } catch (e) { oops(e); }
      save.disabled = false;
    }, 'main');
    fill(acts, save);
    fill(stage, area);
    area.focus();
    area.setSelectionRange(0, 0);
    area.scrollTop = 0;
  }

  document.body.append(d);
  d.showModal();
  load();
}
