// Uses the interface in a real browser, as a person would, and takes pictures.
//   npm install --prefix .tools/ui --ignore-scripts puppeteer-core
//   sh scripts/ui.sh
import { createRequire } from 'node:module';
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, request } from 'node:http';
import { deflateSync, crc32 } from 'node:zlib';

const puppeteer = createRequire(process.cwd() + '/.tools/ui/')('puppeteer-core');
const [url, files, password, shots] = process.argv.slice(2);
mkdirSync(shots, { recursive: true });

function png(w, h, at) {
  const raw = Buffer.alloc((w * 3 + 1) * h);
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) raw.set(at(x / w, y / h), y * (w * 3 + 1) + 1 + x * 3);
  const chunk = (type, data) => { const b = Buffer.concat([Buffer.from(type), data]); const l = Buffer.alloc(4), c = Buffer.alloc(4); l.writeUInt32BE(data.length); c.writeUInt32BE(crc32(b)); return Buffer.concat([l, b, c]); };
  const head = Buffer.alloc(13); head.writeUInt32BE(w); head.writeUInt32BE(h, 4); head.set([8, 2, 0, 0, 0], 8);
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk('IHDR', head), chunk('IDAT', deflateSync(raw)), chunk('IEND', Buffer.alloc(0))]);
}
const hills = (x, y) => { const a = .55 + .12 * Math.sin(x * 7), b = .75 + .08 * Math.sin(x * 11 + 2); return y > b ? [28, 70, 58] : y > a ? [70, 128, 104] : [250 - y * 60, 214 - y * 30, 150 + y * 110]; };
mkdirSync(files + '/Photos/2026', { recursive: true });
mkdirSync(files + '/Documents', { recursive: true });
mkdirSync(files + '/Empty folder', { recursive: true });
writeFileSync(files + '/Photos/hills.png', png(900, 600, hills));
writeFileSync(files + '/Photos/evening.png', png(900, 600, (x, y) => hills(1 - x, y).map((v) => v * .6)));
writeFileSync(files + '/Documents/a <img src=x onerror=alert(1)> & "quoted" name.txt', 'A file name must never become part of the page.\n');
writeFileSync(files + '/Documents/minutes.md', '# Minutes\n\n- The shelf holds.\n- So does the latch.\n');
writeFileSync(files + '/Documents/attack.html', '<script>document.title="owned"</script>');
const text = 'BT /F1 24 Tf 72 700 Td (A test page) Tj ET';
const objs = ['<</Type/Catalog/Pages 2 0 R>>', '<</Type/Pages/Kids[3 0 R]/Count 1>>', '<</Type/Page/Parent 2 0 R/MediaBox[0 0 612 792]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>', `<</Length ${text.length}>>stream\n${text}\nendstream`, '<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>'];
let pdf = '%PDF-1.4\n'; const at = objs.map((o, i) => { const p = pdf.length; pdf += `${i + 1} 0 obj${o}endobj\n`; return p; }); const x = pdf.length;
pdf += `xref\n0 6\n0000000000 65535 f \n${at.map((p) => String(p).padStart(10, '0') + ' 00000 n \n').join('')}trailer<</Size 6/Root 1 0 R>>\nstartxref\n${x}\n%%EOF`;
writeFileSync(files + '/Documents/letter.pdf', pdf);
writeFileSync(files + '/notes.txt', 'First line\nSecond line\n');
writeFileSync(shots + '/upload-me.bin', Buffer.alloc(20 << 20, 7));

const chrome = process.env.CHROME || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const br = await puppeteer.launch({ executablePath: chrome, headless: true, args: ['--no-first-run', '--disable-extensions'] });
const wrong = [];
const check = (ok, what) => { console.log((ok ? 'ok    ' : 'FAIL  ') + what); if (!ok) wrong.push(what); };
const quiet = new Set(); // addresses expected to answer with an error

