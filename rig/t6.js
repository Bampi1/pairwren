// Every window size, light and dark.
require('./lib')({ settings: { mode: 'build', lead: 'claude', rounds: 2, claudeModel: 'claude-haiku-4-5', codexModel: 'gpt-6.3-astra', codexEffort: 'xhigh' }, env: { FAKE_SPEED: '.2' } }, async h => {
  const { p, ok, shot } = h;
  await h.open(); await h.folder(); await h.send('Make a snake game'); await h.done(); await p.click('label:has([value=race])'); await h.send('Count down'); await p.waitForFunction(() => waiting?.type === 'versions'); await p.waitForTimeout(300);
  for (const [w, hh] of [[1920, 1080], [1440, 900], [1280, 720], [1100, 700], [901, 600], [900, 600], [760, 520]]) for (const open of [false, true]) {
    await p.setViewportSize({ width: w, height: hh }); await p.waitForTimeout(80); await p.evaluate(o => { closeView(); side(true); if (o) return openView() }, open); await p.waitForTimeout(250);
    await h.fits(`${w}×${hh}${open ? ' with preview' : ''}`); await shot(`${w}${open ? '-open' : ''}`);
    ok(`header fits ${w} ${open}`, await p.evaluate(() => [...document.querySelectorAll('#view>header,#top')].filter(e => e.offsetWidth).every(e => e.scrollWidth <= e.clientWidth)), await p.evaluate(() => [...document.querySelectorAll('#view>header,#top')].map(e => [e.id, e.scrollWidth, e.clientWidth])));
  }
  await p.setViewportSize({ width: 760, height: 520 }); await p.evaluate(() => { closeView(); side(true) }); await p.click('#stop'); await h.done();
  for (const c of ['#leadChip', '#otherChip']) { await p.click(c); ok('menu fits ' + c, await p.evaluate(() => { const m = menu.getBoundingClientRect(); return m.top >= 0 && m.right <= innerWidth && m.bottom <= innerHeight })); await p.keyboard.press('Escape') }
  await p.click('#openSettings'); ok('settings fit', await p.evaluate(() => settings.getBoundingClientRect().bottom <= innerHeight)); await shot('760-settings'); await p.click('#settingsDone');
});
