// lib starts the app with the stand-ins, in folders of its own, opens it in Chromium and runs a test.
const { chromium } = require('playwright-core'), fs = require('fs'), { spawn, execFileSync } = require('child_process'), path = require('path');
const port = 9300 + [...path.basename(process.argv[1])].reduce((n, c) => n + c.charCodeAt(0), 0) % 600;
const U = __dirname, name = path.basename(process.argv[1], '.js') + (process.env.TAG || ''), dir = U + '/run/' + name;
const LOUD = process.env.LOUD;
module.exports = async (opt, test) => {
  fs.rmSync(dir, { recursive: true, force: true });
  for (const d of ['proj', 'cfg/Pairwren', 'cache', 'shots']) fs.mkdirSync(dir + '/' + d, { recursive: true });
  fs.writeFileSync(dir + '/cfg/Pairwren/settings.json', JSON.stringify(opt.settings || {}));
  for (const [f, t] of Object.entries(opt.files || {})) { fs.mkdirSync(path.dirname(dir + '/proj/' + f), { recursive: true }); fs.writeFileSync(dir + '/proj/' + f, t) }
  const start = Date.now(); let bad = 0, app, out = '';
  const ok = (n, c, x = '') => { if (!c) bad++; if (!c || LOUD) console.log(c ? 'ok  ' : 'FAIL', n, typeof x === 'string' ? x : JSON.stringify(x)) };
  const run = () => new Promise((done, no) => {
    app = spawn(path.join(U, '..', 'dist', 'Pairwren.exe'), [], { env: { ...process.env, PATH: path.join(U, 'binw') + ';' + process.env.PATH, PYTHONUTF8: '1', FAKE_LOG: dir + '/tools.log', APPDATA: path.join(dir, 'cfg'), LOCALAPPDATA: path.join(dir, 'cache'), XDG_CONFIG_HOME: dir + '/cfg', ...opt.env } });
    const mine = app; let text = '';
    const hear = d => { text += d; out += d; const m = /http\S+/.exec(text); if (m) done(m[0]) };
    app.stdout.on('data', hear); app.stderr.on('data', hear); app.on('exit', c => { mine.gone = true; no(new Error('the app ended: ' + c + text.slice(-300))) });
    (async () => { for (let i = 0; i < 120; i++) { try { const b = await chromium.connectOverCDP('http://127.0.0.1:' + fs.readFileSync(path.join(dir, 'cache/Pairwren/EBWebView/DevToolsActivePort'), 'utf8').split('\n')[0].trim()), p = b.contexts()[0].pages().find(p => p.url().startsWith('http://127.0.0.1')); if (p) return done({ b, p }); await b.close() } catch (e) { text = e.message } await new Promise(r => setTimeout(r, 250)) } try { fs.mkdirSync(dir + '/shots', { recursive: true }); execFileSync('powershell', ['-NoProfile', '-File', path.join(U, 'desk.ps1'), path.join(dir, 'shots', 'no-window.png')]); console.log(execFileSync('tasklist').toString().split('\n').filter(l => /pairwren|edge|webview/i.test(l)).join('\n')) } catch (e) { console.log(e.message) } no(new Error('no window: ' + text)) })();
  });
  let stopping = false;
  const stop = () => new Promise(r => { stopping = true; if (app.gone) return r(); app.on('exit', r); app.kill() });
  const h = { ok, dir, proj: path.join(dir, 'proj'), fs, port, U };
  const enter = async () => {
    const { b, p } = await run(); Object.assign(h, { b, p, app });
    p.setDefaultTimeout(20000);
    p.on('pageerror', e => opt.quiet?.test(e.message) || ok('no page error', false, e.stack));
    p.on('console', m => { if (m.type() === 'error' && !(opt.expect || /400 \(Bad/).test(m.text()) && !(stopping && /ERR_(INCOMPLETE|CONNECTION|EMPTY)/.test(m.text()))) ok('no console error', false, m.text() + ' ' + m.location().url) });
    if (opt.page !== null) { await p.setViewportSize(opt.page?.viewport || { width: 1440, height: 900 }); await p.emulateMedia({ colorScheme: opt.page?.colorScheme || 'light' }) }
  };
  try {
    await enter(); const p = new Proxy({}, { get: (_, k) => typeof h.p[k] === 'function' ? h.p[k].bind(h.p) : h.p[k] });
    Object.assign(h, {
      shot: (n, o) => p.screenshot({ path: `${dir}/shots/${n}.png`, ...o }),
      rd: f => fs.existsSync(dir + '/proj/' + f) ? fs.readFileSync(dir + '/proj/' + f, 'utf8') : null,
      wr: (f, t) => { fs.mkdirSync(path.dirname(dir + '/proj/' + f), { recursive: true }); fs.writeFileSync(dir + '/proj/' + f, t) },
      ready: () => p.waitForFunction(() => document.querySelectorAll('.account:not(.busy)').length === 2),
      open: async () => { await h.ready() },
      restart: async () => { await stop(); await new Promise(r => setTimeout(r, 1500)); fs.rmSync(path.join(dir, 'cache/Pairwren/EBWebView/DevToolsActivePort'), { force: true }); await enter(); await h.ready(); stopping = false },
      desk: n => execFileSync('powershell', ['-NoProfile', '-File', path.join(U, 'desk.ps1'), path.join(dir, 'shots', n + '.png')]),
      folder: async d => { await p.click('#openSettings'); await p.fill('#dir', d || h.proj); await p.click('#settingsDone'); await p.waitForTimeout(150) },
      send: async t => { const n = await p.locator('.user').count(); await p.fill('#task', t); await p.keyboard.press('Enter'); await p.waitForFunction(n => document.querySelectorAll('.user').length > n && (running || document.querySelector('.end')), n) },
      done: () => p.waitForFunction(() => !running && document.querySelector('.end') && log.lastElementChild.matches('.end,.next'), null, { timeout: 45000 }),
      frame: () => p.frames().find(f => f.url().includes('.localhost')),
      text: async s => (await p.locator(s).first().innerText()).replace(/\s*\n\s*/g, ' | '),
      atEnd: () => p.evaluate(() => log.scrollHeight - log.scrollTop - log.clientHeight < 3),
      log: () => fs.existsSync(dir + '/tools.log') ? fs.readFileSync(dir + '/tools.log', 'utf8') : '',
      fits: async n => {
        const r = await p.evaluate(() => {
          const box = e => e.getBoundingClientRect(), f = box(document.querySelector('footer')), hid = document.body.classList.contains('noside') || innerWidth <= 900 && document.body.classList.contains('viewing');
          return { footer: f.bottom <= innerHeight + .5 && f.top >= 0, write: box(task).bottom <= box(document.querySelector('.bar')).top + .5, settings: hid || box(openSettings).bottom <= innerHeight + .5, width: document.documentElement.scrollWidth <= innerWidth, still: scrollY === 0 && document.body.scrollTop === 0, log: log.clientHeight > 60 || document.body.classList.contains('viewing'), logWidth: log.scrollWidth <= log.clientWidth };
        });
        ok('layout fits: ' + n, Object.values(r).every(Boolean), r);
      },
    });
    await test(new Proxy(h, { get: (t, k) => k === 'p' ? p : t[k] }));
  } catch (e) { bad++; console.log('FAIL', e.message.slice(0, 900), (e.stack || '').split('\n').filter(l => l.includes(U)).slice(0, 2).join(' ')); await h.shot?.('failure').catch(() => {}) }
  if (/DATA RACE|^panic|goroutine \d+ \[/m.test(out)) { bad++; console.log('FAIL app', out.slice(0, 3000)) }
  fs.writeFileSync(dir + '/app.log', out);
  await h.b?.close().catch(() => {}); await stop();
  console.log('== ' + name, bad ? bad + ' FAILED' : 'ALL OK', ((Date.now() - start) / 1000).toFixed(1) + 's'); process.exit(bad ? 1 : 0);
};
