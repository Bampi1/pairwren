// Files, pictures, undo and redo, changes, limits, pause, failures.
require('./lib')({ settings: { mode: 'build', lead: 'claude', rounds: 3 }, env: { FAKE_STEP: '4', FAKE_SPEED: '.4' }, files: { 'old.txt': 'old\n', 'notes.txt': 'mine\n' }, page: { viewport: { width: 1440, height: 800 } } }, async h => {
  const { p, ok, shot, text, rd, fs, proj } = h, png = h.fs.readFileSync(h.U + '/teal.png');
  await h.open(); await p.waitForSelector('.limit'); ok('limits shown', /12% of 5-hour/.test(await text('#accounts')) && /7% of 5-hour/.test(await text('#accounts')));
  await p.click('#openSettings'); ok('safe defaults', await p.evaluate(() => !planFirst.checked && !extras.checked && !claudeCommands.checked && document.getElementById('pause').value === '20' && sound.checked)); await shot('settings'); await p.fill('#dir', proj); await p.click('#settingsDone'); await p.waitForTimeout(150);
  ok('no undo yet', !(await p.isVisible('#undo')));
  await p.setInputFiles('#file', [{ name: 'brief for the page.pdf', mimeType: 'application/pdf', buffer: Buffer.from('%PDF-1.4 x') }, { name: 'song.mp3', mimeType: 'audio/mpeg', buffer: Buffer.alloc(3e6) }, { name: 'logo.svg', mimeType: 'image/svg+xml', buffer: Buffer.from('<svg/>') }, { name: 'odd.png', mimeType: 'image/png', buffer: Buffer.from('not a picture') }, { name: 'shot.png', mimeType: 'image/png', buffer: png }]);
  await p.waitForFunction(() => document.querySelectorAll('#shots .file').length === 4 && document.querySelectorAll('#shots img').length === 1);
  await p.evaluate(async () => {
    const c = document.createElement('canvas'); c.width = 5000; c.height = 300; c.getContext('2d').fillRect(0, 0, 5000, 300); const bl = await new Promise(r => c.toBlob(r)), d = new DataTransfer(); d.items.add(new File([bl], 'x.png', { type: 'image/png' })); task.dispatchEvent(new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true }));
    const d2 = new DataTransfer(); d2.items.add(new File(['a,b'], 'data.csv', { type: 'text/csv' })); window.dispatchEvent(new DragEvent('drop', { dataTransfer: d2, bubbles: true, cancelable: true }));
  });
  await p.waitForFunction(() => document.querySelectorAll('#shots .file').length === 5 && document.querySelectorAll('#shots img').length === 2); await p.waitForFunction(() => [...document.querySelectorAll('#shots img')].every(i => i.naturalWidth)); ok('big picture made smaller', await p.evaluate(() => document.querySelectorAll('#shots img')[1].naturalWidth) === 2000);
  await p.click('#shots span:has-text("odd.png") button'); ok('remove a file', await p.locator('#shots .file').count() === 4);
  await p.fill('#task', 'Make a snake game from this brief CLEAN'); await shot('attach'); await p.keyboard.press('Enter'); await p.waitForSelector('.user .file'); ok('files in the message', await p.locator('.user .file').count() === 4 && await p.locator('.user .pics img').count() === 2 && await p.locator('#shots *').count() === 0);
  ok('in the project', fs.readdirSync(proj + '/attachments').sort().join() === 'brief for the page.pdf,data.csv,logo.svg,song.mp3' && fs.statSync(proj + '/attachments/song.mp3').size === 3e6);
  ok('undo locked in a run', !(await p.isVisible('#undo')) || await p.isDisabled('#undo'));
  await p.waitForSelector('.shown img'); await p.waitForFunction(() => document.querySelector('.shown img').naturalWidth === 1280); ok('page picture shown', true);
  await h.done(); await p.waitForTimeout(400); await shot('end'); ok('pictures reached the tools', /claude heard 2 pictures/.test(h.log()) && /codex heard 3 pictures/.test(h.log()), h.log());
  ok('usage of the run', /Used about 8% of Claude's and about 8% of ChatGPT's 5-hour limit/.test(await text('.end')), await text('.end'));
  ok('built', rd('index.html') && rd('notes.txt') === 'changed by the build' && rd('old.txt') === null);
  await p.click('.shown button >> nth=0'); ok('larger picture', await p.isVisible('#viewer img')); await p.click('#viewer');
  await p.click('.end button:has-text("See changes")'); await p.waitForSelector('#changes[open]'); await p.waitForTimeout(100); await shot('changes'); const c = await p.innerText('#changesList'); ok('changes', /old\.txt/.test(c) && /Removed/.test(c) && /− ?mine/.test(c) && /\+ ?changed by the build/.test(c) && /New/.test(c) && !/attachments/.test(c), c.slice(0, 300)); await p.click('#changesClose');
  await p.click('.end button:has-text("Undo")'); await p.waitForSelector('#undoBox[open]'); await shot('undo'); await p.keyboard.press('Escape'); ok('cancel changes nothing', rd('notes.txt') === 'changed by the build');
  await p.click('#undo'); await p.waitForSelector('#undoBox[open]'); h.wr('notes.txt', 'my own edit'); await p.click('#undoYes'); await p.waitForFunction(() => undoErr.textContent); ok('old list refused', /nothing was done/.test(await text('#undoErr')) && rd('index.html') !== null, await text('#undoErr'));
  await p.click('#undoYes'); await p.waitForFunction(() => !undoBox.open); ok('undone, own edit kept', rd('index.html') === null && rd('old.txt') === 'old\n' && rd('notes.txt') === 'my own edit');
  await p.waitForFunction(() => /Redo/.test(document.getElementById('undo').innerText)); ok('the preview is gone', await p.waitForFunction(() => /no page to show/.test(stage.innerText) || !view.open).then(() => true));
  await p.click('#undo'); await p.waitForSelector('#undoBox[open]'); await p.click('#undoYes'); await p.waitForFunction(() => !undoBox.open); ok('redo', rd('index.html') !== null && rd('old.txt') === null && rd('notes.txt') === 'my own edit');
  // It stops at the user's limit for a run.
  await p.evaluate(() => set({ pause: 3 })); await h.send('Change the colours'); await p.waitForSelector('.ask:last-of-type'); await p.waitForFunction(() => waiting?.pause); await p.waitForTimeout(200); await shot('pause'); ok('pause card', /Usage pause/.test(await p.locator('.ask').last().innerText()) && !/You decide/.test(await p.locator('.ask').last().innerText()));
  await p.click('.opts button:has-text("Stop here")'); await h.done(); ok('stopped', /usage pause/i.test(await p.locator('.end').last().innerText()), await p.locator('.end').last().innerText());
  await p.evaluate(() => set({ pause: 0 }));
  await h.send('CRASH'); await h.done(); ok('failure is told', /The connection was lost/.test(await p.locator('.end.bad').innerText())); await shot('crash');
  await h.send('LIMIT'); await p.waitForFunction(() => waiting?.pause); await p.waitForTimeout(150); await shot('limit'); await p.click('.opts button:has-text("Let ChatGPT take over")'); await h.done(); ok('taken over', /ChatGPT finished the job/.test(await p.locator('.end').last().innerText()), await p.locator('.end').last().innerText());
  await h.send('Again'); await p.waitForSelector('.step.busy'); await p.click('#stop'); await h.done(); ok('stop', /Stopped/.test(await p.locator('.end').last().innerText()), await p.locator('.end').last().innerText());
});
