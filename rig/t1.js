// Controls, a planned build with a question, notes in the middle, typing, scrolling, reload.
require('./lib')({ settings: { mode: 'build', lead: 'claude', rounds: 3, planFirst: true }, page: { viewport: { width: 1180, height: 800 }, colorScheme: 'dark' } }, async h => {
  const { p, ok, shot, fits, text } = h;
  await h.open(); ok('plans', /Max/.test(await text('.account.claude')) && /Plus/.test(await text('.account.codex'))); await fits('setup');
  ok('setup list', /Get set up/.test(await text('#empty')) && await p.locator('#empty li.done').count() === 2);
  await h.folder(); ok('ready', /What should they build/.test(await text('#empty')));
  await p.click('#swap'); ok('swap', /ChatGPT leads/.test(await text('#leadChip')) && await p.evaluate(() => document.querySelector('.wrens .claude').classList.contains('other'))); await p.click('#swap');
  await p.click('label:has([value=discuss])'); ok('discuss', /No files change/.test(await text('#hint')) && /discuss/.test(await text('#empty'))); await p.click('label:has([value=race])');
  ok('race', /pick the better/.test(await text('#hint')) && !(await p.isVisible('#swap')) && !(await p.isVisible('#rounds'))); await p.click('label:has([value=build])');
  ok('modes are remembered', await p.evaluate(async () => (await api('settings')).mode) === 'build');
  await p.click('#leadChip'); await p.keyboard.press('ArrowDown'); await p.keyboard.press('ArrowDown'); await p.keyboard.press('Enter'); ok('keyboard picks a model', /Sonnet 5.6/.test(await text('#leadChip')), await text('#leadChip'));
  await p.click('#leadChip'); await p.click('.menu .more'); ok('older models open', await p.isVisible('#menu button:has-text("Opus 5.5")')); await p.keyboard.press('Escape'); ok('escape closes', !(await p.isVisible('#menu')));
  const level = async (c, n) => { await p.click(c); await p.locator('.levels button', { hasText: new RegExp('^' + n + '$') }).click() };
  await level('#leadChip', 'High'); ok('effort on the button', /Sonnet 5.6\s*· High/.test(await p.innerText('#leadChip')));
  await p.click('#leadChip'); await p.click('.menu .more'); await p.click('#menu button:has-text("Haiku 4.5")'); ok('effort resets on a model without it', !/High/.test(await p.innerText('#leadChip')));
  await p.click('#leadChip'); ok('no effort row there', await p.locator('.levels').count() === 0); await p.click('#menu button:has-text("Sonnet 5.6")'); await level('#leadChip', 'High');
  await level('#otherChip', 'Extra high'); await p.click('#otherChip'); const lv = await p.locator('#menu .levels button').allInnerTexts(); ok('codex levels', lv.join() === 'Default,Low,Medium,High,Extra high,Max,Ultra', lv.join()); await shot('menu');
  ok('effort stays in view', await p.evaluate(() => { const e = document.querySelector('.effort').getBoundingClientRect(), m = menu.getBoundingClientRect(); return e.bottom <= m.bottom + 1 && e.top > m.top && m.top >= 0 })); await p.keyboard.press('Escape');
  await p.reload(); await p.waitForFunction(() => /Sonnet 5.6\s*· High/.test(leadChip.innerText) && /Extra high/.test(otherChip.innerText)); await h.ready();

  await h.send('Make a snake game. LONG'); await p.waitForSelector('.ask .opts'); await p.waitForTimeout(200); await fits('question'); await shot('ask');
  ok('locked during a run', await p.isDisabled('#leadChip') && await p.isDisabled('#reset') && await p.isDisabled('#pick') && await p.isDisabled('[name=mode] >> nth=0'));
  ok('title', await text('#title') === 'Make a snake game. LONG');
  await p.click('.opts button >> nth=1'); ok('picked option', await p.waitForSelector('.opts .picked') && await p.isDisabled('.opts button >> nth=0'));
  await p.waitForSelector('.live.typing'); ok('typing shows', true);
  await p.waitForFunction(() => /canvas id="field"/.test(document.querySelector('.step pre')?.innerText || '')); ok('code in the plan', true);
  await p.waitForSelector('.step >> nth=3 >> .live'); await h.send('Use the colour teal'); await p.waitForSelector('.user small'); ok('who gets the note', /has this now/.test(await text('.user small')), await text('.user small'));
  await p.waitForSelector('.writing'); console.log('first seen:', await text('.writing')); await p.waitForFunction(() => /line/.test(document.querySelector('.writing')?.innerText)); ok('writes a file', /index\.html/.test(await text('.writing')) && /line/.test(await text('.writing')) && !/VERDICT|SHOW PAGE|NEXT:/.test(await p.innerText('#log')));
  ok('follows', await h.atEnd()); await p.mouse.move(400, 300); await p.mouse.wheel(0, -900); await p.waitForTimeout(700); ok('scrolling up is respected', !(await h.atEnd())); await p.waitForSelector('#jump:not([hidden])', { timeout: 15000 }); await shot('jump'); await p.click('#jump'); await p.waitForTimeout(150); ok('jumps', await h.atEnd() && !(await p.isVisible('#jump')));
  await h.done(); await p.waitForTimeout(300); await fits('long conversation'); await shot('end'); ok('at the end', await h.atEnd());
  ok('approved', await p.locator('.pill.yes').count() === 1 && await p.locator('.pill').count() === 2);
  ok('heard in the middle', /You also said: Use the colour teal/.test(await p.innerText('#log')), h.log());
  ok('no raw protocol text', !/ASK USER|VERDICT|SHOW PAGE|NEXT:/.test(await p.innerText('#log'))); ok('nothing left typing', await p.locator('.live').count() === 0 && await p.locator('.step.busy').count() === 0);
  ok('ideas', await p.locator('.next button').count() === 3); await p.click('.next button >> nth=0'); ok('idea goes to the box', await p.inputValue('#task') === 'Add sound effects');
  const before = await p.innerText('#log'); await p.reload(); await h.ready(); await p.waitForSelector('.end'); await p.waitForTimeout(400); const after = await p.innerText('#log'); ok('same after a reload', before === after, [before.length, after.length]); ok('reload does not open the preview', !(await p.isVisible('#view'))); ok('at the end after a reload', await h.atEnd());
  await p.fill('#task', 'a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl'); await fits('long message'); await p.fill('#task', '');
  await p.click('#reset'); await p.waitForSelector('#empty'); ok('new conversation', await text('#title') === ''); await p.emulateMedia({ colorScheme: 'light' }); await p.waitForTimeout(100); await shot('light');
});
