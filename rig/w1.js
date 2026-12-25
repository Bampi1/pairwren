// The real window, at the size it opens with.
const { execFileSync } = require('child_process');
const ps = c => execFileSync('powershell', ['-NoProfile', '-Command', c]).toString().trim();
require('./lib')({ page: null, quiet: /clok/, settings: { mode: 'build', lead: 'claude', rounds: 1 }, env: { FAKE_SPEED: '.6' } }, async h => {
  const { p, ok, text, desk } = h, mine = () => ps(`Get-CimInstance Win32_Process | ? { $_.CommandLine -like '*w1*cache*' -or $_.CommandLine -like '*rig*bin*' } | % { $_.Name }`).split(/\s+/).filter(n => n && n !== 'powershell.exe'); // powershell.exe is this question itself
  await h.open(); console.log('window', JSON.stringify(await p.evaluate(() => [innerWidth, innerHeight, devicePixelRatio, screen.width, screen.height, navigator.userAgent])));
  desk('first'); await h.folder(); await p.waitForTimeout(200); desk('start'); await h.fits('start');
  await h.send('Make a snake game'); await p.waitForSelector('.writing'); await p.waitForTimeout(900); desk('typing');
  await h.done(); await p.waitForTimeout(700); desk('end'); await h.fits('end');
  if (!(await p.isVisible('#view'))) { console.log('the preview did not open by itself'); await p.click('.shown button:has-text("Try it")') }
  await p.waitForSelector('#stage iframe'); let f; for (let i = 0; i < 60 && !(f = h.frame()); i++) await p.waitForTimeout(100);
  ok('the page runs in the window', await f.evaluate(() => document.querySelector('h1').innerText) === 'Snake', f.url());
  await f.click('#play'); await p.waitForTimeout(1300); desk('playing');
  await p.click('#point'); const b = await f.locator('#play').boundingBox(); await p.mouse.move(b.x + 9, b.y + 9); await p.waitForTimeout(250); desk('pointing'); await p.mouse.click(b.x + 9, b.y + 9); await p.waitForSelector('#shots .spot'); await p.fill('#task', 'Make this bigger'); await p.waitForTimeout(150); desk('pointed');
  await p.keyboard.press('Enter'); await p.waitForTimeout(300); await h.done(); await p.waitForTimeout(900); desk('bigger');
  await p.click('.end >> nth=-1 >> button:has-text("See changes")'); await p.waitForSelector('#changes[open]'); await p.waitForTimeout(150); desk('changes'); await p.click('#changesClose');
  await p.click('label:has([value=race])'); await h.send('Count down'); await p.waitForSelector('.race .shape >> nth=1'); await p.waitForTimeout(1200); desk('racing');
  await p.waitForFunction(() => waiting?.type === 'versions'); await p.waitForTimeout(500); desk('versions'); await p.locator('.versions').last().locator('button:has-text("Try it")').first().click(); await p.waitForTimeout(1200); desk('trying');
  await p.click('#take'); await h.done(); await p.waitForTimeout(900); desk('picked');
  // Closing the window ends everything the app started.
  await h.send('Make it blue'); await p.waitForSelector('.step.busy'); await p.waitForTimeout(700); console.log('running', mine().join(' '));
  const gone = new Promise(r => h.app.on('exit', r)); console.log('close', ps(`(Get-Process -Id ${h.app.pid}).CloseMainWindow()`)); const t = Date.now(); await Promise.race([gone, new Promise(r => setTimeout(r, 8000))]); ok('the app ends with its window', h.app.exitCode === 0, h.app.exitCode); console.log('ended after', Date.now() - t, 'ms');
  await new Promise(r => setTimeout(r, 1500)); ok('nothing is left running', mine().length === 0, mine());
});
