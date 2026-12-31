// Uploads in pieces, so that a lost connection costs seconds and not the file.
import { api, base, ask, fill, h, iconBtn, join, leaf, parent, sentence, size } from './lib.js';

let piece = 8 << 20; // halved if something on the way refuses pieces of this size
const AT_ONCE = 2;
let jobs = [];
let running = 0;
let panel = null;
let choice = null; // for the rest of this batch
let asking = Promise.resolve();
let done = () => {};

export const uploading = () => jobs.some((j) => j.state === 'wait' || j.state === 'run');
export function onUploaded(fn) { done = fn; }
export function stopUploads() { jobs.forEach(cancel); jobs = []; draw(); }

export function upload(dir, files) {
  if (!uploading()) { jobs = jobs.filter((j) => j.state === 'bad'); choice = null; }
  for (const f of files) jobs.push({ file: f.file, path: join(dir, f.path), at: 0, state: 'wait' });
  pump();
}

function pump() {
  while (running < AT_ONCE) {
    const j = jobs.find((x) => x.state === 'wait');
    if (!j) break;
    running++;
    j.state = 'run';
    run(j).then(() => { if (j.state === 'run') j.state = 'ok'; }, (e) => { if (j.state !== 'off') { j.state = 'bad'; j.why = e.message; } })
      .finally(() => { running--; done(parent(j.path)); pump(); });
  }
  draw();
}

function numbered(p, n) {
  const name = leaf(p), dot = name.lastIndexOf('.');
  return join(parent(p), dot > 0 ? name.slice(0, dot) + ' (' + n + ')' + name.slice(dot) : name + ' (' + n + ')');
}

async function begin(j) {
  const wanted = j.path;
  let both = false, over = false;
  for (let n = 1; n < 1000;) {
    try {
      return await api('POST', '/api/uploads', { path: j.path, size: j.file.size, overwrite: over });
    } catch (e) {
      if (e.status !== 409 || over) throw e;
    }
    if (!both) {
      const c = choice || await (asking = asking.then(() => choice || clash(j)));
      if (c === 'replace') { over = true; continue; }
      if (c === 'skip') { j.state = 'off'; throw new Error('Skipped'); }
      both = true;
    }
    j.path = numbered(wanted, n++);
  }
  throw new Error('No free name was found.');
}
async function clash(j) {
  const all = h('input', { type: 'checkbox' });
  const pick = h('select', { 'aria-label': 'What to do' }, h('option', { value: 'both' }, 'Keep both'), h('option', { value: 'replace' }, 'Replace the old file'), h('option', { value: 'skip' }, 'Skip this file'));
  const c = await ask({ title: leaf(j.path) + ' is already there', ok: 'Continue', body: h('div', { class: 'stack' }, pick, h('label', { class: 'tick' }, all, 'Do the same for the rest')), submit: () => pick.value }) || 'skip';
  if (all.checked) choice = c;
  return c;
}

const wait = (ms) => new Promise((r) => setTimeout(r, ms));

async function run(j) {
  const s = await begin(j);
  if (s.done) { j.at = j.file.size; return; }
  j.id = s.id;
  let tries = 0;
  while (j.state === 'run') {
    try {
      const r = await send(j);
      if (!Number.isFinite(r.offset)) throw Object.assign(new Error('The connection was lost.'), { status: 0 });
      tries = 0;
      j.at = r.offset;
      if (r.done) return;
    } catch (e) {
      if (j.state !== 'run') return;
      if (e.tooBig && piece > 1 << 18) {
        piece = Math.max(1 << 18, Math.floor(Math.min(piece, e.tooBig) / 2));
        try { j.at = (await api('GET', '/api/uploads/' + j.id)).offset; continue; } catch { /* handled like any loss */ }
      }
      const lost = e.status === 0 || e.status === 408 || e.status >= 502 && e.status <= 504 || (e.status === 409 && /busy|position/i.test(e.message));
      if (!lost || ++tries > 10) { drop(j); throw e; }
      j.note = 'waiting for the connection';
      draw();
      await wait(Math.min(15000, 500 * 2 ** tries));
      try { j.at = (await api('GET', '/api/uploads/' + j.id)).offset; } catch (x) { if (x.status && x.status !== 409) throw x; }
      j.note = '';
    }
  }
}

