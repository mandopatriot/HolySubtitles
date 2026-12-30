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
  'a check by the voice alone shows what was found, and the rest on a click'() {
    for (const [note, short] of [
      ["its timing couldn't be checked by the voice alone (no place stands out, and 3 of 12 windows were lost); the video has no English audio, so the words can't be compared", "Its timing couldn't be checked by the voice alone"],
      ["its lines are mostly in step with the voice, but a part of them can still be off; Whisper doesn't know the subtitle's language (ga), so the words can't be compared", 'Its lines are mostly in step with the voice, but a part of them can still be off'],
    ]) {
      const p = open('status', '', { whisperStatus: status({ syncs: [{ at: now, title_id: 7, file: 'Film.ga.srt', language: 'ga', outcome: 'left alone', note }] }) });
      eq(p.$('syncs').querySelector('summary').textContent, short, 'in short');
      eq(p.$('syncs').querySelector('.more').textContent, note, 'in full');
    }
  },
  'a subtitle written again reads like the other outcomes'() {
    const x = { at: now, title_id: 7, file: 'Film.mkv', language: 'en', outcome: 'written again' };
    const p = open('status', '', { whisperStatus: status({ syncs: [x] }) });
    const pill = p.$('syncs').querySelector('.pill');
    eq(pill.textContent + '/' + pill.className, 'Written again/pill info', 'its outcome');
  },
  'the refresh list tells an HD copy from a 4K one'() {
    const says = (file, version) => {
      const one = { key: '700.json', subtitle_id: 700, title_id: 7, file, version, language: 'en', kind: 'site', score: 30, sure: 'high', at: now };
      const li = open('status', '', { whisperStatus: status({ refresh: [one] }) }).$('refresh').querySelector('li');
      return li.querySelector('.go').textContent + ' / ' + li.querySelector('.meta').kids[0].textContent;
    };
    const film = 'Night Ferry (2023)';
    for (const [file, want] of [
      [film + ' - [Bluray-1080p][AC3 5.1][x264]-GRP.en.srt', film + ' / 1080p'],
      [film + ' {tmdb-1} [WEBDL-2160p Proper][HDR10][h265]-GRP.en.srt', film + ' / 2160p'],
      [film + ' [DVD 576I].en.srt', film + ' / 576i'],
      [film + ' [4K][x265].en.srt', film + ' / 4K'],
      [film + ' [UHD Remux].en.srt', film + ' / 4K'],
      [film + ' [UHD BluRay 1080p][x265].en.srt', film + ' / 1080p'],
      [film + ' [UHD BluRay 2160p].en.srt', film + ' / 2160p'],
      [film + ' 2160p [x265].en.srt', film + ' 2160p / en'], // in the name already
      [film + " {tmdb-1} {edition-Director's Cut} [Bluray-1080p][x264]-GRP.en.srt", film + " · Director's Cut / 1080p"],
      [film + ' [Bluray-1080p] {edition-Extended}-GRP.en.srt', film + ' · Extended / 1080p'],
      [film + ' - {edition-Extended} [Bluray-1080p]-GRP.en.srt', film + ' · Extended / 1080p'],
      [film + ' - Unrated [Bluray-1080p]-GRP.en.srt', film + ' · Unrated / 1080p'],
      [film + ' - 2160p.en.srt', film + ' - 2160p.en.srt / en'],
      [film + ' [AC3 5.1][x264].en.srt', film + ' / en'],
      ['Film.en.srt', 'Film.en.srt / en'],
      ['Room 1080 [x264].en.srt', 'Room 1080 / en'],
    ]) eq(says(file), want, file);
    eq(says(film + ' [Bluray-2160p].en.srt', 'Extended'), film + ' / Extended, 2160p', 'with its Version');
    eq(says(film + ' [Bluray-2160p].en.srt', '4K 2160p'), film + ' / 4K 2160p', 'with the size in its name');
    eq(says('Film.en.srt', '4K'), 'Film.en.srt / 4K', 'the Version alone');
    const cut = film + ' {edition-Director’s Cut} [Bluray-1080p].en.srt';
    eq(says(cut, "Directors Cut"), film + ' · Director’s Cut / 1080p', 'its Version is the cut in its name');
    eq(says(cut, 'Cut'), film + ' · Director’s Cut / Cut, 1080p', 'another Version');
    eq(says(film + ' {edition-Extended} [Bluray-1080p].en.srt', '4K'), film + ' · Extended / 4K, 1080p', 'a cut and a Version');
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
  'a check by the voice says so, and nothing about timings or colours'() {
    const p = open('status', '', { whisperStatus: status() }), box = p.doc.createElement('div');
    const rep = { language: 'en', outcome: 'synced', by_voice: true, fix: { offset_ms: 2500 }, duration_ms: 7200000, heard_ms: 1440000, fit: { other_version: 'why' }, score: { sure: 'none', why: 'why' },
      windows: [{ start_ms: 0, end_ms: 90000, state: 'voice' }, { start_ms: 90000, end_ms: 180000, state: 'no voice' }, { start_ms: 180000, end_ms: 270000, state: 'lost' }] };
    p.win.whisperRenderReport(rep, box);
    eq(box.querySelectorAll('p').map(x => x.textContent).slice(1).join('|'), 'Heard 24 of 120 minutes. Checked by when somebody speaks, because its words can’t be compared with what was heard. ' +
      'Grey shows the pieces heard, light grey those with too little speech or no answer.', 'under the timeline');
    eq(box.querySelector('.report-head').textContent, 'Subtitleen · synced · Shift +2.5 s', 'its head');
    eq(box.querySelectorAll('title').map(x => x.textContent).join('|'), '0:00–1:30: somebody speaks|1:30–3:00: too little speech to count|3:00–4:30: lost', 'the pieces');
    eq(box.querySelectorAll('.tl-win').map(x => x.className).join(), 'tl-win tl-none,tl-win tl-other,tl-win tl-other', 'their greys');
  },
  'a fix by the voice names no colours or numbers of the words'() {
    const p = open('status', '', { whisperStatus: status() }), box = p.doc.createElement('div');
    const rep = { outcome: 'synced', timing: 'phrases', fix: { offset_ms: 2500 }, duration_ms: 6000000, heard_ms: 1080000, fit: { other_version: 'why' }, confidence: { usable: 1, agreeing: 1, need_agreeing: 4, need_share: 0.6, fit_after: 0.2, need_fit_after: 0.75, spread_ms: 0 },
      windows: [{ start_ms: 0, end_ms: 90000, state: 'no match' }] };
    const says = () => { p.win.whisperRenderReport(rep, box); return box.querySelectorAll('p').map(x => x.textContent).join('|'); };
    eq(says(), 'Heard 18 of 100 minutes. The fix goes by when somebody speaks, not by the words, so no piece has a colour.', 'no line matched');
    rep.windows.push({ start_ms: 90000, end_ms: 180000, state: 'measured', err_ms: 200, agrees: true });
    eq(says().includes('Colours show how far each line still is') && says().includes('Phrase timings:') && !says().includes('sync needs'), true, 'a piece is measured: ' + says());
  },
  'a report by words, also an older one, reads as before'() {
    const p = open('status', '', { whisperStatus: status() }), box = p.doc.createElement('div');
    const rep = { language: 'en', outcome: 'left alone', timing: 'words', duration_ms: 6000000, heard_ms: 1080000, lines_measured: 100, lines_in_300: 50, lines_in_1000: 90,
      confidence: { usable: 3, agreeing: 2, need_agreeing: 4, need_share: 0.6, fit_after: 0.5, need_fit_after: 0.75, spread_ms: 40 }, fit: { other_version: 'why' },
      windows: [{ start_ms: 0, end_ms: 90000, state: 'no match' }, { start_ms: 90000, end_ms: 180000, state: 'language' }] };
    const says = () => { p.win.whisperRenderReport(rep, box); return box.querySelectorAll('p').map(x => x.textContent).join('|'); };
    const numbers = '|100 lines measured: 50% within 0.3 s, 90% within 1 s.', legend = ': within 0.3 s, within 1 s, or more; grey where nothing was measured.';
    eq(says(), 'Heard 18 of 100 minutes. Colours show how far each line is from the audio' + legend + '|2 of 3 usable windows agree (sync needs 4 and 60%) · 50% of matched lines fit (needs 75%) · spread 40 ms' + numbers, 'left alone');
    eq(box.querySelector('.report-head').textContent, 'Subtitleen · left alone · No fix · word timings', 'its head');
    eq(box.querySelectorAll('title').map(x => x.textContent).join('|'), '0:00–1:30: no line matched|1:30–3:00: not in the language', 'the pieces');
    Object.assign(rep, { fix: { offset_ms: 2500 }, fit: { judged: true } });
    eq(says(), 'Heard 18 of 100 minutes. Colours show how far each line still is from the audio after the fix' + legend + '|2 of 3 usable windows agree (sync needs 4 and 60%) · 50% of matched lines fit the fix (needs 75%) · spread 40 ms' + numbers, 'fixed by the words');
  },
  'an odd speed is said in words, a frame rate as before'() {
    const fix = to => ({ offset_ms: -3600, from_fps: to === 23.976 ? 25 : 100, to_fps: to });
    for (const [to, words, both] of [[109.6, 'ran 9.6 % too slowly'], [88, 'ran 12.0 % too fast'], [23.976, '25 → 23.976 fps', '25 → 23.976fps']]) {
      const p = open('status', '', { whisperStatus: status({ syncs: [Object.assign({ at: now, title_id: 7, file: 'Film.en.srt', language: 'en', outcome: 'would sync' }, fix(to))] }) });
      const row = p.$('syncs').textContent;
      eq(row.includes(words) || !!both && row.replace(/\s+/g, '') .includes(both.replace(/\s+/g, '')), true, 'the list: ' + row);
      const box = p.doc.createElement('div');
      p.win.whisperRenderReport({ language: 'en', outcome: 'would sync', timing: 'words', duration_ms: 6000000, heard_ms: 1080000, fix: fix(to) }, box);
      eq(box.querySelector('.report-head').textContent, 'Subtitleen · would sync · Shift −3.6 s, ' + words + ' · word timings', 'the report');
    }
  },
  'a line in Hebrew or Arabic is laid out its own way in a report'() {
    const p = open('status', '', { whisperStatus: status() }), box = p.doc.createElement('div');
    p.win.whisperRenderReport({ duration_ms: 60000, unsent: { why: 'part unheard', ms: -3000 }, note: 'no sync (x): because' }, box);
    eq(box.textContent.includes('A shift of −3.0 s was found but not sent, as part of the video couldn’t be heard.'), true, box.textContent);
    p.win.whisperRenderReport({ duration_ms: 60000, unsent: { why: 'shared file', ms: 2500 }, note: 'only reported, as x' }, box);
    eq(box.textContent.includes('A shift of +2.5 s was found but not sent, as another video, maybe of another cut, has the same subtitle file.'), true, box.textContent);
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
