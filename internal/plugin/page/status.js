(function () {
  'use strict';
  // The status page's script. The plugin serves it two ways:
  //
  // - As its own file (status.html loads status.js and status.css), on
  //   HolyArrs 1.4.0 and newer, which let a plugin page load its own files.
  //   The status then comes from status-data.js every 15 s, without
  //   reloading the page, and each sync row opens its title in HolyArrs.
  // - Inside status-inline.html, on older HolyArrs, which block every file a
  //   page loads (status.html sends the page there). The status is written
  //   into the page, so the page reloads itself every 15 s.
  //
  // The page's address lasts 10 minutes from when it was opened (head.js
  // keeps that in the address's # part); it stops a little before.
  var page = window.whisperPage || { opened: Date.now() };
  var inline = !!window.whisperInline;
  var every = 15000, stopAfter = 9.5 * 60 * 1000, timer = 0, asks = 0;
  var $ = function (id) { return document.getElementById(id); };

  function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined && text !== null) e.textContent = String(text);
    return e;
  }
  function clear(e) { while (e.firstChild) e.removeChild(e.firstChild); }
  function ago(unix, now) {
    var s = Math.max(0, now - unix);
    if (s < 45) return 'just now';
    if (s < 3600) return Math.round(s / 60) + ' min ago';
    if (s < 86400) return Math.round(s / 3600) + ' h ago';
    return Math.round(s / 86400) + ' d ago';
  }
  function span(secs) {
    secs = Math.max(0, Math.round(secs));
    if (secs < 60) return secs + ' s';
    if (secs < 3600) return Math.floor(secs / 60) + ' min' + (secs % 60 ? ' ' + (secs % 60) + ' s' : '');
    return Math.floor(secs / 3600) + ' h ' + Math.floor((secs % 3600) / 60) + ' min';
  }
  function when(unix) { try { return new Date(unix * 1000).toLocaleString(); } catch (e) { return ''; } }
  function shift(ms) {
    var s = (ms / 1000).toFixed(Math.abs(ms) < 10000 ? 2 : 1);
    return (ms > 0 ? '+' : ms < 0 ? '−' : '') + s.replace('-', '') + ' s';
  }
  function fps(x) { return (Math.round(x * 1000) / 1000).toString(); }
  function bytes(n) {
    if (n < 1024) return n + ' B';
    var u = ['KB', 'MB', 'GB'], i = -1;
    do { n /= 1024; i++; } while (n >= 1024 && i < u.length - 1);
    return (n < 10 ? n.toFixed(1) : Math.round(n)) + ' ' + u[i];
  }
  function pill(text, cls) { return el('span', 'pill ' + cls, text); }
  // noteLine shows a check's note as one plain line, its reason only, with
  // the whole note (the numbers behind it) in a Details expander.
  function plainReason(note) {
    var s = note.replace(/^no sync \((?:[^()]|\([^()]*\))*\): /, '');
    var cut = s.indexOf('; ');
    if (cut > 0) s = s.slice(0, cut);
    s = s.replace(/ \((?:[^()]|\([^()]*\))*\)/g, '');
    return s.charAt(0).toUpperCase() + s.slice(1);
  }
  // Rows are built again on each update: an expander someone opened stays
  // open, by its row's key, and gets the keyboard focus back. On the inline
  // page (HolyArrs before 1.4.0) the whole page reloads instead, and an
  // opened expander closes again.
  var openNotes = {};
  // The report script spells old notes' "words timings" right and shortens long
  // file names; without it (HolyArrs before 1.4.0) they show as saved.
  function fixed(s) { return window.whisperTimingFix ? window.whisperTimingFix(s) : s; }
  function compact(f) { return window.whisperCompactName ? window.whisperCompactName(f) : f; }
  // quality is a file's, when its short name doesn't have it.
  function quality(f) {
    var q = window.whisperQuality ? window.whisperQuality(f) : '';
    return compact(f).toLowerCase().indexOf(q.toLowerCase()) < 0 ? q : '';
  }
  function noteLine(note, key) {
    note = fixed(note);
    var short = plainReason(note);
    if (short.toLowerCase() === note.toLowerCase()) return el('div', 'note', note);
    var d = el('details', 'note');
    var sum = el('summary', '', short);
    sum.setAttribute('data-key', 'note/' + key);
    d.appendChild(sum);
    d.appendChild(el('div', 'more', note));
    d.open = !!openNotes[key];
    d.addEventListener('toggle', function () { if (d.open) openNotes[key] = true; else delete openNotes[key]; });
    return d;
  }

  function meta(parts) {
    var m = el('div', 'meta');
    parts.forEach(function (p) {
      if (p === null || p === undefined || p === '') return;
      if (Array.isArray(p)) { var s = el('span'); s.appendChild(el('span', 'num', p[0])); s.appendChild(document.createTextNode(' ' + p[1])); m.appendChild(s); }
      else m.appendChild(el('span', '', p));
    });
    return m;
  }
  // openTitle asks HolyArrs to open a title's page in the Library. HolyArrs
  // opens it only from a click, and answers {id, status}, which needs nothing
  // from the page.
  function openTitle(id) {
    window.parent.postMessage({ id: 'whisper-' + (++asks), open: '/library/' + id }, '*');
  }
  // reportLink loads report-<subtitle id>.js, which answers
  // whisperReport(report or null). Only a click loads it, and only the
  // number reaches the file name.
  // Only the newest ask counts: a slower earlier answer, or one that comes
  // after Close, is dropped. reportWant is the key asked for (report/<id>
  // or write/<file id>/<language>), reportFrom the link to give focus back to.
  var reportWant = '', reportFrom = null;
  function loadReport(key, file, b) {
    reportWant = key;
    reportFrom = b;
    var s = document.createElement('script');
    s.addEventListener('load', function () { s.remove(); });
    s.addEventListener('error', function () { s.remove(); if (reportWant === key) showReport(undefined, null); });
    s.setAttribute('src', file);
    document.body.appendChild(s);
  }
  // from tells links to the same report in different lists apart, for
  // giving the focus back.
  function reportLink(id, from) {
    var b = el('button', 'link', 'Report');
    b.type = 'button';
    b.setAttribute('data-key', (from || '') + 'report/' + id);
    b.addEventListener('click', function () { loadReport('report/' + id, 'report-' + id + '.js', b); });
    return b;
  }
  // writeLink opens a written subtitle's report; only a plain id and a
  // language code reach the file name.
  function writeLink(id, lang, from) {
    var b = el('button', 'link', 'Report');
    b.type = 'button';
    b.setAttribute('data-key', (from || '') + 'write/' + id + '/' + lang);
    b.addEventListener('click', function () { loadReport('write/' + id + '/' + lang, 'report-write-' + id + '-' + lang + '.js', b); });
    return b;
  }
  function showReport(rep, render) {
    var card = $('report-card'), box = $('report');
    if (!card || !box || !window.whisperRenderReport) return;
    if (rep === undefined) {
      while (box.firstChild) box.removeChild(box.firstChild);
      box.appendChild(el('p', 'fail', 'Couldn’t load the report. Open this page again from Add-ons.'));
    } else {
      (render || window.whisperRenderReport)(rep, box);
    }
    card.hidden = false;
    card.scrollIntoView({ block: 'nearest' });
  }
  // Each answer names what it answers (its second argument, also for
  // none), so an earlier ask's answer, or one after Close, is dropped.
  window.whisperReport = function (rep, id) {
    if (reportWant !== 'report/' + id) return;
    showReport(rep && typeof rep === 'object' ? rep : null);
  };
  window.whisperWriteReport = function (rep, key) {
    if (reportWant !== 'write/' + key || !window.whisperRenderWriteReport) return;
    showReport(rep && typeof rep === 'object' ? rep : null, window.whisperRenderWriteReport);
  };
  if ($('report-close')) $('report-close').addEventListener('click', function () {
    reportWant = '';
    $('report-card').hidden = true;
    var back = reportFrom && document.querySelector('[data-key="' + reportFrom.getAttribute('data-key') + '"]');
    if (back) back.focus();
  });
  // fileName is a row's file name: a button opening its title where
  // HolyArrs can do that (1.4.0 and newer), else plain text.
  // fileName names a row: by label ("Night Ferry · S01E04 · Undertow")
  // when the plugin has one, else by file; the file name shows on hover.
  // key is the row's own, for giving the focus back.
  function fileName(file, titleID, label, key) {
    var name, text = label || compact(file);
    if (!inline && Number.isSafeInteger(titleID) && titleID > 0) {
      name = el('button', 'name go', text);
      name.type = 'button';
      name.setAttribute('data-key', 'name/' + key);
      name.addEventListener('click', function () { openTitle(titleID); });
    } else {
      name = el('div', 'name', text);
    }
    name.title = file;
    return name;
  }

  var outcomeCls = { 'synced': 'ok', 'would sync': 'info', 'left alone': 'off', 'failed': 'fail', 'written': 'ok',
    "doesn't fit": 'wait', 'turned down': 'fail', 'would turn down': 'info', 'written again': 'info' };
  var outcomeWord = { 'synced': 'Synced', 'would sync': 'Would sync', 'left alone': 'Left alone', 'failed': 'Failed', 'written': 'Written',
    "doesn't fit": "Doesn't fit the speech", 'turned down': 'Turned down', 'would turn down': 'Would turn down', 'written again': 'Written again' };

  function renderServer(d) {
    var s = d.server || {}, st = $('server-state'), det = $('server-detail');
    clear(st); det.textContent = '';
    var words = { up: ['Up', 'ok'], busy: ['Busy', 'wait'], away: ['Away', 'fail'], silent: ['No answer', 'wait'], unset: ['Not set', 'off'], bad: ['Not usable', 'fail'] };
    var w = words[s.state] || ['Unknown', 'off'];
    st.appendChild(pill(w[0], w[1]));
    var doing = { writing: 'Writing a subtitle', syncing: 'Syncing a subtitle', checking: 'Checking a language' };
    var bits = [];
    if (s.state === 'unset') bits.push('Set the Whisper server address in this plugin’s settings.');
    if (s.state === 'bad') bits.push('The Whisper server address in this plugin’s settings can’t be used. Write it like http://whisper.example.lan:9000, with no user name, ? or #.');
    if (s.key) bits.push('The server wants an API key: set Whisper API key in the plugin’s settings, or check the one set. Uploads wait until then.');
    else if (s.name) bits.push('HolyArrs lets no plugin reach an IP address or localhost. Give the server a name, and set that name in this plugin’s settings and under Also allow your own server.');
    else if (s.state === 'away' && s.since) bits.push('Unreachable for ' + span(d.now - s.since) + '. Uploads wait for it, checking every 30 s while one is waiting.');
    if (s.state === 'silent') bits.push('It didn’t answer the page in time. It may be busy with another program’s work, or not be reachable.');
    if (s.state === 'busy' && s.until) bits.push('It didn’t answer in time. Uploads pause for ' + span(s.until - d.now) + ' more.');
    if (s.state === 'up') bits.push(s.doing ? doing[s.doing] + ' now.' : 'Idle.');
    det.textContent = bits.join(' ');
    (s.folders || []).forEach(function (line) { det.appendChild(el('div', 'note wait', line)); });
    var chips = $('settings'); clear(chips);
    var set = d.settings || {};
    chips.appendChild(el('span', 'chip', 'Line up saved subtitles: ' + (set.sync ? 'on' : 'off')));
    chips.appendChild(el('span', 'chip', 'Write subtitles from the audio: ' + (set.transcribe ? 'on' : 'off')));
    if (set.check_only) chips.appendChild(el('span', 'chip', 'Check only'));
    if (set.recheck_synced) chips.appendChild(el('span', 'chip', 'Checking its syncs again'));
    if (set.turn_down_misfits) chips.appendChild(el('span', 'chip', 'Turning down subtitles that don’t fit'));
    if (d.build) chips.appendChild(el('span', 'chip', 'Build ' + d.build.slice(0, 7)));
  }

  function renderQueue(d) {
    var q = d.queue || {};
    $('q-syncs').textContent = q.syncs_waiting || 0;
    $('q-syncing').textContent = q.syncs_running || 0;
    $('q-makes').textContent = (q.makes_waiting || 0) + (q.making ? 1 : 0);
    $('q-checks').textContent = q.checks_waiting || 0;
    var now = $('q-now'); clear(now);
    if (q.making) {
      now.appendChild(el('span', 'muted', 'Writing now: '));
      now.appendChild(el('span', '', q.making.file + ' (' + q.making.language + ')'));
    }
    var up = q.uploads_waiting || {}, names = { writing: 'for a subtitle', syncing: 'for a sync', checking: 'for a language check' }, w = [];
    Object.keys(up).forEach(function (k) { w.push(up[k] + ' ' + (names[k] || k)); });
    if (w.length) {
      if (now.firstChild) now.appendChild(el('br'));
      now.appendChild(el('span', 'muted', 'Uploads waiting for the server: ' + w.join(', ')));
    }
    if (q.later) {
      if (now.firstChild) now.appendChild(el('br'));
      now.appendChild(el('span', 'muted', (q.later === 1 ? '1 sync waits' : q.later + ' syncs wait') + ' for room in the queue and will be checked after the others. These checks never turn a subtitle down.'));
    }
    if (q.dropped) {
      if (now.firstChild) now.appendChild(el('br'));
      now.appendChild(el('span', 'muted', (q.dropped === 1 ? '1 sync was' : q.dropped + ' syncs were') + ' dropped because the queue was full, last ' + ago(q.dropped_at, d.now) + '. To check a title by hand, add its id to Check these titles.'));
    }
  }

  function renderSyncs(d) {
    // Rows are built again on each update; a title button that had the
    // keyboard focus gets it back.
    var had = document.activeElement, key = had && had.getAttribute && had.getAttribute('data-key');
    var ul = $('syncs'); clear(ul);
    var xs = d.syncs || [];
    if (!xs.length) { ul.appendChild(el('li', 'empty', 'No subtitle has been checked yet.')); return; }
    var linked = {};
    xs.forEach(function (x) {
      var li = el('li');
      li.appendChild(fileName(x.file, x.title_id, x.label, x.at + '/' + x.language + '/' + x.file));
      li.appendChild(pill(outcomeWord[x.outcome] || x.outcome, outcomeCls[x.outcome] || 'off'));
      // The title's id only when HolyArrs gave no name for it.
      var parts = [ago(x.at, d.now), x.label ? '' : 'Title ' + x.title_id, x.language];
      if (x.outcome === 'synced' || x.outcome === 'would sync') {
        parts.push([shift(x.offset_ms || 0), 'shift']);
        if (x.from_fps && x.to_fps) parts.push([fps(x.from_fps) + ' → ' + fps(x.to_fps), 'fps']);
        if (x.breaks) parts.push([x.breaks, x.breaks === 1 ? 'break' : 'breaks']);
        if (x.breaks) parts.push([x.unconfirmed || 0, 'unconfirmed ' + ((x.unconfirmed || 0) === 1 ? 'line' : 'lines') + ' at a break']);
      }
      var m = meta(parts); m.title = when(x.at); li.appendChild(m);
      // One report is kept per subtitle, its newest check's: only the
      // newest row of a subtitle links to it.
      if (!inline && window.whisperRenderReport && Number.isSafeInteger(x.subtitle_id) && x.subtitle_id > 0 && !linked[x.subtitle_id]) {
        linked[x.subtitle_id] = true;
        m.appendChild(reportLink(x.subtitle_id));
      }
      if (x.breaks && x.unconfirmed >= 5) li.appendChild(el('div', 'note wait', 'Worth checking by eye: where the shift changes among those lines is a guess.'));
      if (x.note) li.appendChild(noteLine(x.note, x.at + '/' + x.language + '/' + x.file));
      ul.appendChild(li);
    });
    if (key) {
      var again = Array.prototype.filter.call(ul.querySelectorAll('.go, .link, summary'), function (b) { return b.getAttribute('data-key') === key; })[0];
      if (again) again.focus();
    }
  }

  function renderMakes(d) {
    var ul = $('makes'); clear(ul);
    var xs = d.makes || [];
    if (!xs.length) { ul.appendChild(el('li', 'empty', 'No subtitle has been written from the audio yet.')); return; }
    var linkedW = {};
    xs.forEach(function (x) {
      var li = el('li');
      li.appendChild(fileName(x.file, 0, x.label));
      li.appendChild(pill(outcomeWord[x.outcome] || x.outcome, outcomeCls[x.outcome] || 'off'));
      var parts = [ago(x.at, d.now), x.language];
      if (x.cues) parts.push([x.cues, 'lines']);
      parts.push('took ' + span(x.seconds || 0));
      var m = meta(parts); m.title = when(x.at); li.appendChild(m);
      // One written report is kept per file and language, its newest.
      var wkey = x.file_id + '/' + x.language;
      if (!inline && window.whisperRenderWriteReport && x.outcome === 'written' && Number.isSafeInteger(x.file_id) && x.file_id > 0 &&
          /^[a-z]{2,3}(-[A-Za-z0-9]{2,8})?$/.test(x.language || '') && !linkedW[wkey]) {
        linkedW[wkey] = true;
        m.appendChild(writeLink(x.file_id, x.language));
      }
      if (x.note) li.appendChild(noteLine(x.note, x.at + '/' + x.language + '/' + x.file));
      ul.appendChild(li);
    });
  }

  // renderRefresh lists the subtitles that could do with a refresh: the
  // first refreshShown, or all the page got with Show all.
  var refreshShown = 20, refreshAll = false;
  var kindWords = { site: 'from a site', machine: 'machine-made', chosen: 'chosen by hand', written: 'written from the audio' };
  // Actions (refresh_from_list): a button asks first, in place; Yes loads
  // refresh-<report>.js (or refresh-all.js), which the plugin answers with
  // whisperRefreshAnswer. Only a plain report name reaches the file name.
  var refreshConfirm = '', refreshBusy = '';
  var actionWords = {
    'turn down': ['Turn down and search again', 'HolyArrs moves it to its holding folder, never picks it for this video again, and looks for another.'],
    'write again': ['Write again', 'HolyArrs turns this one down and searches again; this plugin writes a new one from the audio.']
  };
  function refreshKey(x) { var k = String(x.key || '').replace(/\.json$/, ''); return /^(\d{1,12}|w\d{1,12}-[a-z]{2,3}(-[A-Za-z0-9]{2,8})?)$/.test(k) ? k : ''; }
  function askRefresh(key) {
    refreshBusy = key; refreshConfirm = '';
    var s = document.createElement('script');
    s.addEventListener('load', function () { s.remove(); });
    s.addEventListener('error', function () { s.remove(); window.whisperRefreshAnswer({ key: key, state: 'failed', text: 'Couldn’t reach the plugin. Open this page again from Add-ons.' }); });
    s.setAttribute('src', 'refresh-' + key + '.js');
    document.body.appendChild(s);
    if (last) renderRefresh(last);
  }
  window.whisperRefreshAnswer = function (ans) {
    if (!ans || ans.key !== refreshBusy) return;
    refreshBusy = '';
    var p = $('refresh-answer');
    p.textContent = String(ans.text || '');
    p.className = 'small ' + ({ done: 'ok', would: 'info', failed: 'fail' }[ans.state] || 'wait');
    p.hidden = false;
    if (last) keepFocus(function () { renderRefresh(last); });
    p.scrollIntoView({ block: 'nearest' }); // it is below the whole list
    if (document.activeElement === document.body) p.focus(); // Yes is gone
  };
  // confirmBox is the button, or the question with Yes and Cancel.
  function confirmBox(key, label, question, yes) {
    var box = el('div', 'note row');
    if (refreshBusy === key) { box.appendChild(el('span', 'muted', 'Working…')); return box; }
    if (refreshConfirm !== key || refreshBusy) {
      // One action at a time: while one is under way the others wait.
      var b = el('button', 'link', label); b.type = 'button'; b.setAttribute('data-key', 'act/' + key);
      b.disabled = !!refreshBusy;
      b.addEventListener('click', function () { refreshConfirm = key; renderRefresh(last); var y = document.querySelector('[data-key="yes/' + key + '"]'); if (y) y.focus(); });
      box.appendChild(b);
      return box;
    }
    box.appendChild(el('span', '', question));
    var y = el('button', 'act', yes); y.type = 'button'; y.setAttribute('data-key', 'yes/' + key);
    y.addEventListener('click', function () { askRefresh(key); });
    var n = el('button', 'link', 'Cancel'); n.type = 'button'; n.setAttribute('data-key', 'no/' + key);
    n.addEventListener('click', function () { refreshConfirm = ''; renderRefresh(last); var b = document.querySelector('[data-key="act/' + key + '"]'); if (b) b.focus(); });
    box.appendChild(y); box.appendChild(n);
    return box;
  }
  var last = null;
  function renderRefresh(d) {
    last = d;
    var ul = $('refresh'), more = $('refresh-more'); clear(ul); clear(more);
    var checkOnly = !!(d.settings && d.settings.check_only), acts = 0;
    var xs = Array.isArray(d.refresh) ? d.refresh : [];
    if (!xs.length) { ul.appendChild(el('li', 'empty', 'None: no score so far is under 70. A subtitle has no score when too little speech was heard, when its language isn’t in the audio, when it may follow the original instead of the dub, or when an older version of the plugin found that it hardly matched and it hasn’t been checked again.')); return; }
    (refreshAll ? xs : xs.slice(0, refreshShown)).forEach(function (x) {
      var li = el('li');
      li.appendChild(fileName(x.file, x.title_id, '', 'refresh/' + x.key));
      var score = Number.isFinite(x.score) ? x.score : 0;
      li.appendChild(pill(score + ' / 100', score < 50 ? 'fail' : 'wait'));
      var parts = [quality(x.file), x.language, kindWords[x.kind] || x.kind];
      if (Number.isFinite(x.holyarrs_score)) parts.push('HolyArrs score ' + x.holyarrs_score);
      parts.push(x.sure === 'high' ? 'sure' : 'check again');
      parts.push(ago(x.at, d.now));
      var m = meta(parts); m.title = when(x.at); li.appendChild(m);
      if (!inline && x.kind === 'written' && window.whisperRenderWriteReport && Number.isSafeInteger(x.file_id) && x.file_id > 0 &&
          /^[a-z]{2,3}(-[A-Za-z0-9]{2,8})?$/.test(x.language || '')) {
        m.appendChild(writeLink(x.file_id, x.language, 'refresh/'));
      } else if (!inline && x.kind !== 'written' && window.whisperRenderReport && Number.isSafeInteger(x.subtitle_id) && x.subtitle_id > 0) {
        m.appendChild(reportLink(x.subtitle_id, 'refresh/'));
      }
      if (x.why) li.appendChild(el('div', 'note', x.why.charAt(0).toUpperCase() + x.why.slice(1)));
      var k = refreshKey(x), w = actionWords[x.action];
      if (!inline && k && w) {
        acts++;
        li.appendChild(confirmBox(k, w[0], (checkOnly ? 'Check only is on, so this only says what it would do. ' : '') + w[1], checkOnly ? 'Show what it would do' : 'Yes, ' + w[0].toLowerCase()));
      }
      ul.appendChild(li);
    });
    // Counted over the whole list the page got, not only the rows shown.
    var can = xs.filter(function (x) { return refreshKey(x) && actionWords[x.action]; }).length;
    if (!inline && can > 1 && acts > 0) {
      more.appendChild(confirmBox('all', 'Refresh the lowest ' + Math.min(can, 3),
        'Acts on the ' + Math.min(can, 3) + ' lowest that have a button, at most 10 a day.' + (checkOnly ? ' Check only is on, so this only says what it would do.' : ''),
        checkOnly ? 'Show what it would do' : 'Yes, refresh them'));
    }
    var total = Number.isFinite(d.refresh_total) ? d.refresh_total : xs.length;
    if (xs.length > refreshShown) {
      var b = el('button', 'link', refreshAll ? 'Show fewer' : 'Show all ' + xs.length);
      b.type = 'button';
      b.setAttribute('data-key', 'refresh/all');
      b.addEventListener('click', function () { refreshAll = !refreshAll; renderRefresh(d); var x = document.querySelector('[data-key="refresh/all"]'); if (x) x.focus(); });
      more.appendChild(b);
    }
    if (total > xs.length) more.appendChild(el('span', 'muted small', (total - xs.length) + ' more with higher scores aren’t listed.'));
  }

  function renderData(d) {
    var data = d.data || { total: 0, parts: [] };
    $('data-total').textContent = (data.total_approx ? 'At least ' : '') + bytes(data.total || 0);
    var box = $('data-parts'); clear(box);
    var top = Math.max.apply(null, (data.parts || []).map(function (p) { return p.bytes; }).concat([1]));
    (data.parts || []).forEach(function (p) {
      var b = el('div', 'bar');
      b.appendChild(el('span', '', p.name));
      b.appendChild(el('span', '', (p.approx ? 'at least ' : '') + bytes(p.bytes)));
      var t = el('div', 'track'), i = el('i');
      i.style.width = Math.round(100 * p.bytes / top) + '%';
      t.appendChild(i); b.appendChild(t); box.appendChild(b);
    });
  }

  // keepFocus gives a button that had the keyboard focus it back after draw
  // builds the lists again.
  function keepFocus(draw) {
    var had = document.activeElement, key = had && had.getAttribute && had.getAttribute('data-key');
    draw();
    // Only when the focus was lost: a list that put it back itself keeps it.
    if (key && (!document.activeElement || document.activeElement === document.body)) {
      var again = Array.prototype.filter.call($('content').querySelectorAll('[data-key]'), function (b) { return b.getAttribute('data-key') === key; })[0];
      if (again) again.focus();
    }
  }

  var updated = '';
  function render(d) {
    if (!d || typeof d !== 'object') return;
    $('content').hidden = false;
    keepFocus(function () { renderServer(d); renderQueue(d); renderRefresh(d); renderSyncs(d); renderMakes(d); renderData(d); });
    updated = 'Updated ' + new Date(d.now * 1000).toLocaleTimeString();
    $('updated').textContent = updated;
  }

  function ended() { $('ended').hidden = false; }

  // status-data.js calls this with the newest status.
  window.whisperStatusArrived = function (d) { render(d); };

  // fetchData loads status-data.js once. A failed load (the plugin
  // restarting, say) is tried again on the next tick, and the page says that
  // what it shows is from before; it stops when its address ends.
  function fetchData() {
    var s = document.createElement('script');
    s.addEventListener('load', function () { s.remove(); schedule(); });
    s.addEventListener('error', function () { s.remove(); $('updated').textContent = 'The plugin doesn’t answer. ' + updated; schedule(); });
    s.setAttribute('src', 'status-data.js');
    document.body.appendChild(s);
  }

  function refresh() {
    timer = 0;
    if (Date.now() - page.opened > stopAfter) { ended(); return; }
    if (document.visibilityState === 'hidden') return; // visibilitychange starts it again
    if (inline) location.reload();
    else fetchData();
  }
  function schedule() {
    if (timer || document.visibilityState === 'hidden') return;
    timer = setTimeout(refresh, every);
  }
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'visible') schedule();
  });
  document.documentElement.classList.remove('loading');
  render(window.whisperStatus);
  if (!window.whisperStatus) $('updated').textContent = 'No status came with the page.';
  schedule();
})();
