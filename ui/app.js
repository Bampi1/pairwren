'use strict';
const $ = id => document.getElementById(id), token = location.hash.slice(1);
const both = ['claude', 'codex'], names = { claude: 'Claude', codex: 'ChatGPT' }, toolNames = { claude: 'Claude Code', codex: 'Codex' };
const modelKey = { claude: 'claudeModel', codex: 'codexModel' }, effortKey = { claude: 'claudeEffort', codex: 'codexEffort' };
const effortNames = { minimal: 'Minimal', low: 'Low', medium: 'Medium', high: 'High', xhigh: 'Extra high', max: 'Max', ultra: 'Ultra' };
const otherOf = a => a === 'claude' ? 'codex' : 'claude';
const el = (tag, cls, ...kids) => { const n = document.createElement(tag); if (cls) n.className = cls; n.append(...kids.filter(k => k != null)); return n };
const icon = (name, cls = 'i') => {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg'), use = document.createElementNS(svg.namespaceURI, 'use');
  svg.setAttribute('class', cls); svg.setAttribute('aria-hidden', 'true'); use.setAttribute('href', '#i-' + name); svg.append(use);
  return svg;
};
const button = (cls, go, ...kids) => { const b = el('button', cls, ...kids); b.type = 'button'; b.onclick = go; return b };
const ring = () => el('i', 'ring'), fold = () => icon('down', 'i fold');
const count = (n, thing) => n === 1 ? '1 ' + thing : n + ' ' + thing + 's';

async function api(path, body) {
  const r = await fetch('/api/' + path, { method: body === undefined ? 'GET' : 'POST', headers: { 'X-Token': token }, body: body === undefined ? undefined : JSON.stringify(body) });
  const j = await r.json();
  if (!r.ok) throw new Error(j.error);
  return j;
}
const fail = m => $('err').textContent = m;
const attempt = async f => { fail(''); try { return await f() } catch (e) { fail(e.message) } };

let S = { mode: 'build', lead: 'claude', rounds: 2, dir: '', claudeModel: '', codexModel: '', claudeEffort: '', codexEffort: '', claudeCommands: false, planFirst: false, extras: false, pause: 20, sound: true, split: 50 };
let accounts = {}, running = false, waiting = null, undo = {}, score = {};
let shots = [], points = []; // what goes with the next message
const save = () => api('settings', S).catch(e => fail(e.message));
function set(change) { Object.assign(S, change); paint(); return save() }

// ---- What the controls show ----
const modelsOf = a => accounts[a]?.models || [];
const chosen = a => modelsOf(a).find(m => m.id === S[modelKey[a]]);
// Effort levels differ between models, so a level the new model lacks goes back to the default.
const keptEffort = (a, model) => model && !model.efforts?.includes(S[effortKey[a]]) ? '' : S[effortKey[a]];
function chip(node, a, role) {
  node.className = 'chip ' + a; node.dataset.agent = a; node.disabled = running;
  const effort = effortNames[S[effortKey[a]]];
  node.replaceChildren(ring(), el('span', '', el('small', '', names[a] + ' ' + role),
    el('b', '', el('span', '', chosen(a)?.name || S[modelKey[a]] || 'Default'), effort ? el('i', '', ' · ' + effort) : null)), fold());
  node.title = `Choose ${names[a]}'s model and effort`;
}
const roundsText = {
  build: n => n === 0 ? 'does not review it' : n === 1 ? 'reviews it once' : `reviews it up to ${n} times`,
  discuss: n => count(n, 'round'),
};
function paint() {
  const o = otherOf(S.lead), build = S.mode === 'build', race = S.mode === 'race';
  chip($('leadChip'), S.lead, race ? 'builds one' : 'leads');
  chip($('otherChip'), o, race ? 'builds one' : !build ? 'replies' : S.rounds ? 'reviews' : 'helps if asked');
  document.querySelectorAll('[name=mode]').forEach(r => { r.checked = r.value === S.mode; r.disabled = running });
  $('swap').hidden = race;
  for (const id of ['swap', 'rounds', 'pick', 'dir', 'claudeCommands', 'planFirst', 'extras', 'pause', 'reset']) $(id).disabled = running;
  $('rounds').hidden = race;
  if (!race) {
    const least = build ? 0 : 1;
    $('rounds').replaceChildren(...Array.from({ length: 11 - least }, (_, i) => new Option(roundsText[S.mode](i + least), i + least)));
    $('rounds').value = Math.max(S.rounds, least);
  }
  for (const k of ['claudeCommands', 'planFirst', 'extras', 'sound']) $(k).checked = S[k];
  if (![...$('pause').options].some(o => +o.value === S.pause)) $('pause').append(new Option(S.pause + '%', S.pause));
  $('pause').value = S.pause; $('dir').value = S.dir;
  $('hint1').textContent = race ? 'Both build their own version at the same time, and you pick the better one.'
    : build ? `${names[S.lead]} ${S.planFirst ? 'plans and does' : 'does'} the work. ${names[o]} ` : 'They debate for ';
  $('hint2').textContent = race ? '' : build ? '.' : `, then ${names[S.lead]} writes the conclusion. No files change.`;
  const parts = S.dir.split(/[\\/]/).filter(Boolean);
  $('folderName').textContent = parts.at(-1) || 'Choose a folder'; $('folderPath').textContent = parts.length > 1 ? S.dir : ''; $('pick').title = S.dir;
  $('openFolder').hidden = !S.dir;
  $('stop').hidden = !running; $('undo').disabled = running;
  document.querySelectorAll('[data-idle]').forEach(b => b.disabled = running);
  $('task').placeholder = points.length ? 'Say what to change about it'
    : waiting?.type === 'versions' ? 'Pick one above, or say what both should improve'
    : waiting ? (waiting.pause ? 'Pick one above, or tell them what to do' : `Answer ${names[waiting.agent]}, or pick one above`)
    : running ? 'Add something while they work' : S.mode === 'discuss' ? 'Ask them something' : 'Describe what you want them to build';
  document.documentElement.style.setProperty('--split', S.split + '%');
  if ($('empty')) empty();
}
$('rounds').onchange = () => set({ rounds: +$('rounds').value });
document.querySelectorAll('[name=mode]').forEach(r => r.onchange = () => set({ mode: r.value }));
$('swap').onclick = () => set({ lead: otherOf(S.lead) });
async function moved() { loadUndo(); loadChats(); closeView(); view.closed = false; await loadPages() }
const pick = () => attempt(async () => { const r = await api('pick', {}); if (r.dir) { await set({ dir: r.dir }); moved() } });
$('pick').onclick = pick;
$('openFolder').onclick = () => attempt(() => api('open', {}));
function side(on) { document.body.classList.toggle('noside', !on) }
$('side').onclick = () => { side(document.body.classList.contains('noside')); view.hidSide = false };

