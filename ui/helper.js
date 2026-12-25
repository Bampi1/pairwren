// Runs inside every page the preview shows, before the page's own scripts. It
// tells Pairwren what goes wrong, and lets the user point at things. The page is
// not trusted, so Pairwren treats everything from here as text and nothing more.
(function (config) {
  'use strict';
  const post = window.fetch.bind(window), up = window.parent;
  const tell = config.check
    ? m => post('/__pairwren/report', { method: 'POST', body: JSON.stringify(m), keepalive: true }).catch(() => {})
    : m => up !== window && up.postMessage({ pairwren: m }, config.app);
  const cut = (s, n) => { s = String(s); return s.length > n ? s.slice(0, n - 1) + '…' : s };
  const at = u => { try { return new URL(u, document.baseURI) } catch { return null } };
  const decoded = s => { try { return decodeURIComponent(s) } catch { return s } };
  const here = u => u.origin === location.origin;
  const nameOf = u => !u ? '' : here(u) ? decoded(u.pathname).slice(1) : u.origin === 'null' ? u.protocol : u.origin + u.pathname;

  // ---- What goes wrong ----
  const seen = new Set();
  function report(kind, text, file, line) {
    const m = { kind, text: cut(text, 400), file: cut(file || '', 300), line: line | 0 }, key = JSON.stringify(m);
    if (seen.size >= 25 || seen.has(key)) return;
    seen.add(key);
    tell(m);
  }
  function lost(url, handled) {
    const u = at(url);
    if (u && /^(https?|file):$/.test(u.protocol)) report(!here(u) ? 'outside' : handled ? 'console' : 'missing', nameOf(u) + ' did not load', '');
  }
  addEventListener('error', e => {
    const t = e.target;
    if (t && t !== window && t.nodeType === 1) {
      const url = t.currentSrc || t.src || t.href || t.data;
      if (typeof url === 'string' && url) lost(url, typeof t.onerror === 'function');
    } else if (!/^ResizeObserver loop/.test(e.message)) {
      report(e.message === 'Script error.' ? 'console' : 'error', e.message, nameOf(at(e.filename || location.href)), e.lineno);
    }
  }, true);
  addEventListener('unhandledrejection', e => {
    const r = e.reason, name = r && r.name;
    // Browsers refuse some things until the user has clicked, which is normal.
    const normal = /^(NotAllowedError|AbortError|SecurityError)$/.test(name) || /Failed to fetch/.test(r && r.message);
    report(normal ? 'console' : 'error', 'Uncaught (in promise) ' + (r && r.stack ? String(r.stack).split('\n    at ')[0] : r), '');
  });
  addEventListener('securitypolicyviolation', e => {
    const u = at(e.blockedURI);
    if (u && /^(https?|wss?):$/.test(u.protocol)) report('outside', u.host, '');
  });
  try { // pictures and fonts that a style sheet asks for
    new PerformanceObserver(l => l.getEntries().forEach(r => { if (r.initiatorType === 'css' && r.responseStatus >= 400) lost(r.name) }))
      .observe({ type: 'resource', buffered: true });
  } catch {}
  const log = console.error;
  console.error = function (...a) {
    log.apply(console, a);
    try { report('console', a.map(x => x instanceof Error ? x.name + ': ' + x.message : typeof x === 'object' ? JSON.stringify(x) : x).join(' ')) } catch {}
  };
  // It would keep an old version of the page, so the preview does without.
  if (window.ServiceWorkerContainer) ServiceWorkerContainer.prototype.register = () => new Promise(() => {});

  if (config.check) { // nobody is there to click them away
    window.alert = window.print = () => {};
    window.confirm = () => true;
    window.prompt = (_, d) => d === undefined ? null : String(d);
    // Nothing else on the PC may open by itself, such as the mail program.
    if (window.navigation) navigation.addEventListener('navigate', e => { if (!/^(https?|blob|data|about):/.test(e.destination.url)) e.preventDefault() });
    return;
  }

  // The page's policy has no word for this way out, so it is closed here.
  if (!config.net) window.RTCPeerConnection = window.webkitRTCPeerConnection = function () { report('outside', 'calls', ''); throw new DOMException('Not available in the preview', 'NotAllowedError') };

  // ---- Where the user is ----
  const page = () => decoded(location.pathname).slice(1);
  addEventListener('DOMContentLoaded', () => tell({ kind: 'page', page: page(), title: cut(document.title, 200) }));
  let resting = 0;
  addEventListener('scroll', () => { clearTimeout(resting); resting = setTimeout(() => tell({ kind: 'scroll', y: Math.round(scrollY) }), 120) }, { passive: true });

  function leave(url, e) {
    const u = at(url);
    if (!u || here(u) || !/^(https?|mailto):$/.test(u.protocol)) return false;
    if (e) e.preventDefault();
    tell({ kind: 'link', url: cut(u.href, 2000) });
    return true;
  }
  addEventListener('click', e => {
    const a = !e.defaultPrevented && !e.button && e.composedPath().find(n => n.localName === 'a' && n.href);
    if (!a) return;
    const url = typeof a.href === 'string' ? a.href : a.href.baseVal; // links in drawings
    // New windows are not possible here, so the page opens in this one.
    if (!leave(url, e) && a.target && !/^_(self|top|parent)$/.test(a.target) && !a.hasAttribute('download') && here(at(url) || location)) { e.preventDefault(); location.href = url }
  });
  window.open = url => { if (url && !leave(url)) location.href = url; return null };
  // Scripts can leave, too.
  if (window.navigation) navigation.addEventListener('navigate', e => { if (e.cancelable && leave(e.destination.url)) e.preventDefault() });

  // ---- Pointing ----
  const kinds = { a: 'link', button: 'button', img: 'picture', picture: 'picture', svg: 'drawing', canvas: 'canvas', video: 'video', audio: 'sound player', input: 'field', textarea: 'field', select: 'menu',
    h1: 'heading', h2: 'heading', h3: 'heading', h4: 'heading', h5: 'heading', h6: 'heading', p: 'text', span: 'text', li: 'list item', ul: 'list', ol: 'list', table: 'table', td: 'cell', th: 'cell',
    label: 'label', nav: 'navigation', header: 'header', footer: 'footer', form: 'form', dialog: 'dialog', body: 'page background', html: 'page background' };
  function describe(n) {
    let kind = kinds[n.localName] || (n.ownerSVGElement ? 'drawing' : 'part');
    if (n.localName === 'input' && /^(button|submit|reset)$/.test(n.type)) kind = 'button';
    if (n.localName === 'input' && /^(checkbox|radio|range|color)$/.test(n.type)) kind = n.type;
    if (kind === 'page background') return kind;
    const text = [n.getAttribute('aria-label'), n.getAttribute('alt'), n.labels && n.labels[0] && n.labels[0].innerText, n.placeholder, kind === 'button' && n.value, n.innerText, n.title]
      .map(s => typeof s === 'string' ? s.trim().replace(/\s+/g, ' ') : '').find(Boolean);
    if (text) return kind + ' “' + cut(text, 40) + '”';
    if (n.localName === 'img' && n.src) return kind + ' ' + cut(nameOf(at(n.src)).split('/').pop(), 40);
    return kind + (n.id ? ' #' + cut(n.id, 40) : n.classList && n.classList[0] ? ' .' + cut(n.classList[0], 40) : '');
  }
  function selector(n) {
    const parts = [];
    for (; n && n.nodeType === 1 && n !== document.documentElement && parts.length < 8; n = n.parentElement) {
      if (n.id && n.getRootNode().querySelectorAll('#' + CSS.escape(n.id)).length === 1) { parts.unshift('#' + CSS.escape(n.id)); break }
      const own = n.localName + [...n.classList].slice(0, 2).map(c => '.' + CSS.escape(c)).join('');
      const same = n.parentElement ? [...n.parentElement.children].filter(c => c.localName === n.localName) : [n];
      const alone = same.filter(c => c.matches(own)).length < 2;
      parts.unshift(alone ? own : own + ':nth-of-type(' + (same.indexOf(n) + 1) + ')');
    }
    return cut(parts.join(' > '), 600) || 'body';
  }
  let picker = null;
  function under(x, y) {
    let n = document.elementsFromPoint(x, y).find(n => n !== picker.host);
    while (n && n.shadowRoot) { const inner = n.shadowRoot.elementFromPoint(x, y); if (!inner || inner === n) break; n = inner }
    // The shapes inside an icon mean nothing by themselves.
    if (n && n.ownerSVGElement && n.ownerSVGElement.getBoundingClientRect().width < 80) n = n.ownerSVGElement;
    return n || document.body;
  }
  function stop() { if (picker) { picker.host.remove(); removeEventListener('keydown', picker.key, true); picker = null } }
  function point() {
    stop();
    const host = document.createElement('pairwren-pointer'), root = host.attachShadow({ mode: 'closed' });
    host.style.cssText = 'all:initial;position:fixed;inset:0;z-index:2147483647;cursor:crosshair;touch-action:none';
    root.innerHTML = '<style>div{position:fixed;box-sizing:border-box;pointer-events:none;border:2px solid #0c8068;border-radius:4px;background:#0c806822;box-shadow:0 0 0 1px #fffc,inset 0 0 0 1px #fffc}'
      + 'b{position:fixed;pointer-events:none;font:600 13px/1.3 system-ui,sans-serif;background:#0c8068;color:#fff;border-radius:6px;padding:4px 9px;max-width:260px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}</style><div hidden></div><b hidden></b>';
    const [, box, tag] = root.children;
    let now = null;
    const move = e => {
      now = under(e.clientX, e.clientY);
      const r = now.getBoundingClientRect(), whole = now === document.body || now === document.documentElement;
      const [x, y, w, h] = whole ? [0, 0, innerWidth, innerHeight] : [r.left - 3, r.top - 3, r.width + 6, r.height + 6];
      Object.assign(box.style, { left: x + 'px', top: y + 'px', width: w + 'px', height: h + 'px' });
      tag.textContent = describe(now);
      box.hidden = tag.hidden = false;
      const above = y - tag.offsetHeight - 5;
      Object.assign(tag.style, { left: Math.max(4, Math.min(x, innerWidth - tag.offsetWidth - 4)) + 'px', top: Math.max(4, above >= 4 ? above : Math.min(y + h + 5, innerHeight - tag.offsetHeight - 4)) + 'px' });
    };
    const done = m => { stop(); tell(Object.assign({ kind: 'pointed' }, m)) };
    for (const type of ['pointerdown', 'pointerup', 'mousedown', 'mouseup', 'dblclick', 'contextmenu', 'wheel']) host.addEventListener(type, e => { e.stopPropagation(); if (type !== 'wheel') e.preventDefault() }, { passive: false });
    host.addEventListener('pointermove', move);
    host.addEventListener('pointerleave', () => { box.hidden = tag.hidden = true });
    host.addEventListener('click', e => {
      e.stopPropagation(); e.preventDefault();
      move(e);
      const n = now, r = n.getBoundingClientRect(), whole = n.outerHTML, part = (v, all) => Math.round(100 * v / (all || 1)) + '%';
      let spot = 'It is ' + Math.round(r.width) + ' by ' + Math.round(r.height) + ' pixels, in a window of ' + innerWidth + ' by ' + innerHeight + '.';
      if (n.localName === 'canvas' || n === document.body || n === document.documentElement) spot += ' They clicked ' + part(e.clientX - r.left, r.width) + ' from its left and ' + part(e.clientY - r.top, r.height) + ' from its top.';
      done({ page: page(), name: describe(n), selector: selector(n), html: cut(whole.replace(/\s+/g, ' '), 400), spot });
    });
    const key = e => { if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); done({ none: true }) } };
    addEventListener('keydown', key, true);
    picker = { host, key };
    // An open dialog blocks everything outside of it.
    const inside = document.fullscreenElement || [...document.querySelectorAll('dialog')].filter(d => d.matches(':modal')).pop() || document.documentElement;
    inside.append(host);
    window.focus();
  }

  addEventListener('message', e => {
    if (e.source !== up || e.origin !== config.app || !e.data || typeof e.data.pairwren !== 'string') return;
    e.stopImmediatePropagation(); // not meant for the page
    if (e.data.pairwren === 'point') point();
    if (e.data.pairwren === 'stop') stop();
    if (e.data.pairwren === 'scroll') scrollTo({ top: e.data.y, behavior: 'instant' });
  }, true);
})
