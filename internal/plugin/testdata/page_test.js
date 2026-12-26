'use strict';
// Runs the plugin pages' own scripts on a small stand-in for a browser, for
// what a test of their text can't tell: which button has the keyboard, what
// a list shows after an update. Run by TestPagesInNode, or by hand:
//
//   node internal/plugin/testdata/page_test.js
const fs = require('fs'), path = require('path'), vm = require('vm');
const dir = path.join(__dirname, '..', 'page');

class Node {
  constructor(tag, doc) { this.tag = tag; this.doc = doc; this.kids = []; this.attrs = {}; this.on = {}; this.style = {}; this.parent = null; this.scrolled = 0; }
  get firstChild() { return this.kids[0] || null; }
  get isConnected() { let n = this; while (n.parent) n = n.parent; return n === this.doc.root; }
  get textContent() { return this.tag === '#text' ? this.text : this.kids.map(k => k.textContent).join(''); }
  set textContent(s) { while (this.kids.length) this.removeChild(this.kids[0]); if (s !== '') this.appendChild(this.doc.createTextNode(s)); }
  get className() { return this.attrs.class || ''; }
  set className(c) { this.attrs.class = c; }
  get classList() { return { remove() {}, add() {} }; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  appendChild(k) { k.parent = this; this.kids.push(k); if (k.tag === 'script') this.doc.asked.push(k); return k; }
  removeChild(k) {
    // A removed element that had the keyboard gives it back to the page.
    for (let n = this.doc.activeElement; n; n = n.parent) if (n === k) { this.doc.activeElement = this.doc.body; break; }
    this.kids.splice(this.kids.indexOf(k), 1); k.parent = null; return k;
  }
  remove() { if (this.parent) this.parent.removeChild(this); }
  addEventListener(e, f) { (this.on[e] = this.on[e] || []).push(f); }
  fire(e) { (this.on[e] || []).forEach(f => f({})); }
  click() { if (!this.disabled) this.fire('click'); }
  canFocus() { return ['button', 'summary', 'a', 'input'].includes(this.tag) ? !this.disabled : 'tabindex' in this.attrs; }
  focus() { if (this.isConnected && this.canFocus()) this.doc.activeElement = this; }
  scrollIntoView() { this.scrolled++; }
  all() { return this.kids.flatMap(k => [k, ...k.all()]); }
  is(sel) {
    return sel.split(',').some(s => {
      s = s.trim();
      const a = /^\[([\w-]+)(?:="(.*)")?\]$/.exec(s);
      if (a) return a[1] in this.attrs && (a[2] === undefined || this.attrs[a[1]] === a[2]);
      return s[0] === '.' ? this.className.split(' ').includes(s.slice(1)) : this.tag === s;
    });
  }
  querySelectorAll(sel) { return this.all().filter(n => n.is(sel)); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

// open is one page as HolyArrs shows it: its HTML, then its scripts.
function open(name, search, before) {
  const doc = { asked: [], visibilityState: 'visible', on: {}, addEventListener() {} };
  doc.createElement = t => new Node(t, doc);
  doc.createElementNS = (ns, t) => new Node(t, doc);
  doc.createTextNode = s => { const n = new Node('#text', doc); n.text = String(s); return n; };
  doc.root = new Node('#root', doc);
  let at = doc.root;
  const html = fs.readFileSync(path.join(dir, name + '.html'), 'utf8');
  for (const m of html.matchAll(/<!--.*?-->|<!doctype.*?>|<(\/?)([a-z0-9]+)((?:\s+[\w-]+(?:="[^"]*")?)*)\s*>|([^<]+)/gs)) {
    if (!m[2] && !m[4]) continue; // a comment or the doctype
    if (m[4]) { if (m[4].trim()) at.appendChild(doc.createTextNode(m[4])); continue; }
    if (m[1]) { at = at.parent; continue; }
    const n = doc.createElement(m[2]);
    for (const a of m[3].matchAll(/([\w-]+)(?:="([^"]*)")?/g)) n.attrs[a[1]] = a[2] || '';
    n.hidden = 'hidden' in n.attrs;
    at.appendChild(n);
    if (!['meta', 'link', 'br', 'input'].includes(m[2])) at = n;
  }
  doc.asked = [];
  doc.documentElement = doc.querySelector = null;
  doc.querySelector = s => doc.root.querySelector(s);
  doc.querySelectorAll = s => doc.root.querySelectorAll(s);
  doc.getElementById = id => doc.root.all().find(n => n.attrs.id === id) || null;
  doc.documentElement = doc.querySelector('html');
  doc.body = doc.activeElement = doc.querySelector('body');
  const timers = [], win = { addEventListener() {}, parent: { postMessage() {} } };
  Object.assign(win, before);
  const ctx = vm.createContext({ window: win, document: doc, location: { search: search || '', hash: '', reload() {} }, console,
    setTimeout: f => timers.push(f), Date, Intl, Math });
  for (const s of ['report', name]) vm.runInContext(fs.readFileSync(path.join(dir, s + '.js'), 'utf8'), ctx, { filename: s + '.js' });
  return {
    win, doc, $: doc.getElementById,
    key: () => doc.activeElement.getAttribute('data-key'),
    // tick lets the 15 seconds pass and gives the ask it makes.
    tick() { const n = doc.asked.length; timers.splice(0).forEach(f => f()); return doc.asked[n]; },
  };
}

const now = 1800000000;
const status = more => Object.assign({ now, server: { state: 'up' }, queue: {}, settings: {}, syncs: [], makes: [], refresh: [], data: { total: 0, parts: [] } }, more);
const eq = (got, want, what) => { if (got !== want) throw new Error(`${what}: ${JSON.stringify(got)}, want ${JSON.stringify(want)}`); };

const tests = {
  'the keyboard stays on its row when the list is updated'() {
    const row = (at, more) => Object.assign({ at, title_id: 7, file: 'Film.en.srt', language: 'en', outcome: 'left alone' }, more);
    const one = { key: '700.json', subtitle_id: 700, title_id: 7, file: 'Film.en.srt', language: 'en', kind: 'site', score: 30, sure: 'high', at: now };
    const d = status({ syncs: [row(now - 60), row(now - 600), row(now - 9000)], refresh: [one] });
    const p = open('status', '', { whisperStatus: d });
    for (const [list, nth] of [['syncs', 0], ['syncs', 2], ['refresh', 0]]) {
      const go = () => p.$(list).querySelectorAll('.go')[nth];
      go().focus();
      p.win.whisperStatusArrived(d);
      eq(p.doc.activeElement === go(), true, `name ${nth} of ${list} has the keyboard again`);
    }
  },
  'a whole number of minutes reads without a gap before the full stop'() {
    const p = open('status', '', { whisperStatus: status({ server: { state: 'away', since: now - 300 } }) });
    eq(p.$('server-detail').textContent.split('.')[0], 'Unreachable for 5 min', 'away');
    p.win.whisperStatusArrived(status({ server: { state: 'away', name: true, since: now - 300 } }));
    eq(p.$('server-detail').textContent.split('.')[0], 'HolyArrs lets no plugin reach an IP address or localhost', 'an address without a name');
    p.win.whisperStatusArrived(status({ server: { state: 'busy', until: now + 90 } }));
    eq(p.$('server-detail').textContent.includes('pause for 1 min 30 s more.'), true, 'busy');
  },
  'every state the server can be in has its words'() {
    const p = open('status', '', { whisperStatus: status() });
    for (const state of ['up', 'busy', 'away', 'silent', 'unset', 'bad']) {
      p.win.whisperStatusArrived(status({ server: { state, since: now - 5, until: now + 5 } }));
      eq(p.$('server-state').textContent !== 'Unknown' && p.$('server-detail').textContent !== '', true, state);
    }
  },
  'a subtitle written again reads like the other outcomes'() {
    const x = { at: now, title_id: 7, file: 'Film.mkv', language: 'en', outcome: 'written again' };
    const p = open('status', '', { whisperStatus: status({ syncs: [x] }) });
    const pill = p.$('syncs').querySelector('.pill');
    eq(pill.textContent + '/' + pill.className, 'Written again/pill info', 'its outcome');
  },
  'a refresh shows its answer, and the keyboard goes to it'() {
    const one = { key: '700.json', subtitle_id: 700, title_id: 7, file: 'Film.en.srt', language: 'en', kind: 'site', score: 30, sure: 'high', at: now, action: 'turn down' };
    const p = open('status', '', { whisperStatus: status({ refresh: [one] }) });
    const button = k => p.doc.querySelector(`[data-key="${k}/700"]`), said = p.$('refresh-answer');
    const press = () => { button('act').focus(); button('act').click(); eq(p.key(), 'yes/700', 'the keyboard is on Yes'); button('yes').click(); };
    press();
    eq(p.doc.asked.pop().attrs.src, 'refresh-700.js', 'Yes asks for');
    p.win.whisperRefreshAnswer({ key: '700', state: 'done', text: 'Turned down.' });
    eq([said.textContent, said.hidden, said.scrolled].join(), 'Turned down.,false,1', 'the answer, shown and scrolled to');
    eq(p.doc.activeElement === said, true, 'the keyboard is on the answer');
    // Someone who moved on meanwhile keeps their place.
    press();
    p.$('refresh').querySelector('.go').focus();
    p.win.whisperRefreshAnswer({ key: '700', state: 'refused', text: 'Already turned down.' });
    eq(p.key(), 'name/refresh/700.json', 'the keyboard stays');
  },
  'the page says when the plugin stops answering, and when it is back'() {
    const p = open('status', '', { whisperStatus: status() });
    const says = () => p.$('updated').textContent;
    eq(says().startsWith('Updated '), true, 'at first');
    const first = says();
    let ask = p.tick();
    eq(ask.attrs.src, 'status-data.js', 'after 15 s it asks for');
    ask.fire('error');
    eq(says(), 'The plugin doesn’t answer. ' + first, 'with no answer');
    p.tick().fire('error');
    eq(says(), 'The plugin doesn’t answer. ' + first, 'with no answer again');
    ask = p.tick();
    p.win.whisperStatusArrived(status());
    ask.fire('load');
    eq(says(), first, 'once it is back');
  },
  'an empty refresh list promises nothing about subtitles without a score'() {
    const p = open('status', '', { whisperStatus: status() });
    const says = p.$('refresh').textContent;
    eq(says.startsWith('None: no score so far is under 70.') && says.includes('no score'), true, says);
  },
  'a written report shows where the video is damaged'() {
    const p = open('status', '', { whisperStatus: status() }), box = p.doc.createElement('div');
    const rep = { duration_ms: 180000, chunks: [{ start_ms: 0, end_ms: 90000, unread: [[60000, 90000]] }, { start_ms: 90000, end_ms: 180000 }], damage: 'The video is damaged from 1:00 to 1:30.' };
    p.win.whisperRenderWriteReport(rep, box);
    eq(box.querySelectorAll('.fail').length, 1, 'marks on the timeline');
    eq(box.textContent.includes(rep.damage), true, 'the sentence');
    p.win.whisperRenderWriteReport({ duration_ms: 180000, chunks: [{ start_ms: 0, end_ms: 180000 }] }, box);
    eq(box.querySelectorAll('.fail').length, 0, 'marks without damage');
  },
  'a line in Hebrew or Arabic is laid out its own way in a report'() {
    const p = open('status', '', { whisperStatus: status() }), box = p.doc.createElement('div');
    p.win.whisperRenderReport({ duration_ms: 60000, lines: [{ at_ms: 1000, err_ms: 1200, text: 'שלום, מה שלומך?' }] }, box);
    p.win.whisperRenderWriteReport({ duration_ms: 60000, spots: [{ at_ms: 1000, kind: 'lowercase', text: 'שלום, מה שלומך?' }] }, box.appendChild(p.doc.createElement('div')));
    const quotes = box.querySelectorAll('.quote');
    eq(quotes.map(q => q.getAttribute('dir')).join(), 'auto,auto', 'direction');
  },
};

let bad = 0;
for (const [name, f] of Object.entries(tests)) {
  try { f(); } catch (e) { bad++; console.log(`${name}: ${e.message}`); }
}
process.exit(bad ? 1 : 0);