// ---- Model menu ----
let older = false;
function openMenu(btn) {
  const a = btn.dataset.agent, m = $('menu'), acc = accounts[a] || {}, list = modelsOf(a), cur = S[modelKey[a]];
  m.className = 'menu ' + a; m.dataset.agent = a;
  const item = x => {
    const b = button('', () => { m.hidePopover(); set({ [modelKey[a]]: x.id, [effortKey[a]]: keptEffort(a, x) }); btn.focus() },
      el('span', '', el('b', '', x.name), x.description ? el('small', '', x.description) : null), x.id === cur ? icon('tick') : null);
    b.setAttribute('role', 'menuitemradio'); b.setAttribute('aria-checked', x.id === cur);
    return b;
  };
  const main = list.filter(x => !x.older), old = list.filter(x => x.older);
  m.replaceChildren(el('header', '', ring(), el('b', '', names[a]), el('span', 'plan', acc.plan || '')), ...main.map(item));
  if (!list.length) m.append(item({ id: '', name: 'Default', description: `The model ${toolNames[a]} is set to use` }),
    el('p', '', acc.state === 'ready' ? `${toolNames[a]} did not report its models. Updating it may help.` : acc.state ? `Sign in to ${toolNames[a]} to see your models.` : 'Loading your models'));
  if (old.length) {
    if (older || old.some(x => x.id === cur)) m.append(el('hr'), ...old.map(item));
    else {
      const b = button('more', () => { older = true; const at = main.length; openMenu(btn); m.querySelectorAll('button')[at]?.focus() }, el('span', '', 'Older models'), fold());
      b.setAttribute('role', 'menuitem'); m.append(el('hr'), b);
    }
  }
  const now = chosen(a);
  if (now?.efforts) {
    const row = el('div', 'levels', ...['', ...now.efforts].map(v => {
      const b = button('', () => { m.hidePopover(); set({ [effortKey[a]]: v }); btn.focus() }, effortNames[v] || 'Default');
      b.setAttribute('role', 'menuitemradio'); b.setAttribute('aria-checked', v === S[effortKey[a]]);
      return b;
    }));
    row.setAttribute('role', 'group'); row.setAttribute('aria-label', 'Effort');
    m.append(el('div', 'effort', el('div', 'titled', el('b', '', 'Effort'), effortNames[now.defaultEffort] ? el('span', 'plan', 'Default is ' + effortNames[now.defaultEffort]) : null), row, el('p', '', 'Higher takes longer and uses more of your limits.')));
  }
  if (!m.matches(':popover-open')) m.showPopover();
  const r = btn.getBoundingClientRect();
  m.style.left = Math.max(8, Math.min(r.left, innerWidth - m.offsetWidth - 8)) + 'px'; m.style.bottom = innerHeight - r.top + 6 + 'px'; m.style.top = 'auto';
  btn.setAttribute('aria-expanded', 'true');
  (m.querySelector('[aria-checked=true]') || m.querySelector('button')).focus();
}
$('menu').addEventListener('toggle', e => { if (e.newState === 'closed') { older = false; document.querySelectorAll('.chip').forEach(c => c.removeAttribute('aria-expanded')) } });
$('menu').onkeydown = e => {
  const b = [...$('menu').querySelectorAll('button')], i = b.indexOf(document.activeElement);
  const to = { ArrowDown: i + 1, ArrowRight: i + 1, ArrowUp: i - 1, ArrowLeft: i - 1, Home: 0, End: b.length - 1 }[e.key];
  if (to !== undefined) { e.preventDefault(); b[(to + b.length) % b.length].focus() }
};
for (const id of ['leadChip', 'otherChip']) $(id).onclick = () => openMenu($(id));

// ---- Text. Everything from a model or a page is added as text, never as HTML. ----
function inline(p, s) {
  for (const part of s.split(/(`[^`\n]+`|\*\*[^*\n]+\*\*)/)) {
    if (/^`.+`$/.test(part)) p.append(el('code', '', part.slice(1, -1)));
    else if (/^\*\*.+\*\*$/.test(part)) { const b = el('strong'); inline(b, part.slice(2, -2)); p.append(b) }
    else p.append(part);
  }
  return p;
}
function render(box, text) {
  let para = null, list = null, fence = null;
  const flush = () => { if (para) { box.append(inline(el('p'), para.join('\n'))); para = null } };
  for (const line of text.split('\n')) {
    if (/^\s*```/.test(line)) { flush(); if (fence) { box.append(el('pre', '', fence.join('\n'))); fence = null } else { fence = []; list = null } continue }
    if (fence) { fence.push(line); continue }
    const t = line.trim(), item = /^(\s*)([-*•]|\d+[.)])\s+(.+)$/.exec(line), head = /^#{1,6}\s+(.+)$/.exec(t), verdict = /^\W*VERDICT:\s*(APPROVED|CHANGES NEEDED)\W*$/i.exec(t);
    if (!t) { flush(); continue }
    if (verdict) { flush(); list = null; const yes = /approved/i.test(verdict[1]); box.append(el('p', '', el('span', 'pill' + (yes ? ' yes' : ''), yes ? icon('tick') : null, yes ? 'Approved' : 'Wants changes'))); continue }
    if (head) { flush(); list = null; box.append(inline(el('h3'), head[1].replace(/\*\*/g, ''))); continue }
    if (/^([-*_])\1{2,}$/.test(t)) { flush(); list = null; box.append(el('hr')); continue }
    if (item) {
      flush();
      const kind = /\d/.test(item[2]) ? 'ol' : 'ul';
      if (list?.tagName.toLowerCase() !== kind) { list = el(kind); if (kind === 'ol') list.start = parseInt(item[2]); box.append(list) }
      const li = inline(el('li'), item[3]);
      if (item[1].length > 1) li.style.marginLeft = Math.min(item[1].length, 6) * 6 + 'px';
      list.append(li); continue;
    }
    if (list && /^\s{2,}/.test(line) && !para) { list.lastChild.append(' '); inline(list.lastChild, t); continue }
    list = null; (para ??= []).push(t);
  }
  if (fence) box.append(el('pre', '', fence.join('\n')));
  flush();
  return box;
}

// ---- The conversation ----
const log = $('log');
let steps = {}, current = null, lanes = null, pair = null, ask = null, typing = [];
const ideas = {
  build: ['Make a tic-tac-toe game in one HTML file', 'Find a bug in this project and fix it', 'Write a clear README for this project'],
  race: ['Make a snake game in one HTML file', 'Make a page that counts down to New Year', 'Redesign the start page of this project'],
  discuss: ['What should we improve in this project first?', 'Is this project easy for a newcomer to understand?', 'What could go wrong when people use this?'],
};
const invite = {
  build: ['What should they build?', 'They can ask you questions along the way. You can undo the last build.'],
  race: ['What should they race on?', 'You try both versions without knowing whose they are. Only the one you pick goes into your project.'],
  discuss: ['What should they discuss?', 'They can ask you questions along the way, and you can join in at any time.'],
};
const suggest = text => { $('task').value = text; grow(); $('task').focus() };
function empty() {
  const box = $('empty') || el('div');
  box.id = 'empty';
  let art = box.querySelector('.wrens');
  if (!art) {
    art = el('div', 'wrens'); art.setAttribute('aria-hidden', 'true');
    for (const a of both) { const w = icon('', a); w.firstChild.setAttribute('href', '#wren'); art.append(w) }
  }
  for (const w of art.children) w.classList.toggle('other', S.mode !== 'race' && !w.classList.contains(S.lead));
  const todo = [...both.map(a => {
    const missing = accounts[a]?.state === 'missing';
    return { done: accounts[a]?.state === 'ready', text: missing ? `Install ${toolNames[a]} for ${names[a]}` : `Sign in to ${names[a]}`, label: missing ? 'Install' : 'Sign in', go: () => attempt(() => openSetup(a, missing ? 'install' : 'login')) };
  }), { done: !!S.dir, text: 'Choose a project folder', label: 'Browse', go: pick }];
  const ready = !accounts.claude || todo.every(t => t.done), list = el('ul');
  if (ready) for (const t of ideas[S.mode]) list.append(el('li', '', button('idea', () => suggest(t), t)));
  else for (const t of todo) list.append(el('li', t.done ? 'done' : '', el('span', '', t.text), t.done ? icon('tick', 'i tick') : button('line small', t.go, t.label)));
  const [title, more] = ready ? invite[S.mode] : ['Get set up', 'Pairwren works through your own Claude and ChatGPT accounts.'];
  box.replaceChildren(art, el('h1', '', title), el('p', '', more + (ready && S.mode === 'race' && score.claude + score.codex ? ` So far you picked Claude ${count(score.claude, 'time')} and ChatGPT ${count(score.codex, 'time')}.` : '')), list);
  if (!box.isConnected) log.replaceChildren(box);
}

