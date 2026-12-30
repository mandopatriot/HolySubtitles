(function () {
  'use strict';
  // Draws a sync report (see report.go): a timeline of the windows heard
  // against the video, the fix and its breaks, the lines still early or
  // late, and the numbers the sync decided by. Shared by the status page and
  // the title menu's page. Text goes in with textContent only.
  var SVG = 'http://www.w3.org/2000/svg';

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined && text !== null) e.textContent = String(text);
    return e;
  }
  function svg(tag, attrs, cls) {
    var e = document.createElementNS(SVG, tag);
    Object.keys(attrs).forEach(function (k) { e.setAttribute(k, String(attrs[k])); });
    if (cls) e.setAttribute('class', cls);
    return e;
  }
  function num(x) { return typeof x === 'number' && isFinite(x) ? x : 0; }
  function clock(ms) {
    var s = Math.max(0, Math.round(num(ms) / 1000)), h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, r = s % 60;
    var mm = h ? (m < 10 ? '0' : '') + m : String(m);
    return (h ? h + ':' : '') + mm + ':' + (r < 10 ? '0' : '') + r;
  }
  function secs(ms) { return (Math.round(Math.abs(num(ms)) / 100) / 10).toFixed(1) + ' s'; }
  function signed(ms) { return (num(ms) >= 0 ? '+' : '−') + secs(ms); }
  function pct(x) { return Math.round(num(x) * 100) + '%'; }
  function has(x) { return typeof x === 'number' && isFinite(x); }
  // atFix is where the fix puts a subtitle time in the video, as fixedAt in
  // report.go: the break by the line's own time, then the frame rate, then
  // the shift.
  function atFix(f, ms) {
    var off = num(f.offset_ms);
    (f.breaks || []).forEach(function (b) { if (ms >= num(b.from_ms)) off = num(b.offset_ms); });
    if (f.from_fps && f.to_fps) ms = Math.round(ms * f.from_fps / f.to_fps);
    return ms + off;
  }
  // Error colours: as on the timeline's legend.
  function errClass(ms) { var a = Math.abs(num(ms)); return a <= 300 ? 'ok' : a <= 1000 ? 'wait' : 'fail'; }
  function offWords(ms) {
    // Positive: the line starts before the speech, so it is early.
    return num(ms) > 0 ? secs(ms) + ' early' : secs(ms) + ' late';
  }
  // timingFix spells "word timings" and "phrase timings" right in notes
  // saved before 2.1, which said "words timings".
  function timingFix(s) { return String(s).replace(/\b(word|phrase)s timings\b/g, '$1 timings'); }
  // quoted puts a subtitle line in quotes, without the line's own outer
  // quotes first, so “"Is the tide out” reads “Is the tide out”.
  // Its direction is its own text's: in Hebrew or Arabic the line's full stop
  // is on the left.
  function quoted(text) {
    var q = el('span', 'muted quote', '“' + String(text).replace(/^\s*["“”„]+|["“”]+\s*$/g, '') + '”');
    q.setAttribute('dir', 'auto');
    return q;
  }
  // compactName shortens a long file name when the plugin has no better
  // name for it: "Night Ferry (2023) - S01E01 - Slipway
  // [WEBRip-1080p][AAC 5.1][x265]-GRP.en.hi.srt" reads "Night Ferry
  // (2023) · S01E01 · Slipway". A name it can't read stays as it is.
  function compactName(file) {
    var s = String(file || '');
    var t = s.replace(/(\.(forced|hi|sdh|cc))*(\.[a-z]{2,3}(-[A-Za-z0-9]{2,8})?)?(\.(forced|hi|sdh|cc))*\.(srt|ass|ssa|vtt|sub)$/i, '')
      .replace(/\.(mkv|mp4|m4v|avi|webm|ts|mov)$/i, '');
    if (!/[\[{]/.test(t)) return s;
    // A release group ("-GRP") goes only where it follows a tag, so a
    // title with a hyphen of its own keeps it. The cut HolyArrs writes as
    // {edition-Director's Cut} is the one tag that stays.
    t = t.replace(/([\]}])-[A-Za-z0-9.]+$/, '$1').replace(/(\s+-)?\s*\{edition-([^{}]+)\}/i, ' - $2').replace(/\s*(\[[^\]]*\]|\{[^}]*\})/g, '').replace(/\s+-\s*$/, '').trim();
    return t ? t.split(' - ').join(' · ') : s;
  }
  window.whisperCompactName = compactName;
  // whisperCopy tells the copies of a film apart in a row's small line: by
  // HolyArrs's name for its Version, when the title has several, and by the
  // picture's size, unless the row's name says it already.
  window.whisperCopy = function (version, file) {
    var q = window.whisperQuality(file);
    version = typeof version === 'string' ? version : '';
    var name = (compactName(file) + ' ').replace(/['’]/g, '').toLowerCase();
    if (version && name.indexOf(' · ' + version.replace(/['’]/g, '').toLowerCase() + ' ') >= 0) version = '';
    return [version, (name + version).toLowerCase().indexOf(q.toLowerCase()) < 0 ? q : ''].filter(Boolean).join(', ');
  };
  // whisperQuality is the picture's size in a file name, which compactName
  // leaves out: an HD and a 4K copy of a film would read the same. The number
  // goes first: "UHD BluRay 1080p" is an HD copy made from a 4K disc.
  window.whisperQuality = function (file) {
    var m = /(?:^|[^a-z0-9])((?:480|576|720|1080|2160|4320)[ip])(?![a-z0-9])/i.exec(String(file || ''));
    return m ? m[1].toLowerCase() : /(^|[^a-z0-9])(4k|uhd)(?![a-z0-9])/i.test(String(file || '')) ? '4K' : '';
  };
  window.whisperTimingFix = timingFix;
  // whisperUnsentWords says which fix a check held back, and why.
  window.whisperUnsentWords = function (u) {
    if (!u || typeof u !== 'object') return '';
    var why = { 'part unheard': 'as part of the video couldn’t be heard', 'end unheard': 'as too little of the end of this short video was heard',
      'shared file': 'as another video, maybe of another cut, has the same subtitle file',
      'odd end': 'as that would move the first or last lines away from their speech',
      'break unsure': 'as the place where they change couldn’t be confirmed' }[u.why];
    if (!why) return '';
    var ms = Number(u.ms) || 0, s = (ms < 0 ? '−' : '+') + (Math.abs(ms) / 1000).toFixed(1) + ' s';
    return (u.speed ? 'Another speed and a shift of ' + (u.parts ? 'up to ' : '') + s + ' were' : u.parts ? 'Shifts of up to ' + s + ' were' : 'A shift of ' + s + ' was') + ' found but not sent, ' + why;
  };
  // plainReason is a note's reason in words, without the numbers (as on
  // the status page).
  function plainReason(note) {
    var s = timingFix(note).replace(/^no sync \((?:[^()]|\([^()]*\))*\): /, '');
    var cut = s.indexOf('; ');
    if (cut > 0) s = s.slice(0, cut);
    s = s.replace(/ \((?:[^()]|\([^()]*\))*\)/g, '');
    return s.charAt(0).toUpperCase() + s.slice(1);
  }
  var stateWords = { measured: 'measured', 'no match': 'no line matched', language: 'not in the language', lost: 'lost',
    voice: 'somebody speaks', 'no voice': 'too little speech to count' };

  // speedWords says how a subtitle ran that fix f puts right, or '' when its
  // speed wasn't odd: as speedWords in oddspeed.go.
  function speedWords(f) {
    if (f.from_fps !== 100 || !f.to_fps) return '';
    var p = f.to_fps - 100;
    return 'ran ' + Math.abs(p).toFixed(1) + ' % too ' + (p < 0 ? 'fast' : 'slowly');
  }
  window.whisperSpeedWords = speedWords;
  function fixWords(rep) {
    var f = rep.fix;
    if (!f) return 'No fix';
    var bits = ['Shift ' + signed(f.offset_ms)];
    if (f.from_fps && f.to_fps) bits.push(speedWords(f) || f.from_fps + ' → ' + f.to_fps + ' fps');
    if (f.breaks && f.breaks.length) bits.push(f.breaks.length + (f.breaks.length === 1 ? ' break' : ' breaks'));
    return bits.join(', ');
  }

  function timeline(rep) {
    var wins = rep.windows || [], dur = num(rep.duration_ms);
    wins.forEach(function (w) { dur = Math.max(dur, num(w.end_ms)); });
    if (dur <= 0) dur = 1;
    var x = function (ms) { return Math.max(0, Math.min(1000, num(ms) / dur * 1000)); };
    var s = svg('svg', { viewBox: '0 0 1000 64', preserveAspectRatio: 'none', role: 'img' }, 'tl');
    s.setAttribute('aria-label', rep.by_voice ? 'Pieces heard along the video' : 'Windows heard along the video, coloured by how far the subtitle is from the speech there');
    s.appendChild(svg('rect', { x: 0, y: 22, width: 1000, height: 6, rx: 3 }, 'tl-base'));
    wins.forEach(function (w) {
      var cls = w.state === 'measured' ? errClass(w.err_ms) : w.state === 'no match' || w.state === 'voice' ? 'tl-none' : 'tl-other';
      var r = svg('rect', { x: x(w.start_ms), y: 14, width: Math.max(3, x(w.end_ms) - x(w.start_ms)), height: 22, rx: 2 }, 'tl-win ' + cls);
      var t = svg('title', {});
      t.textContent = clock(w.start_ms) + '–' + clock(w.end_ms) + ': ' +
        (w.state === 'measured' ? offWords(w.err_ms) + (w.agrees ? '' : ', disagrees with the others') : stateWords[w.state] || w.state);
      r.appendChild(t);
      s.appendChild(r);
    });
    var f = rep.fix;
    (f && f.breaks || []).forEach(function (b) {
      var bx = x(atFix(f, num(b.from_ms)));
      s.appendChild(svg('line', { x1: bx, x2: bx, y1: 6, y2: 44 }, 'tl-break'));
    });
    (rep.lines || []).forEach(function (l) {
      var c = svg('circle', { cx: x(l.at_ms), cy: 52, r: 3 }, 'tl-spot ' + errClass(l.err_ms));
      var t = svg('title', {});
      t.textContent = clock(l.at_ms) + ': ' + offWords(l.err_ms);
      c.appendChild(t);
      s.appendChild(c);
    });
    return s;
  }

  function spots(rep) {
    var out = [];
    (rep.lines || []).forEach(function (l) {
      out.push({ at: num(l.at_ms), cls: errClass(l.err_ms), what: 'line starts ' + offWords(l.err_ms), text: l.text || '' });
    });
    (rep.windows || []).forEach(function (w, i) {
      if (w.state === 'measured' && Math.abs(num(w.err_ms)) > 1000) {
        out.push({ at: num(w.start_ms), cls: 'fail', what: 'window ' + (i + 1) + ' still ' + offWords(w.err_ms), text: '' });
      }
    });
    (rep.fix && rep.fix.breaks || []).forEach(function (b, i) {
      out.push({ at: atFix(rep.fix, num(b.from_ms)), cls: 'info', what: 'break ' + (i + 1) + ': shift becomes ' + signed(b.offset_ms), text: '' });
    });
    out.sort(function (a, b) { return a.at - b.at; });
    return out;
  }

  var writeKinds = {
    lowercase: { cls: 'wait', words: function (s) { return s.lines + ' lines in a row with no capital or punctuation'; } },
    'run-on': { cls: 'fail', words: function () { return 'two lines run together (a pause over 2 s inside one line)'; } },
    stretched: { cls: 'wait', words: function () { return 'a word held over 2 s (text over a silence?)'; } },
    'ref-run-on': { cls: 'fail', words: function () { return 'lines the person’s subtitle keeps apart, run together'; } },
    dropout: { cls: 'fail', words: function () { return 'dialogue missing: 30 s where the person’s subtitle has 4+ lines and this one a quarter as many'; } },
    notes: { cls: 'wait', words: function () { return 'music notes over speech'; } }
  };

  // scoreBlock shows a report's fit score, how sure it is, and what took
  // points off, biggest first.
  function scoreBlock(sc) {
    var box = el('div', 'score');
    if (!sc || typeof sc !== 'object') return box;
    if (sc.sure === 'none') { box.appendChild(el('p', 'small muted', 'No fit score: ' + (sc.why || 'not enough to judge') + '.')); return box; }
    var s = num(sc.score), p = el('p', 'small');
    p.appendChild(el('span', 'pill ' + (s >= 80 ? 'ok' : s >= 50 ? 'wait' : 'fail'), s + ' / 100'));
    p.appendChild(document.createTextNode(' Fit to the audio' + (sc.sure === 'high' ? '' : ' (check again: judged on few windows)') + (sc.why && s < 100 ? '. Most points off: ' + sc.why + '.' : '.')));
    box.appendChild(p);
    var parts = (sc.parts || []).filter(function (x) { return num(x.points) >= 0.5; });
    if (parts.length) {
      var d = el('details', 'note');
      d.appendChild(el('summary', '', 'Points taken off'));
      var ul = el('ul', 'list spots');
      parts.forEach(function (x) {
        var li = el('li');
        li.appendChild(el('span', 'num', '−' + Math.round(num(x.points))));
        li.appendChild(el('span', '', x.why || x.part));
        ul.appendChild(li);
      });
      d.appendChild(ul);
      box.appendChild(d);
    }
    return box;
  }

  // whisperRenderWriteReport fills box with a written subtitle's report;
  // rep null says there is none.
  window.whisperRenderWriteReport = function (rep, box) {
    while (box.firstChild) box.removeChild(box.firstChild);
    if (!rep || typeof rep !== 'object') {
      box.appendChild(el('p', 'muted', 'No report is kept for this subtitle: it was written before reports were kept, or it is older than the newest 2,000 of its kind.'));
      return;
    }
    var head = el('div', 'report-head');
    var wname = el('b', '', rep.label || compactName(rep.file) || 'Video');
    if (rep.file) wname.title = rep.file;
    head.appendChild(wname);
    head.appendChild(el('span', 'muted small', [rep.language, 'written from the audio', num(rep.lines) + ' lines'].filter(Boolean).join(' · ')));
    box.appendChild(head);
    box.appendChild(scoreBlock(rep.score));
    var dur = num(rep.duration_ms);
    (rep.chunks || []).forEach(function (c) { dur = Math.max(dur, num(c.end_ms)); });
    if (dur <= 0) dur = 1;
    var x = function (ms) { return Math.max(0, Math.min(1000, num(ms) / dur * 1000)); };
    var s = svg('svg', { viewBox: '0 0 1000 64', preserveAspectRatio: 'none', role: 'img' }, 'tl');
    s.setAttribute('aria-label', 'Pieces heard along the video, with the spots worth reading');
    s.appendChild(svg('rect', { x: 0, y: 22, width: 1000, height: 6, rx: 3 }, 'tl-base'));
    (rep.chunks || []).forEach(function (c) {
      var left = num(c.dropped) + num(c.fillers);
      var r = svg('rect', { x: x(c.start_ms), y: 14, width: Math.max(2, x(c.end_ms) - x(c.start_ms) - 1), height: 22, rx: 2 }, 'tl-win ' + (left ? 'tl-none' : 'tl-other'));
      var t = svg('title', {});
      t.textContent = clock(c.start_ms) + '–' + clock(c.end_ms) + (left ? ': ' + left + ' left out' : '');
      r.appendChild(t);
      s.appendChild(r);
      (c.unread || []).forEach(function (u) {
        s.appendChild(svg('rect', { x: x(u[0]), y: 14, width: Math.max(2, x(u[1]) - x(u[0])), height: 22, rx: 2 }, 'tl-win fail'));
      });
    });
    (rep.spots || []).forEach(function (sp) {
      var k = writeKinds[sp.kind] || { cls: 'info', words: function () { return sp.kind; } };
      var c = svg('circle', { cx: x(sp.at_ms), cy: 52, r: 3 }, 'tl-spot ' + k.cls);
      var t = svg('title', {});
      t.textContent = clock(sp.at_ms) + ': ' + k.words(sp);
      c.appendChild(t);
      s.appendChild(c);
    });
    box.appendChild(s);
    if (rep.damage) box.appendChild(el('p', 'small', rep.damage));
    var n = rep.counts || {};
    box.appendChild(el('p', 'small', num(n.lowercase) + ' lowercase streams · ' + num(n['run-on']) + ' lines run together · ' + num(n.stretched) + ' words held over 2 s'));
    var ref = rep.reference;
    if (ref && typeof ref === 'object') {
      box.appendChild(el('p', 'small', 'Compared with ' + (ref.file || 'a subtitle a person made') + ' (' + (ref.language || '?') + ', ' + num(ref.lines) + ' lines): ' +
        num(ref.run_ons) + ' lines run together, ' + ((ref.dropouts || []).length) + ' windows with dialogue missing, ' + num(ref.notes_on_spoken) + ' notes over speech.'));
    } else {
      box.appendChild(el('p', 'small muted', 'Dropped dialogue can’t be judged without a subtitle made by a person to compare with.'));
    }
    box.appendChild(el('p', 'small muted', 'Left out while writing: ' + num(rep.dropped) + ' segments as not speech, ' + num(rep.fillers) + ' as filler at a piece’s edge.'));
    var list = rep.spots || [];
    if (list.length) {
      box.appendChild(el('h3', '', 'Spots to read'));
      var ul = el('ul', 'list spots');
      list.slice(0, 20).forEach(function (sp) {
        var k = writeKinds[sp.kind] || { cls: 'info', words: function () { return sp.kind; } };
        var li = el('li');
        li.appendChild(el('span', 'pill ' + k.cls, clock(sp.at_ms)));
        li.appendChild(el('span', '', k.words(sp)));
        if (sp.text) li.appendChild(quoted(sp.text));
        ul.appendChild(li);
      });
      box.appendChild(ul);
      if (list.length > 20) box.appendChild(el('p', 'small muted', (list.length - 20) + ' more not shown.'));
    }
  };

  // whisperRenderReport fills box with rep; rep null says there is none.
  window.whisperRenderReport = function (rep, box) {
    while (box.firstChild) box.removeChild(box.firstChild);
    if (!rep || typeof rep !== 'object') {
      box.appendChild(el('p', 'muted', 'No report is kept for this subtitle: it was checked before reports were kept, or it is older than the newest 2,000 of its kind.'));
      return;
    }
    var head = el('div', 'report-head');
    // The video in a few words when the plugin has them; the file name on
    // hover and under Details.
    var name = el('b', '', rep.label || compactName(rep.file) || 'Subtitle');
    if (rep.file) name.title = rep.file;
    head.appendChild(name);
    head.appendChild(el('span', 'muted small', [rep.language, rep.outcome, fixWords(rep), rep.by_voice ? '' : rep.timing === 'words' ? 'word timings' : 'phrase timings']
      .filter(Boolean).join(' · ')));
    box.appendChild(head);
    box.appendChild(scoreBlock(rep.score));
    // Left alone, there is no fix to measure after: the lines are measured
    // as they are.
    var fixed = !!rep.fix, fit = rep.fit;
    // A subtitle that follows another version is only ever fixed by the
    // voice: what its words say doesn't go with that fix.
    var voiceFix = fixed && !!(fit && fit.other_version);
    var coloured = (rep.windows || []).some(function (w) { return w.state === 'measured'; });
    var heard = el('p', 'small muted', 'Heard ' + Math.round(num(rep.heard_ms) / 60000) + ' of ' + Math.round(num(rep.duration_ms) / 60000) + ' minutes. ' +
      (rep.by_voice ? 'Checked by when somebody speaks, because its words can’t be compared with what was heard. Grey shows the pieces heard, light grey those with too little speech or no answer.' :
        voiceFix && !coloured ? 'The fix goes by when somebody speaks, not by the words, so no piece has a colour.' :
          'Colours show ' + (fixed ? 'how far each line still is from the audio after the fix' : 'how far each line is from the audio') +
            ': within 0.3 s, within 1 s, or more; grey where nothing was measured.'));
    box.appendChild(timeline(rep));
    box.appendChild(heard);
    // Confidence is absent when the check didn't get as far as a fit; zero
    // values that are there are shown.
    var c = rep.confidence;
    if (c && typeof c === 'object' && !voiceFix) {
      var sure = [];
      if (has(c.usable)) sure.push(num(c.agreeing) + ' of ' + c.usable + ' usable windows agree (sync needs ' + num(c.need_agreeing) + ' and ' + pct(c.need_share) + ')');
      if (has(c.fit_after)) sure.push(pct(c.fit_after) + ' of matched lines fit' + (fixed ? ' the fix' : '') + ' (needs ' + pct(c.need_fit_after) + ')');
      if (has(c.spread_ms)) sure.push('spread ' + c.spread_ms + ' ms');
      if (sure.length) box.appendChild(el('p', 'small', sure.join(' · ')));
    }
    if (rep.timing === 'words' && num(rep.lines_measured)) {
      box.appendChild(el('p', 'small', rep.lines_measured + ' lines measured: ' + pct(num(rep.lines_in_300) / rep.lines_measured) +
        ' within 0.3 s, ' + pct(num(rep.lines_in_1000) / rep.lines_measured) + ' within 1 s.'));
    } else if (rep.timing === 'phrases' && (coloured || !voiceFix)) {
      box.appendChild(el('p', 'small muted', 'Phrase timings: windows are measured, single lines aren’t (phrase starts can be off by up to 0.5 s).'));
    }
    if (fit && fit.flags && fit.flags.length) box.appendChild(el('p', 'small note wait', 'Doesn’t fit the speech: ' + fit.flags.join(', ') + '.'));
    var held = window.whisperUnsentWords(rep.unsent);
    if (held) box.appendChild(el('p', 'small', held + '.'));
    // The reason in words; the full note, with its numbers, and the file
    // name once, under Details.
    if (rep.note || rep.file) {
      if (rep.note) box.appendChild(el('p', 'small', plainReason(rep.note)));
      var more = el('details', 'note');
      more.appendChild(el('summary', '', 'Details'));
      if (rep.file) more.appendChild(el('div', 'more', 'File: ' + rep.file));
      if (rep.note) more.appendChild(el('div', 'more', timingFix(rep.note)));
      box.appendChild(more);
    }
    var list = spots(rep);
    if (list.length) {
      box.appendChild(el('h3', '', 'Spots to check'));
      var ul = el('ul', 'list spots');
      list.slice(0, 20).forEach(function (s) {
        var li = el('li');
        li.appendChild(el('span', 'pill ' + s.cls, clock(s.at)));
        li.appendChild(el('span', '', s.what));
        if (s.text) li.appendChild(quoted(s.text));
        ul.appendChild(li);
      });
      box.appendChild(ul);
      if (list.length > 20) box.appendChild(el('p', 'small muted', (list.length - 20) + ' more not shown.'));
    }
  };
})();