function send(j) {
  return new Promise((ok, no) => {
    const x = j.xhr = new XMLHttpRequest();
    const from = j.at;
    x.open('PATCH', base + '/api/uploads/' + j.id);
    x.setRequestHeader('Upload-Offset', String(from));
    x.upload.onprogress = (e) => { j.at = from + e.loaded; draw(true); };
    const part = j.file.slice(from, from + piece);
    const fail = (status, msg, tooBig) => no(Object.assign(new Error(sentence(msg)), { status, tooBig }));
    x.onload = () => {
      let r = {};
      try { r = JSON.parse(x.responseText); } catch { /* not ours */ }
      // A 413 that is not ours comes from a proxy with a limit; nginx allows 1 MB.
      if (x.status === 200) ok(r);
      else if (x.status === 413 && !r.error) fail(413, 'a proxy in front of the server refuses uploads of this size', part.size);
      else fail(x.status, r.error || 'the server answered with an error (' + x.status + ')');
    };
    x.onerror = x.onabort = x.ontimeout = () => fail(0, 'the connection was lost');
    x.send(part);
  });
}

const drop = (j) => { if (j.id) api('DELETE', '/api/uploads/' + j.id, undefined, { quiet: true }).catch(() => {}); };
function cancel(j) {
  if (j.state !== 'wait' && j.state !== 'run') return;
  j.state = 'off';
  j.xhr?.abort();
  setTimeout(() => drop(j), 300);
}

let last = 0;
function draw(soon) {
  if (soon && Date.now() - last < 150) return;
  last = Date.now();
  const list = jobs.filter((j) => j.state !== 'off');
  if (!list.length) { panel?.remove(); panel = null; return; }
  const left = list.filter((j) => j.state === 'wait' || j.state === 'run').length;
  const bad = list.filter((j) => j.state === 'bad').length;
  if (!panel) document.body.append(panel = h('section', { class: 'ups', 'aria-label': 'Uploads' }));
  const rank = { run: 0, bad: 1, wait: 2, ok: 3 };
  const note = { ok: () => 'done', wait: () => 'waiting', bad: () => '', run: (j) => size(j.at) + ' / ' + size(j.file.size) };
  fill(panel, h('header', {}, h('b', { class: 'grow' }, left ? 'Uploading, ' + left + ' left' : bad ? bad + ' not uploaded' : list.length + (list.length === 1 ? ' file' : ' files') + ' uploaded'),
    iconBtn(left ? 'Cancel all uploads' : 'Close', 'close', () => { if (!left || confirm('Cancel the uploads that are left?')) stopUploads(); })),
  h('ul', {}, [...list].sort((a, b) => rank[a.state] - rank[b.state]).slice(0, 50).map((j) => h('li', {}, h('span', { title: j.path }, leaf(j.path)),
    h('span', { class: 'num soft' }, note[j.state](j)), j.state === 'run' && h('progress', { max: j.file.size || 1, value: j.at }),
    (j.why || j.note) && h('span', { class: j.why ? 'error' : 'soft' }, j.why || j.note)))));
}

// fromDrop reads dropped files and whole folders.
export async function fromDrop(dt) {
  const entries = [...dt.items].map((i) => i.webkitGetAsEntry?.()).filter(Boolean);
  if (!entries.length) return { files: [...dt.files].map((file) => ({ file, path: file.name })), dirs: [] };
  const files = [], dirs = [];
  async function walk(e, at) {
    const p = at + e.name;
    if (e.isFile) { files.push({ file: await new Promise((r, x) => e.file(r, x)), path: p }); return; }
    const rd = e.createReader();
    let count = 0;
    for (;;) {
      const some = await new Promise((r, x) => rd.readEntries(r, x));
      if (!some.length) break;
      count += some.length;
      for (const s of some) await walk(s, p + '/');
    }
    if (!count) dirs.push(p);
  }
  for (const e of entries) await walk(e, '');
  return { files, dirs };
}
