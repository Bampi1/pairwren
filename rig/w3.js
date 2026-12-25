// The real window on a PC without Edge and Chrome, as after somebody removed them.
const { spawn } = require('child_process'), path = require('path');
require('./lib')({ page: null, quiet: /clok/, settings: { mode: 'race', lead: 'claude', rounds: 1 }, env: { FAKE_SPEED: '.3' } }, async h => {
  const { p, ok, desk, fs, dir } = h, list = path.join(dir, 'procs.txt'); await h.open(); await h.folder();
  const w = spawn('powershell', ['-NoProfile', '-File', path.join(h.U, 'procs.ps1'), list], { stdio: 'ignore' });
  await h.send('Count down to the new year'); await p.waitForFunction(() => waiting?.type === 'versions', null, { timeout: 60000 }); await p.waitForTimeout(700); desk('versions');
  const pics = await p.evaluate(() => [...document.querySelectorAll('.version img')].map(i => i.naturalWidth + 'x' + i.naturalHeight)); ok('both versions have a picture', pics.join() === '1280x800,1280x800', pics); ok('at the end of the chat', await h.atEnd());
  ok('both can be tried', await p.locator('.version button:has-text("Try it"):visible').count() === 2); await p.click('.version:first-child button:has-text("Try it")'); await p.waitForTimeout(1500); desk('trying'); ok('version A runs', !!h.frame()); ok('nothing in the folder yet', !h.rd('index.html'));
  await p.click('#take'); await h.done(); await p.waitForTimeout(800); desk('picked'); ok('it is in the folder', !!h.rd('index.html')); console.log(await p.evaluate(() => [...document.querySelectorAll('.end')].map(e => e.innerText.replace(/\s*\n\s*/g, ' | ')).join('\n')));
  await p.click('#reset'); await p.waitForSelector('#empty'); await p.click('label:has([value=build])'); await h.send('Make a snake game'); await h.done(); await p.waitForTimeout(500); desk('build'); ok('a picture in the chat', await p.locator('.shown img').count() > 0); ok('the reviewer got it', /codex heard 1 pictures|claude heard 1 pictures/.test(h.log()));
  w.kill(); const said = [...new Set(fs.readFileSync(list, 'utf8').split(/\r?\n/))];
  console.log(said.filter(l => /^(front|window)/.test(l)).join('\n')); const cam = said.filter(l => l.includes('--picture ')); console.log('camera started', cam.length, 'times\n' + (cam[0] || '').slice(0, 400));
  const its = said.filter(l => /msedgewebview2/.test(l) && /pairwren-page-/.test(l) && !/--type=/.test(l)); ok('its browser stays home', its.length > 0 && its.every(l => /host-resolver-rules=.?MAP \* ~NOTFOUND/.test(l) && /proxy-server=127\.0\.0\.1:9/.test(l)), (its[0] || 'not seen').slice(0, 1500));
  ok('no Edge, no Chrome', !said.some(l => /^process (msedge|chrome)\.exe/.test(l)));
  const left = fs.readdirSync(require('os').tmpdir()).filter(f => /^pairwren-page-/.test(f)); await p.waitForTimeout(left.length ? 5000 : 0); const still = fs.readdirSync(require('os').tmpdir()).filter(f => /^pairwren-page-/.test(f)); ok('nothing is left in the temporary folder', !still.length, [left, still]);
});