const doing = t => ({ Plan: 'planning', 'Check the plan': 'checking the plan', Build: 'building', Fix: 'fixing things', Continue: 'carrying on', Improve: 'improving its version', Answer: 'answering', 'Take over': 'finishing the job' }[t] || (t.startsWith('Review') ? 'reviewing' : 'writing'));
const clock = since => { const s = Math.max(0, Math.floor((Date.now() - since) / 1000)); return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0') };
function status() {
  const s = $('status');
  s.hidden = !running;
  if (!running) return;
  if (lanes) for (const a of both) if (lanes[a].since && !lanes[a].ended) lanes[a].time.textContent = clock(lanes[a].since);
  if (waiting) {
    s.className = waiting.agent || 'codex';
    s.lastChild.textContent = waiting.type === 'versions' ? 'Your pick' : waiting.pause ? 'Paused until you answer' : `${names[waiting.agent]} is waiting for your answer`;
    return;
  }
  if (lanes) { s.className = 'busy ' + (lanes.claude.ended ? 'codex' : 'claude'); s.lastChild.textContent = lanes.claude.ended || lanes.codex.ended ? `Waiting for ${names[lanes.claude.ended ? 'codex' : 'claude']}` : 'Both are building. Your folder gets the one you pick'; return }
  if (!current) return;
  const a = current.dataset.agent, now = typing.find(t => t.agent === a)?.doing;
  s.className = 'busy ' + a;
  s.lastChild.textContent = `${names[a]} is ${doing(current.dataset.title)} · ${clock(current.since)}${now ? ' · ' + now : ''}`;
}
setInterval(status, 1000);
function setRunning(on) { if (running !== on) { running = on; paint() } }
function closeAsk(answer) {
  if (!ask) return;
  ask.querySelectorAll('button[data-answer]').forEach(b => { b.disabled = true; if (b.dataset.answer === answer) b.classList.add('picked') });
  ask = null; waiting = null; paint();
}

const src = id => `/api/picture/${id}?t=${token}`;
function larger(b) { // makes a button with a picture show it larger
  const i = b.querySelector('img');
  b.disabled = !i; b.title = i ? 'Show larger' : '';
  b.onclick = () => { const v = $('viewer'); v.firstChild.src = i.src; v.firstChild.alt = i.alt; v.showModal() };
  return b;
}
function picture(id, alt) {
  const i = el('img'); i.src = src(id); i.alt = alt; i.onload = stick;
  return larger(button('', null, i));
}
const noPicture = why => el('details', 'why', el('summary', '', 'No picture of it'), el('ul', '', ...why.split('\n').map(x => el('li', '', x))));
const fileChip = path => { const n = el('div', 'file', icon('file'), el('b', '', path.split('/').pop())); n.title = path; return n };
const spotChip = name => { const n = el('div', 'file spot', icon('point'), el('b', '', name)); n.title = name; return n };
// Pairwren adds a .txt next to an Office file. It is not something the user sent.
const office = /\.(docx|docm|pptx|pptm|xlsx|xlsm)$/i;
const sent = e => (e.files || []).filter((f, i, all) => !(/\.(docx|docm|pptx|pptm|xlsx|xlsm)( \(\d+\))?\.txt$/i.test(f) && i && office.test(all[i - 1])));
const bubble = (e, note) => el('div', 'user',
  e.pictures || e.files || e.points ? el('div', 'pics', ...(e.pictures || []).map(p => picture(p, 'Your picture')), ...sent(e).map(fileChip), ...(e.points || []).map(spotChip)) : null,
  e.text ? el('div', 'text', e.text) : null, note ? el('small', '', note) : null);

// The view follows new messages until the user scrolls up.
let nearEnd = true, lastTop = 0;
function track() { const top = log.scrollTop, up = top < lastTop - 2; lastTop = top; nearEnd = log.scrollHeight - top - log.clientHeight < 90 || nearEnd && !up }
function stick() { track(); if (nearEnd) { log.scrollTop = log.scrollHeight; lastTop = log.scrollTop } }
log.onscroll = () => { track(); if (nearEnd) $('jump').hidden = true };
$('jump').onclick = () => { nearEnd = true; stick() };
new ResizeObserver(stick).observe(log);

// What an agent is in the middle of goes below its step until it is complete.
function settle(a) {
  typing = typing.filter(t => t.agent !== a);
  steps[a]?.live?.remove();
  if (steps[a]) steps[a].live = null;
}
let painting = false;
function paintTyping() {
  painting = false;
  for (const a of both) {
    const t = typing.find(t => t.agent === a), step = steps[a];
    if (lanes) {
      if (t) laneSays(a, t.file ? 'Writing ' + t.file + (t.lines ? ` · ${count(t.lines, 'line')}` : '') : t.text ? 'Writing its report' : t.doing);
      if (t?.tail) lane(a).shape.replaceChildren(...t.tail.split('\n').map(line => {
        const words = line.trim().length, bar = el('i'), x = Math.min(40, (line.length - line.trimStart().length) * 2);
        bar.style.setProperty('--x', x); bar.style.setProperty('--w', words && Math.min(100 - x, 3 + words * 1.4));
        return bar;
      }));
      continue;
    }
    if (!step) continue;
    if (!t?.text && !t?.file) { settle(a); if (t) typing.push(t); continue }
    if (!step.live) { step.live = el('div'); step.live.setAttribute('aria-live', 'off'); step.lastChild.append(step.live) }
    if (t.text) { step.live.className = 'body live typing'; step.live.replaceChildren(); render(step.live, t.text) }
    else {
      step.live.className = 'live';
      step.live.replaceChildren(el('div', 'writing', el('div', '', icon('file'), el('b', 'mono', t.file), t.lines ? el('span', '', count(t.lines, 'line')) : null), el('pre', '', t.tail || '')));
    }
  }
  status(); stick();
}

// ---- A race ----
function lane(a) {
  if (!lanes) {
    lanes = {};
    for (const x of both) {
      const time = el('time'), now = el('span', 'now', 'Starting'), shape = el('div', 'shape'), inner = el('div');
      const box = el('details', 'lane busy ' + x, el('summary', '', ring(), el('span', 'who', names[x]), el('span', '', time, fold()), now, shape), inner);
      lanes[x] = { box, time, now, shape, inner };
    }
    log.append(el('div', 'race', lanes.claude.box, lanes.codex.box));
  }
  return lanes[a];
}
const laneSays = (a, text) => { if (text) lane(a).now.textContent = text };
function settled() { // these versions are gone, only their pictures stay
  document.querySelectorAll('.version:has(nav)').forEach(v => { v.querySelector('nav').remove(); if (v.querySelector('img')) larger(v.firstChild); else v.firstChild.remove() });
  document.querySelectorAll('.versions>.opts').forEach(o => o.remove());
  lanes = pair = null; steps = {};
}
function reveal() { // the race is over, so the user may look at how they did it
  document.querySelectorAll('.lane:not(.told)').forEach(l => { l.classList.add('told'); l.classList.remove('busy') });
  settled();
}

// ---- What happens. A conversation that is opened again sends its events once more. ----
const fresh = e => !e.old;
const place = e => e.racing ? lane(e.agent).inner : log;
const on = {
  typing(e) { typing = e.now || []; if (!painting) { painting = true; requestAnimationFrame(paintTyping) } },
  limit(e) { if (accounts[e.agent]) accounts[e.agent].limit = e.limit; paintAccounts() },
  clear() { steps = {}; typing = []; current = lanes = pair = ask = waiting = null; $('title').textContent = ''; log.replaceChildren(); empty(); setRunning(false); loadChats(); if (view.version) showVersion('') },
  user(e) {
    log.append(bubble(e));
    if (!$('title').textContent) $('title').textContent = (e.text || '').split('\n')[0].slice(0, 120) || 'Conversation';
    steps = {}; current = lanes = pair = null;
    setRunning(true); if (fresh(e)) loadChats();
  },
  note(e) {
    const now = (e.to || '').split(' ').filter(Boolean), later = both.filter(a => !now.includes(a));
    log.append(bubble(e, now.length === 2 ? 'They have this now' : now.length ? `${names[now[0]]} has this now. ${names[later[0]]} gets it at its next step.` : 'They get this at their next step'));
  },
  answer(e) {
    const race = waiting?.type === 'versions', short = race && /^(A|B|Neither)$/i.test(e.text);
    closeAsk(e.text); log.append(bubble(short && e.text.length === 1 ? { ...e, text: 'Version ' + e.text.toUpperCase() } : e));
    if (race) { if (!short) settled(); if (view.version) showVersion('') }
  },
  notice(e) { log.append(el('div', 'notice', e.text)) },
  undo(e) { log.append(el('div', 'end', icon('tick'), el('div', '', e.text))); loadUndo() },
  step(e) {
    settle(e.agent);
    const s = el('details', 'step busy ' + e.agent, el('summary', '', ring(), el('span', 'who', names[e.agent]), el('span', 'what', e.text), fold()), el('div', 'body'));
    s.open = true; s.dataset.agent = e.agent; s.dataset.title = e.text; s.since = e.at;
    if (e.racing) { const l = lane(e.agent); l.since ??= e.at; laneSays(e.agent, e.text === 'Fix' ? 'Fixing an error on its page' : 'Thinking') }
    place(e).append(s);
    steps[e.agent] = current = s;
  },
  text(e) {
    settle(e.agent);
    const s = steps[e.agent]; if (!s) return;
    render(s.lastChild, e.text); s.tools = null;
  },
  tool(e) {
    settle(e.agent);
    const s = steps[e.agent]; if (!s) return;
    if (!s.tools) { s.tools = el('details', 'tools', el('summary'), el('ul')); s.lastChild.append(s.tools) }
    for (const line of e.text.split('\n')) s.tools.lastChild.append(el('li', '', line));
    s.tools.firstChild.textContent = count(s.tools.lastChild.children.length, 'action');
    if (e.racing) laneSays(e.agent, e.text.split('\n')[0]);
  },
  picture(e) {
    const s = steps[e.agent]; if (!s) return;
    const line = el('figcaption', '', el('span', '', e.text));
    if (e.page) line.append(button('line small', () => openView({ page: e.page }), 'Try it'));
    if (e.errors) line.append(el('details', '', el('summary', '', count(e.errors.length, 'error') + ' in the browser'), el('ul', '', ...e.errors.map(x => el('li', '', x)))));
    if (e.why) line.append(noPicture(e.why));
    s.lastChild.append(el('figure', 'shown', e.pictures ? picture(e.pictures[0], `${names[e.agent]}'s picture of ${e.text}`) : null, line));
    s.tools = null;
    if (e.page && fresh(e)) { loadPages(); if (!view.open) showPage(e.page) }
  },
  stepEnd(e) { settle(e.agent); steps[e.agent]?.classList.remove('busy'); if (fresh(e) && !e.racing) loadPages() },
  laneEnd(e) { const l = lane(e.agent); l.ended = true; l.box.classList.remove('busy'); laneSays(e.agent, e.ok ? 'Done' : 'Could not finish'); steps[e.agent]?.classList.remove('busy') },
  ask(e) {
    const you = e.to === 'user', card = el('div', 'ask ' + e.agent, el('h3', '', ring(), e.pause ? (/ has reached /.test(e.text) ? 'Usage limit' : 'Usage pause') : `${names[e.agent]} asks ${you ? 'you' : names[e.to]}`), inline(el('div', 'q'), e.text));
    if (you) {
      const opts = el('div', 'opts'), add = (text, cls, answer = text) => { const b = button(cls, () => reply(answer), text); b.dataset.answer = answer; opts.append(b) };
      (e.options || []).forEach(o => add(o, ''));
      if (!e.pause) add('You decide', 'you', 'You decide. Use your best judgment.');
      card.append(opts); ask = card; waiting = e; paint(); if (fresh(e)) chirp();
    } else if (e.options) render(card, e.options.map(o => '- ' + o).join('\n'));
    log.append(card);
  },
  versions(e) {
    pair = {};
    const one = e.versions.length === 1, cards = e.versions.map(v => {
      const thumb = button('', () => openView({ version: v.label, page: v.page }), v.picture ? Object.assign(el('img'), { src: src(v.picture), alt: 'Version ' + v.label, onload: stick }) : v.page ? 'Open it' : 'No page to show');
      thumb.disabled = !v.page; if (v.why) thumb.title = v.why;
      const take = button('solid', () => reply(v.label), one ? 'Take it' : 'Pick ' + v.label); take.dataset.answer = v.label;
      const name = el('span', 'name'), attempt = button('line', () => openView({ version: v.label, page: v.page }), 'Try it'); attempt.hidden = !v.page;
      const box = el('div', 'version', thumb, render(el('div', 'body', el('h3', '', 'Version ' + v.label, name, v.errors ? el('span', 'trouble', icon('warn'), count(v.errors.length, 'error')) : null)), v.text || 'No report.'), el('nav', '', attempt, take));
      box.title = v.files?.length ? 'Files: ' + v.files.slice(0, 12).join(', ') : '';
      pair[v.label] = { box, name };
      return box;
    });
    const no = button('line small', () => reply('Neither'), one ? 'Leave it' : 'Neither'); no.dataset.answer = 'Neither';
    ask = el('div', 'versions', el('h3', '', one ? 'One version is ready' : 'Two versions. Which one is better?'), one ? null : el('p', 'plan', 'Try both. The one you pick goes into your folder, and then you see whose it is.'), el('div', 'pair', ...cards), el('div', 'opts', no));
    log.append(ask); waiting = e; paint(); if (fresh(e)) chirp();
  },
  picked(e) {
    if (pair) for (const [label, p] of Object.entries(pair)) {
      const won = label === e.text, a = won ? e.agent : otherOf(e.agent);
      p.box.classList.add('told', a, won ? 'won' : 'lost'); p.name.textContent = names[a];
    }
    score = e.score;
    log.append(el('div', 'end ' + e.agent, icon('tick'), el('div', '', `You picked ${names[e.agent]}. So far it is ${names.claude} ${score.claude}, ${names.codex} ${score.codex}.`)));
    if (!fresh(e)) return;
    set({ mode: 'build', lead: e.agent }); // it knows its own version best
    if (e.page) showPage(e.page);
  },
  runEnd(e) {
    closeAsk(); both.forEach(settle); reveal(); current = null;
    document.querySelectorAll('.step.busy').forEach(s => s.classList.remove('busy'));
    const box = el('div', 'end' + (e.ok ? '' : ' bad'), icon(e.ok ? 'tick' : 'warn'), el('div', '', e.text));
    if (e.build) {
      const undoIt = button('line small', openUndo, 'Undo'); undoIt.dataset.idle = '';
      const nav = el('nav', '', button('line small', () => attempt(() => openChanges(e.build)), `See changes (${count(e.changed, 'file')})`), undoIt);
      nav.dataset.build = e.build; nav.hidden = true; box.lastChild.append(nav);
    }
    log.append(box);
    document.querySelectorAll('.next').forEach(n => n.remove());
    if (e.ideas) log.append(el('div', 'next', ...e.ideas.map(t => button('', () => suggest(t), t))));
    setRunning(false); loadUndo();
    if (fresh(e)) { loadPages(); loadChats(); chirp() }
  },
};
function show(e) {
  if (e.type === 'typing') return on.typing(e);
  if (e.type !== 'limit' && e.type !== 'clear') $('empty')?.remove();
  on[e.type]?.(e);
  if (e.type === 'limit') return;
  status(); stick();
  if (!nearEnd) $('jump').hidden = false;
}
const reply = text => attempt(() => api('say', { text }));

// Two short notes, like the two birds. Only when the user is somewhere else.
let audio = null;
function chirp() {
  if (!S.sound || document.hasFocus()) return;
  try {
    audio ??= new AudioContext();
    [[0, 1320, 1760], [.16, 1568, 2093]].forEach(([at, from, to]) => {
      const t = audio.currentTime + at, o = audio.createOscillator(), g = audio.createGain();
      o.frequency.setValueAtTime(from, t); o.frequency.exponentialRampToValueAtTime(to, t + .07);
      g.gain.setValueAtTime(0, t); g.gain.linearRampToValueAtTime(.12, t + .015); g.gain.exponentialRampToValueAtTime(.0001, t + .13);
      o.connect(g).connect(audio.destination); o.start(t); o.stop(t + .14);
    });
  } catch { }
}

// ---- Saved conversations ----
const when = ms => {
  const d = new Date(ms), day = 864e5, today = new Date().setHours(0, 0, 0, 0);
  if (ms >= today) return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  if (ms >= today - day) return 'Yesterday';
  return d.toLocaleDateString([], { day: 'numeric', month: 'short', year: ms < today - 300 * day ? 'numeric' : undefined });
};
async function loadChats() {
  const r = await api('chats').catch(() => null);
  if (!r) return;
  score = r.score;
  $('chats').replaceChildren(...r.chats.map(c => {
    const open = button('', () => c.id !== r.current && openChat(c.id), el('b', '', c.title), el('small', '', c.dir.split(/[\\/]/).filter(Boolean).at(-1) + ' · ' + when(c.updated)));
    const x = button('icon', () => { $('deleteName').textContent = c.title; $('deleteYes').onclick = () => { $('deleteBox').close(); attempt(async () => { await api('chats/delete', { id: c.id }); loadChats() }) }; $('deleteBox').showModal(); $('deleteNo').focus() }, icon('close'));
    x.setAttribute('aria-label', 'Delete ' + c.title); x.title = 'Delete';
    open.title = c.title + '\n' + c.dir; open.dataset.idle = x.dataset.idle = ''; open.disabled = x.disabled = running;
    return el('li', c.id === r.current ? 'now' : '', open, x);
  }));
  if (!r.chats.length) $('chats').append(el('p', '', 'Your conversations will be here.'));
}
const openChat = id => attempt(async () => { nearEnd = true; await api('chats/open', { id }); S = await api('settings'); paint(); moved() });
$('deleteNo').onclick = () => $('deleteBox').close();
$('reset').onclick = () => attempt(async () => { await api('reset', {}); $('task').focus() });

// ---- What a build changed ----
async function openChanges(build) {
  const files = await api('changes?build=' + encodeURIComponent(build)), few = files.length <= 3;
  $('changesTitle').textContent = count(files.length, 'file') + ' changed';
  $('changesList').replaceChildren(...files.map((f, i) => {
    const lines = el('div', 'diff'), d = el('details', '', el('summary', '', fold(), el('b', '', f.path), f.kind === 'changed' ? null : el('span', 'plan', f.kind === 'added' ? 'New' : 'Removed'),
      f.added ? el('span', 'mono plus', '+' + f.added) : null, f.removed ? el('span', 'mono minus', '−' + f.removed) : null), lines);
    d.ontoggle = () => { // built when it is opened, because there can be a lot
      if (!d.open || lines.firstChild) return;
      if (f.note || !f.hunks) { lines.append(el('div', 'gap', '    ' + (f.note ? 'This is ' + f.note + '.' : 'Only the line ends changed.').replace('is too', 'file is too'))); return }
      f.hunks.forEach((h, n) => {
        if (n) lines.append(el('div', 'gap', '    …'));
        let old = h.old, now = h.new;
        for (const l of h.lines) {
          const k = l[0], num = k === '-' ? old : now;
          if (k !== '+') old++; if (k !== '-') now++;
          lines.append(el('div', k === '+' ? 'add' : k === '-' ? 'del' : '', el('i', '', String(num)), (k === ' ' ? '  ' : k === '+' ? '+ ' : '− ') + l.slice(1)));
        }
      });
    };
    d.open = few || i === 0;
    return d;
  }));
  $('changes').showModal(); $('changesList').scrollTop = 0; $('changesClose').focus();
}
$('changesClose').onclick = () => $('changes').close();

// ---- Undo. The app works out the list, and does only what the list says. ----
async function loadUndo() {
  try { undo = await api('undo') } catch { undo = {} }
  const b = $('undo'); b.hidden = !undo.available; b.lastChild.textContent = undo.redo ? 'Redo last build' : 'Undo last build';
  document.querySelectorAll('nav[data-build]').forEach(n => { n.hidden = !undo.available || n.dataset.build !== undo.build; n.lastChild.textContent = undo.redo ? 'Redo' : 'Undo'; n.lastChild.disabled = running });
  stick();
}
let undoPlan = null;
async function fillUndo() {
  const p = undoPlan = await api('undo/plan', {}), n = p.changes.length, of = k => p.changes.filter(c => c.kind === k).map(c => c.path);
  $('undoTitle').textContent = p.redo ? 'Put the last build back?' : 'Undo the last build?';
  $('undoWhy').textContent = n ? (p.redo ? 'This puts the build\'s changes back in your project.' : 'This puts your project back to how it was before the build.') : 'There is nothing to change. These files are already as they were, or you have changed them since.';
  const list = (title, paths) => paths.length ? [el('h3', '', `${title} (${paths.length})`), el('ul', '', ...paths.map(x => el('li', '', x)))] : [];
  $('undoLists').replaceChildren(...list(p.redo ? 'Changed again' : 'Put back to the earlier version', of('restore')), ...list(p.redo ? 'Added again' : 'Brought back', of('create')),
    ...list(p.redo ? 'Removed again' : 'Removed, because the build added them', of('remove')), ...list('Left alone, because they have changed since or cannot be read', p.skipped));
  $('undoLists').hidden = !n && !p.skipped.length;
  $('undoNote').textContent = n ? `Nothing else in the project changes. ${p.redo ? 'You can undo this again.' : 'You can put it all back with Redo.'}${p.redo ? '' : ' If you edited one of these files while they were working on it, that edit goes too.'} Git history and installed packages are not touched.` : '';
  $('undoYes').hidden = !n; $('undoYes').textContent = (p.redo ? 'Redo ' : 'Undo ') + count(n, 'file'); $('undoNo').textContent = n ? 'Cancel' : 'Close';
}
async function openUndo() { $('undoErr').textContent = ''; await attempt(async () => { await fillUndo(); $('undoBox').showModal(); $('undoNo').focus() }) }
$('undo').onclick = openUndo; $('undoNo').onclick = () => $('undoBox').close();
$('undoYes').onclick = async () => {
  $('undoErr').textContent = ''; $('undoYes').disabled = true;
  try { await api('undo', { id: undoPlan.id }); $('undoBox').close(); loadPages() }
  catch (e) { $('undoErr').textContent = e.message; await fillUndo().catch(() => { }) }
  $('undoYes').disabled = false; loadUndo();
};

// ---- Preview. The page runs in a frame with an address of its own, which the
// browser keeps apart from this window. Nothing it says is trusted. ----
const view = { open: false, closed: false, version: '', origin: '', page: '', pages: [], frame: null, errors: [], outside: [], net: false, link: '', newer: false, y: 0 };
const query = () => '?version=' + encodeURIComponent(view.version);
const pathOf = page => '/' + page.split('/').map(encodeURIComponent).join('/');

// loadPages asks what there is to show.
async function loadPages() {
  const version = view.version, r = S.dir || version ? await api('preview' + query()).catch(() => null) : null;
  if (version !== view.version) return;
  view.pages = r?.pages || []; view.origin = r?.origin || ''; view.net = !!r?.net; view.first = r?.page || ''; view.waiting = !!r?.waiting;
  $('openView').hidden = !view.pages.length && !view.open;
  if (view.open) {
    if (!view.pages.includes(view.page)) go(view.first);
    paintView();
  }
}
function go(page) { // also starts the page again
  view.page = page || ''; view.errors = []; view.outside = []; view.link = ''; view.newer = false; view.seen = null;
  pointing(false);
  const stage = $('stage');
  if (!view.page) { view.frame = null; stage.replaceChildren(el('div', '', view.waiting ? 'The pages of this project only work after a build step, so there is nothing to show yet.' : 'There is no page to show yet. It appears here as soon as they make one.')); paintView(); return }
  if (!view.frame) {
    const f = view.frame = el('iframe');
    f.title = 'Preview'; f.sandbox = 'allow-scripts allow-same-origin allow-forms allow-modals allow-pointer-lock allow-downloads'; f.allow = 'fullscreen; autoplay; gamepad; clipboard-write'; f.referrerPolicy = 'no-referrer';
    stage.replaceChildren(f);
  }
  view.frame.src = view.origin + pathOf(view.page);
  paintView();
}
function paintView() {
  document.body.classList.toggle('viewing', view.open);
  $('openView').hidden = !view.pages.length && !view.open; $('openView').setAttribute('aria-expanded', view.open);
  const pages = view.pages.includes(view.page) || !view.page ? view.pages : [view.page, ...view.pages];
  $('page').replaceChildren(...pages.map(p => new Option(p, p))); $('page').value = view.page; $('page').disabled = pages.length < 2;
  $('pageBox').hidden = !pages.length || pages.length < 2 && !!view.version; $('pageBox').lastElementChild.style.display = pages.length < 2 ? 'none' : '';
  const v = waiting?.type === 'versions' ? waiting.versions : [];
  $('versions').hidden = !view.version;
  $('versions').replaceChildren(...v.map(x => { const i = el('input'); i.type = 'radio'; i.name = 'version'; i.value = x.label; i.checked = x.label === view.version; i.onchange = () => showVersion(x.label, x.page); return el('label', '', i, 'Version ' + x.label) }));
  $('take').hidden = !view.version; $('take').textContent = 'Pick ' + view.version;
  for (const id of ['point', 'phone', 'reload', 'browser']) $(id).disabled = !view.page;
  const bars = [], bar = (cls, name, ...kids) => bars.push(el('div', cls, icon(name), ...kids)), x = f => { const b = button('icon', () => { f(); paintView() }, icon('close')); b.setAttribute('aria-label', 'Close'); return b };
  if (view.link) bar('', 'out', el('p', '', 'This link goes to ' + view.link), button('line small', () => { const url = view.link; view.link = ''; paintView(); attempt(() => api('open', { url })) }, 'Open in your browser'), x(() => view.link = ''));
  if (view.newer) bar('', 'check', el('p', '', 'There is a newer version of this page.'), button('line small', () => go(view.page), 'Show it'));
  if (view.outside.length && !view.net) bar('', 'net', el('p', '', 'This page wants to use the internet (' + view.outside.slice(0, 3).join(', ') + (view.outside.length > 3 ? ' and more' : '') + ').'),
    button('line small', () => attempt(async () => { await api('preview/net', { version: view.version, on: true }); view.net = true; go(view.page) }), 'Allow until I close Pairwren'), x(() => view.outside = []));
  if (view.errors.length) bar('bad', 'warn', el('details', '', el('summary', '', count(view.errors.length, 'error') + ' on this page'), el('ul', '', ...view.errors.map(t => el('li', '', t)))),
    view.version ? null : button('line small', () => suggest(`The preview shows ${view.errors.length === 1 ? 'this error' : 'these errors'} on ${view.page}. Find the cause and fix it:\n- ` + view.errors.join('\n- ')), 'Ask them to fix it'));
  $('bars').replaceChildren(...bars);
}
function openView({ version = '', page = '', quiet = false } = {}) {
  view.open = true; $('view').hidden = false;
  if (!quiet) view.closed = false;
  if (innerWidth < 1300 && !document.body.classList.contains('noside')) { side(false); view.hidSide = true }
  return showVersion(version, page);
}
// showPage shows a page without being asked to, unless that would be in the way.
function showPage(page) {
  if (view.open) showVersion('', page);
  else if (!view.closed && innerWidth > 900) openView({ page, quiet: true });
}
async function showVersion(version, page = '') {
  if (version !== view.version) { view.version = version; view.page = ''; view.frame = null }
  if (page) view.page = page;
  const old = view.page && view.frame?.src;
  await loadPages();
  if (view.open && !version && !view.pages.length && !view.page) return closeView();
  if (view.open && (page || !old)) go(page && (view.pages.includes(page) || version) ? page : view.first);
}
function closeView() {
  if (!view.open) return;
  view.open = false; $('view').hidden = true; view.frame = null; $('stage').replaceChildren();
  document.body.classList.remove('whole'); $('wide').setAttribute('aria-pressed', 'false');
  if (view.hidSide) { side(true); view.hidSide = false }
  if (view.version) { view.version = ''; view.page = ''; loadPages() }
  paintView();
}
$('openView').onclick = () => view.open ? $('closeView').click() : openView();
$('closeView').onclick = () => { closeView(); view.closed = true }; // then it does not open by itself again
$('page').onchange = () => go($('page').value);
$('reload').onclick = () => go(view.page);
$('take').onclick = () => reply(view.version);
$('browser').onclick = () => attempt(() => api('open', { page: view.page, version: view.version }));
$('phone').onclick = () => $('phone').setAttribute('aria-pressed', $('view').classList.toggle('phone'));
$('wide').onclick = () => $('wide').setAttribute('aria-pressed', document.body.classList.toggle('whole'));

const say = m => view.frame?.contentWindow?.postMessage({ pairwren: m, y: view.y }, view.origin);
function pointing(on) { if ((($('point').getAttribute('aria-pressed') === 'true') !== on)) { $('point').setAttribute('aria-pressed', on); if (view.frame) say(on ? 'point' : 'stop') } }
$('point').onclick = () => { const on = $('point').getAttribute('aria-pressed') !== 'true'; pointing(on); if (on) view.frame.focus() };
addEventListener('keydown', e => { if (e.key === 'Escape') pointing(false) });

addEventListener('message', e => {
  const m = e.data?.pairwren, text = (s, n) => typeof s === 'string' ? s.slice(0, n) : '';
  if (!view.frame || e.source !== view.frame.contentWindow || e.origin !== view.origin || typeof m !== 'object' || !m) return;
  const add = (list, t) => { if (t && list.length < 20 && !list.includes(t)) { list.push(t); paintView() } };
  if (m.kind === 'page') {
    const page = text(m.page, 300) || view.page;
    if (page !== view.page) { view.page = page; view.y = 0 }
    if (view.y) say('scroll');
    paintView();
  }
  if (m.kind === 'scroll') view.y = +m.y || 0;
  if (m.kind === 'error' || m.kind === 'missing') add(view.errors, text(m.text, 400) + (m.file && m.line ? ` (${text(m.file, 200)}, line ${+m.line})` : ''));
  if (m.kind === 'outside') add(view.outside, text(m.text, 200).replace(/^\w+:\/\//, '').split(/[/ ]/)[0]);
  if (m.kind === 'link') { view.link = text(m.url, 2000); paintView() }
  if (m.kind === 'pointed' && $('point').getAttribute('aria-pressed') === 'true') { // only when the user asked for it
    pointing(false);
    if (m.none) return;
    if (points.length === 5) return fail('You can point at up to 5 things at a time.');
    points.push({ page: text(m.page, 300) || view.page, version: view.version, name: text(m.name, 100), selector: text(m.selector, 600), html: text(m.html, 400), spot: text(m.spot, 300) });
    if (innerWidth <= 900) closeView();
    paintShots(); $('task').focus();
  }
});

// The preview follows the files. It waits until they have been quiet for a moment,
// and does not interrupt somebody who is busy with the page.
setInterval(async () => {
  if (!view.open || !view.frame || document.hidden) return;
  const frame = view.frame, s = await api('preview/stamp' + query()).catch(() => null);
  if (!s || frame !== view.frame) return;
  const quiet = s.now === view.seen;
  view.seen = s.now;
  if (!s.changed || !quiet || s.now === view.tried) return;
  view.tried = s.now; // once is enough, because the page may not use that file any more
  if (document.activeElement === frame && document.hasFocus()) { view.newer = true; paintView() } else go(view.page);
}, 1000);

const split = $('split');
const resize = x => { const n = Math.round(Math.min(80, Math.max(20, 100 * (innerWidth - x) / innerWidth))); S.split = n; document.documentElement.style.setProperty('--split', n + '%') };
split.onpointerdown = e => { split.setPointerCapture(e.pointerId); document.body.classList.add('sizing') };
split.onpointermove = e => { if (split.hasPointerCapture(e.pointerId)) resize(e.clientX) };
split.onpointerup = split.onpointercancel = () => { document.body.classList.remove('sizing'); save() };
split.onkeydown = e => { const by = { ArrowLeft: 2, ArrowRight: -2 }[e.key]; if (by) { S.split = Math.min(80, Math.max(20, S.split + by)); paint(); save() } };

// ---- Files and pictures from the user. Pictures are made smaller here, which
// also drops hidden data such as where a photo was taken. ----
const maxShots = 6, maxFiles = 10;
let adding = 0;
const upload = async (path, body) => { const r = await fetch('/api/' + path, { method: 'POST', headers: { 'X-Token': token }, body }), j = await r.json(); if (!r.ok) throw new Error(j.error); return j };
async function addFiles(files) {
  files = [...files];
  if (!files.length) return;
  adding++; $('send').disabled = true;
  try {
    await attempt(async () => {
      for (const f of files) {
        let bmp = null;
        if (/^image\/(?!svg)/.test(f.type)) try { bmp = await createImageBitmap(f) } catch { }
        if (!bmp) {
          if (shots.filter(s => s.file).length >= maxFiles) throw new Error(`You can send up to ${maxFiles} files at a time.`);
          if (f.size > 50 * 2 ** 20) throw new Error(`${f.name} is larger than 50 MB. Put it in the project folder instead.`);
          let body;
          try { body = await f.arrayBuffer() } catch { throw new Error(`${f.name} cannot be read. To share a whole folder, choose it as the project folder.`) }
          const j = await upload('file?name=' + encodeURIComponent(f.name || 'file'), body);
          shots.push({ id: j.id, file: j.name }); paintShots(); continue;
        }
        if (shots.filter(s => !s.file).length >= maxShots) { bmp.close(); throw new Error(`You can send up to ${maxShots} pictures at a time.`) }
        const k = Math.min(1, 2000 / Math.max(bmp.width, bmp.height)), c = document.createElement('canvas');
        c.width = Math.max(1, Math.round(bmp.width * k)); c.height = Math.max(1, Math.round(bmp.height * k));
        const g = c.getContext('2d'); g.drawImage(bmp, 0, 0, c.width, c.height); bmp.close();
        const to = (t, q) => new Promise(r => c.toBlob(r, t, q));
        let b = await to('image/png');
        if (b.size > 3e6) { g.globalCompositeOperation = 'destination-over'; g.fillStyle = '#fff'; g.fillRect(0, 0, c.width, c.height); b = await to('image/jpeg', .88) }
        shots.push({ id: (await upload('picture', b)).id }); paintShots();
      }
    });
  } finally { if (!--adding) $('send').disabled = false }
}
function paintShots() {
  const item = (node, label, drop) => { const x = button('', () => { drop(); paintShots() }, icon('close')); x.setAttribute('aria-label', 'Remove ' + label); return el('span', '', node, x) };
  $('shots').replaceChildren(
    ...points.map(p => item(spotChip(p.name), p.name, () => points = points.filter(o => o !== p))),
    ...shots.map((s, i) => { let n; if (s.file) n = fileChip(s.file); else { n = el('img'); n.src = src(s.id); n.alt = 'Picture ' + (i + 1) } return item(n, s.file || 'picture ' + (i + 1), () => shots = shots.filter(o => o !== s)) }));
  paint();
}
$('attach').onclick = () => $('file').click();
$('file').onchange = () => { const f = [...$('file').files]; $('file').value = ''; addFiles(f) };
$('task').onpaste = e => { const f = [...e.clipboardData.files]; if (f.length && !e.clipboardData.getData('text/plain')) { e.preventDefault(); addFiles(f) } };
addEventListener('dragover', e => { e.preventDefault(); if (e.dataTransfer.types.includes('Files')) $('form').classList.add('drop') });
addEventListener('dragleave', e => { if (!e.relatedTarget) $('form').classList.remove('drop') });
addEventListener('drop', e => { e.preventDefault(); $('form').classList.remove('drop'); addFiles(e.dataTransfer.files) });
$('viewer').onclick = () => $('viewer').close();

// ---- Accounts and setup ----
function paintAccounts() {
  $('accounts').replaceChildren(...both.flatMap(a => {
    const acc = accounts[a], d = el('div', 'account ' + a + (acc ? '' : ' busy'), ring(), el('b', '', names[a]));
    if (!acc) d.append(el('span', 'plan', 'Checking'));
    else if (acc.state === 'ready') {
      d.append(el('span', 'plan', acc.plan || 'Signed in'));
      // A limit that has started again since we asked is not worth showing.
      if (acc.limit && !(acc.limit.resets && acc.limit.resets * 1000 < Date.now())) {
        const n = Math.round(acc.limit.percent), l = el('div', 'limit ' + a + (n >= 80 ? ' high' : ''), el('i'), `${n}% of 5-hour limit`);
        l.style.setProperty('--p', Math.min(100, n) + '%');
        if (acc.limit.resets) l.title = 'Starts again at ' + new Date(acc.limit.resets * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
        return [d, l];
      }
    } else { const install = acc.state === 'missing'; d.append(button('line small', () => attempt(() => openSetup(a, install ? 'install' : 'login')), install ? 'Install' : 'Sign in')) }
    return d;
  }));
}
async function agents() {
  $('check').disabled = true;
  await attempt(async () => {
    for (const a of await api('agents')) {
      accounts[a.agent] = a;
      const id = S[modelKey[a.agent]];
      if (id && a.models?.length && !a.models.some(m => m.id === id)) { S[modelKey[a.agent]] = ''; save(); fail(`${names[a.agent]}'s model "${id}" is not in your account's list, so it is back on Default.`) }
      const e = keptEffort(a.agent, chosen(a.agent));
      if (e !== S[effortKey[a.agent]]) { S[effortKey[a.agent]] = e; save() }
    }
  });
  $('check').disabled = false; paintAccounts(); paint();
}
// Every step has a manual route, because Windows can block the automatic one without telling us.
async function openSetup(agent, action) {
  const tool = toolNames[agent], install = action === 'install';
  const { command } = await api('setup', { agent, action });
  $('setupTitle').textContent = (install ? 'Install ' : 'Sign in to ') + tool;
  $('setupWhy').textContent = install ? `Pairwren works through ${tool}, a separate tool from the ${names[agent]} app. This is the official installer${agent === 'codex' ? ', with one line changed so it also works on PCs where it stops with an OSArchitecture error' : ''}.` : `This signs ${tool} in to your ${names[agent]} account.`;
  $('setupSteps').replaceChildren(...(install
    ? ['Copy the command below.', 'Open PowerShell. It may open behind this window.', 'Right-click in PowerShell to paste, then press Enter and wait for it to finish. It can look frozen for a few minutes while it downloads.' + (agent === 'codex' ? ' If it asks to start Codex now, type n.' : '')]
    : ['Open the sign-in. A black window opens, then your browser. Keep the black window open until you are done.', 'Approve it once in the browser, and wait for the page to say it worked.', 'If nothing opens, copy the command below, paste it into PowerShell and press Enter.']).map(t => el('li', '', t)));
  $('setupCmd').textContent = command; $('setupErr').textContent = ''; $('setupCopy').textContent = 'Copy command';
  $('setupOpen').textContent = install ? 'Open PowerShell' : 'Open sign-in';
  $('setupOpen').onclick = async () => {
    $('setupErr').textContent = '';
    try { await api('setup', { agent, action: install ? 'openTerminal' : 'openLogin' }) }
    catch (e) { $('setupErr').textContent = 'Windows did not open it (' + e.message + '). Open PowerShell from the Start menu instead.' }
  };
  $('setup').showModal();
}
$('setupCopy').onclick = async () => {
  try { await navigator.clipboard.writeText($('setupCmd').textContent); $('setupCopy').textContent = 'Copied' }
  catch { getSelection().selectAllChildren($('setupCmd')); $('setupCopy').textContent = 'Press Ctrl+C' }
};
const recheck = () => { accounts = {}; paintAccounts(); agents() };
$('setupDone').onclick = () => { $('setup').close(); recheck() };
$('check').onclick = recheck;
$('openSettings').onclick = () => $('settings').showModal();
$('settingsDone').onclick = () => $('settings').close();
$('sound').onchange = () => set({ sound: $('sound').checked });
$('settings').onclose = async () => {
  if (running) return;
  const dir = $('dir').value.trim(), other = dir !== S.dir;
  await set({ dir, claudeCommands: $('claudeCommands').checked, planFirst: $('planFirst').checked, extras: $('extras').checked, pause: +$('pause').value });
  if (other) moved();
};

// ---- Sending ----
$('stop').onclick = () => attempt(() => api('stop', {}));
function grow() { const t = $('task'); t.style.height = 'auto'; t.style.height = Math.min(t.scrollHeight, 200) + 'px' }
$('task').oninput = grow;
$('task').onkeydown = e => { if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); $('form').requestSubmit() } };
$('form').onsubmit = e => {
  e.preventDefault();
  if (adding) return;
  attempt(async () => {
    const text = $('task').value, with_ = { pictures: shots.filter(s => !s.file).map(s => s.id), files: shots.filter(s => s.file).map(s => s.id), points };
    if (running) await api('say', { text, ...with_ }); else await api('run', { task: text, settings: S, ...with_ });
    shots = []; points = []; $('task').value = ''; paintShots(); grow(); nearEnd = true; stick();
  });
};

paintAccounts(); empty();
attempt(async () => {
  S = await api('settings'); paint();
  new EventSource('/api/events?t=' + token).onmessage = m => show(JSON.parse(m.data));
  loadUndo(); loadChats(); loadPages(); agents();
});