async function open(w, h, dark, ctx) {
  const p = await (ctx || br).newPage();
  await p.setViewport({ width: w, height: h, deviceScaleFactor: 2, isMobile: w < 700, hasTouch: w < 700 });
  await p.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: dark ? 'dark' : 'light' }, { name: 'prefers-reduced-motion', value: 'reduce' }]);
  p.on('console', (m) => { if (m.type() === 'error' && ![...quiet].some((q) => m.location().url?.includes(q))) wrong.push('console: ' + m.text() + ' ' + (m.location().url || '')); });
  p.on('dialog', (d) => { wrong.push('unexpected question: ' + d.type() + ' ' + d.message()); d.accept(); });
  p.on('pageerror', (e) => wrong.push('page error: ' + e.message));
  return p;
}
const press = async (p, name, role = 'button') => { await p.locator(`::-p-aria([name="${name}"][role="${role}"])`).click(); };
const shows = (p, text) => p.waitForFunction((t) => document.body.innerText.includes(t), { timeout: 8000 }, text).then(() => true, () => false);
const shot = async (p, name) => { await new Promise((r) => setTimeout(r, 250)); await p.screenshot({ path: `${shots}/${name}.png` }); };
const fits = async (p, what) => check(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), what + ' does not scroll sideways');

try {
  quiet.add('/api/me'); // 401 before logging in
  const p = await open(1280, 800, false);
  await p.goto(url);
  await p.locator('input[name=username]').fill('admin');
  quiet.add('/api/login');
  await p.locator('input[name=password]').fill('wrong');
  await press(p, 'Log in');
  check(await shows(p, 'Wrong user name or password'), 'a wrong password is explained');
  await shot(p, 'login-desktop');
  await p.locator('input[name=password]').fill(password);
  await press(p, 'Log in');
  check(await shows(p, 'Photos'), 'logging in shows the files');
  await shot(p, 'files-desktop');

  // folder, upload, clash
  await press(p, 'New folder');
  await p.locator('dialog input').fill('Uploads');
  await press(p, 'Create');
  check(await shows(p, 'Uploads'), 'a new folder appears');
  await p.locator('::-p-text(Uploads)').click();
  await shows(p, 'This folder is empty');
  const input = await p.waitForSelector('input[type=file]:not([webkitdirectory])');
  await input.uploadFile(shots + '/upload-me.bin');
  check(await shows(p, '1 file uploaded'), 'a 20 MB file uploads');
  check(existsSync(files + '/Uploads/upload-me.bin') && readFileSync(files + '/Uploads/upload-me.bin').equals(readFileSync(shots + '/upload-me.bin')), 'the uploaded file is identical');
  await shot(p, 'upload-desktop');
  quiet.add('/api/uploads');
  await (await p.waitForSelector('input[type=file]:not([webkitdirectory])')).uploadFile(shots + '/upload-me.bin');
  check(await shows(p, 'is already there'), 'a clash is asked about');
  await shot(p, 'clash-desktop');
  await press(p, 'Continue');
  check(await shows(p, 'upload-me (1).bin'), 'keeping both gives a new name');
  check(await shows(p, '1 file uploaded') && existsSync(files + '/Uploads/upload-me (1).bin'), 'the second copy arrives');

  // lose the connection in the middle of an upload
  writeFileSync(shots + '/slow.bin', Buffer.alloc(24 << 20, 9));
  await p.emulateNetworkConditions({ upload: 6 << 20, download: 6 << 20, latency: 5 });
  await (await p.waitForSelector('input[type=file]:not([webkitdirectory])')).uploadFile(shots + '/slow.bin');
  await new Promise((r) => setTimeout(r, 2000));
  quiet.add('/api/uploads/');
  await p.emulateNetworkConditions({ offline: true, upload: 0, download: 0, latency: 0 });
  check(await shows(p, 'waiting for the connection'), 'a lost connection is shown');
  await p.emulateNetworkConditions(null);
  check(await p.waitForFunction(() => /1 file uploaded/.test(document.body.innerText), { timeout: 30000 }).then(() => true, () => false)
    && readFileSync(files + '/Uploads/slow.bin').equals(readFileSync(shots + '/slow.bin')), 'the upload then continues, and the file is identical');

  // a reverse proxy that refuses bodies over 1 MB, as nginx does unless told otherwise
  let refused = 0;
  const proxy = createServer((q, r) => {
    if (Number(q.headers['content-length']) > 1 << 20) { refused++; q.resume(); q.on('end', () => { r.writeHead(413, { 'Content-Type': 'text/html' }); r.end('<h1>413 Request Entity Too Large</h1>'); }); return; }
    q.pipe(request(url + q.url, { method: q.method, headers: q.headers }, (a) => { r.writeHead(a.statusCode, a.headers); a.pipe(r); }));
  });
  await new Promise((r) => proxy.listen(18234, '127.0.0.1', r));
  await p.goto('http://127.0.0.1:18234/files/Photos');
  await (await p.waitForSelector('input[type=file]:not([webkitdirectory])')).uploadFile(shots + '/upload-me.bin');
  check(await shows(p, '1 file uploaded') && refused > 0 && readFileSync(files + '/Photos/upload-me.bin').equals(readFileSync(shots + '/upload-me.bin')), 'an upload gets through a proxy with a 1 MB limit');
  rmSync(files + '/Photos/upload-me.bin', { force: true });
  await p.goto(url);
  proxy.close();
  proxy.closeAllConnections();

  // preview and edit
  await p.goto(url + '/files/Documents');
  check(await shows(p, 'a <img src=x onerror=alert(1)> & "quoted" name.txt'), 'a name with HTML in it is shown as text');
  await p.locator('::-p-text(minutes.md)').click();
  check(await shows(p, 'So does the latch'), 'text preview');
  await shot(p, 'text-desktop');
  await press(p, 'Edit');
  await p.locator('dialog textarea').fill('# Changed in the browser\n');
  await press(p, 'Save');
  await shows(p, 'Saved');
  check(readFileSync(files + '/Documents/minutes.md', 'utf8') === '# Changed in the browser\n', 'editing saves the file');
  await press(p, 'Close');
  await p.locator('::-p-text(attack.html)').click();
  check(await shows(p, 'owned') && !(await p.title()).includes('owned'), 'HTML is shown as text and does not run');
  await press(p, 'Close');
  await p.locator('::-p-text(letter.pdf)').click();
  await p.setViewport({ width: 1280, height: 800, deviceScaleFactor: 1 }); // the PDF viewer draws small when 2x is emulated
  await new Promise((r) => setTimeout(r, 2500));
  await shot(p, 'pdf-desktop');
  await p.setViewport({ width: 1280, height: 800, deviceScaleFactor: 2 });
  await press(p, 'Close');
  await p.goto(url + '/files/Photos');
  await p.locator('::-p-text(hills.png)').click();
  check(await p.waitForFunction(() => document.querySelector('dialog img')?.naturalWidth === 900, { timeout: 5000 }).then(() => true, () => false), 'image preview');
  await shot(p, 'image-desktop');
  await p.keyboard.press('ArrowRight');
  check(await p.waitForFunction(() => /evening/.test(document.querySelector('dialog img')?.src), { timeout: 5000 }).then(() => true, () => false), 'arrow keys step through files');
  await p.keyboard.press('Escape');

  // rename, copy, move, delete
  await p.goto(url + '/files/');
  await press(p, 'Actions for notes.txt');
  check(await p.evaluate(() => document.querySelector('.menu').getBoundingClientRect().width < 300), 'the menu is as wide as its words');
  await shot(p, 'menu-desktop');
  await press(p, 'Rename', 'menuitem');
  await p.locator('dialog input').fill('renamed.txt');
  await press(p, 'Rename');
  check(await shows(p, 'renamed.txt') && existsSync(files + '/renamed.txt'), 'rename');
  await press(p, 'Actions for renamed.txt');
  await press(p, 'Copy', 'menuitem');
  await p.locator('dialog .folders ::-p-text(Empty folder)').click();
  await p.waitForFunction(() => document.querySelector('dialog b')?.textContent === '/Empty folder');
  await shot(p, 'copy-desktop');
  await press(p, 'Copy here');
  check(await shows(p, 'renamed.txt copied') && existsSync(files + '/Empty folder/renamed.txt'), 'copy into a folder');
  await press(p, 'Select renamed.txt', 'checkbox');
  await shows(p, '1 selected');
  await shot(p, 'selected-desktop');
  await p.locator('.bar ::-p-text(Delete)').click();
  await shows(p, 'This cannot be undone');
  await press(p, 'Delete');
  check(await shows(p, 'renamed.txt deleted') && !existsSync(files + '/renamed.txt'), 'delete');

  // share
  await press(p, 'Actions for Documents');
  await press(p, 'Share', 'menuitem');
  await p.locator('dialog input').fill('for friends');
  await shot(p, 'share-desktop');
  await press(p, 'Create link');
  await shows(p, 'Share this link');
  const link = await p.$eval('dialog input[readonly]', (i) => i.value);
  await shot(p, 'link-desktop');
  await press(p, 'Close');
  quiet.add('/api/public/');
  const guest = await br.createBrowserContext();
  const g = await open(390, 844, false, guest);
  await g.goto(link);
  check(await shows(g, 'This link has a password'), 'a visitor is asked for the password');
  await g.locator('input').fill('for friends');
  await press(g, 'Open');
  check(await shows(g, 'minutes.md'), 'a visitor sees the shared folder');
  await fits(g, 'shared folder on a phone');
  await shot(g, 'visitor-phone');
  await p.goto(url + '/links');
  await shows(p, 'Documents');
  await shot(p, 'links-desktop');
  await press(p, 'Remove');
  await p.locator('dialog ::-p-text(Remove)').click().catch(() => {});
  await p.locator('dialog button[type=submit]').click().catch(() => {});
  await shows(p, 'No links yet');
  await g.reload();
  check(await shows(g, 'This link does not work'), 'a removed link stops working');

  // people and sessions
  await p.goto(url + '/people');
  await press(p, 'Add a person');
  const f = await p.$$('dialog input:not([type=checkbox])');
  await f[0].type('kim');
  await p.locator('dialog input[value="/"]').fill('/Photos').catch(async () => { await f[1].click({ clickCount: 3 }); await f[1].type('/Photos'); });
  await f[2].type('a long password');
  await press(p, 'Add rule');
  await p.locator('dialog .rule input').fill('/2026');
  await (await p.$$('dialog input[type=password]')).at(-1).type(password);
  await shot(p, 'person-desktop');
  await press(p, 'Add');
  check(await shows(p, 'kim added'), 'an admin adds a person');
  await shot(p, 'people-desktop');
  const kimCtx = await br.createBrowserContext();
  const k = await open(390, 844, true, kimCtx);
  await k.goto(url);
  await shot(k, 'login-phone-dark');
  await k.locator('input[name=username]').fill('kim');
  await k.locator('input[name=password]').fill('a long password');
  await press(k, 'Log in');
  check(await shows(k, 'hills.png') && await k.evaluate(() => document.querySelectorAll('[aria-label^="Actions for "]').length === 2 && !document.querySelector('[aria-label="Actions for 2026"]')), 'that person sees only their folder, without the denied part');
  await fits(k, 'files on a phone');
  await shot(k, 'files-phone-dark');
  await press(k, 'Actions for hills.png');
  await shot(k, 'menu-phone-dark');
  await k.keyboard.press('Escape');
  await press(k, 'Select hills.png', 'checkbox');
  await shot(k, 'selected-phone-dark');
  check(await k.evaluate(() => { const b = document.querySelector('.bar'), r = b.getBoundingClientRect(); return r.left >= 0 && r.right <= innerWidth && b.querySelector('b').getBoundingClientRect().height < 40; }), 'the selection bar fits a phone');
  await k.goto(url + '/account');
  await shows(k, 'this one');
  await fits(k, 'account on a phone');
  await shot(k, 'account-phone-dark');
  await p.goto(url + '/people');
  await shows(p, 'kim, ');
  await p.evaluate(() => [...document.querySelectorAll('.line')].find((l) => l.innerText.startsWith('kim, ')).querySelector('button').click());
  await shows(p, 'Logged out');
  quiet.add('/api/');
  await k.goto(url + '/files/');
  check(await shows(k, 'User name'), 'a session ended by the admin is over at once');
  quiet.delete('/api/');

  // the admin on a phone, light, and on a desktop, dark
  const m = await open(390, 844, false);
  for (const [path, name] of [['/files/', 'files'], ['/people', 'people'], ['/account', 'account'], ['/files/Photos', 'photos']]) {
    await m.goto(url + path);
    await new Promise((r) => setTimeout(r, 400));
    await fits(m, name + ' on a phone');
    await shot(m, name + '-phone');
  }
  await m.locator('::-p-text(hills.png)').click();
  await shot(m, 'image-phone');
  const n = await open(1280, 800, true);
  await n.goto(url + '/files/');
  await shows(n, 'Photos');
  await shot(n, 'files-desktop-dark');
  await n.goto(url + '/people');
  await shows(n, 'kim');
  await shot(n, 'people-desktop-dark');
} catch (e) { wrong.push(e.stack); }
await br.close();
console.log(wrong.length ? '\nPROBLEMS\n' + wrong.join('\n') : '\nNo problems and no console errors.');
process.exit(wrong.length ? 1 : 0);
