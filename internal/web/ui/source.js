// Where a file list gets its data: the user's own files, or a public link.
import { api, base, esc } from './lib.js';

export const own = {
  list: async (dir) => (await api('GET', '/api/files?path=' + encodeURIComponent(dir))).items,
  raw: (p, inline) => base + '/api/raw?path=' + encodeURIComponent(p) + (inline ? '&inline=1' : ''),
  zip: (all) => base + '/api/zip?' + all.map((p) => 'path=' + encodeURIComponent(p)).join('&'),
  text: (p) => api('GET', '/api/text?path=' + encodeURIComponent(p)),
};

export const shared = (id) => ({
  info: (dir) => api('GET', '/api/public/share/' + encodeURIComponent(id) + (dir === '/' ? '' : esc(dir)), undefined, { quiet: true }),
  raw: (p, inline) => base + '/api/public/dl/' + encodeURIComponent(id) + (p === '/' ? '' : esc(p)) + (inline ? '?inline=1' : ''),
  async text(p) {
    const r = await fetch(this.raw(p));
    if (!r.ok) throw new Error('This file cannot be shown.');
    const b = await r.arrayBuffer();
    try { return { text: new TextDecoder('utf-8', { fatal: true }).decode(b) }; } catch { throw new Error('This is not a text file.'); }
  },
});

export function download(url) {
  const a = document.createElement('a');
  a.href = url;
  a.download = '';
  document.body.append(a);
  a.click();
  a.remove();
}
