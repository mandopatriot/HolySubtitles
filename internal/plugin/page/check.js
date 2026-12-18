(function () {
  'use strict';
  // The "Check this title's subtitles" page in a movie's or show's menu
  // (HolyArrs 1.4.0 and newer). HolyArrs opens it with ?title_id=&kind= in
  // its address. A page can reach the plugin only by loading one of its
  // files, so a click on Check now loads check-<title id>.js: the plugin
  // queues the title and answers with whisperCheckAnswer({state, text}).
  // Nothing is queued until that click; the only file loaded before it is
  // report-title-<title id>.js, which reads the title's reports.
  var $ = function (id) { return document.getElementById(id); };
  // The title id is taken as a number, never as the address's own text: only
  // a positive whole number reaches the file name it loads or the path it
  // asks HolyArrs for.
  var m = /[?&]title_id=([1-9][0-9]{0,11})(?:&|$)/.exec(location.search);
  var n = m ? parseInt(m[1], 10) : 0;
  var id = Number.isSafeInteger(n) && n > 0 ? n : 0;
  var cls = { queued: 'ok', already: 'info', limited: 'wait', off: 'wait', unknown: 'fail' };
  var busy = false;

  function say(text, c) {
    var s = $('said');
    s.textContent = text;
    s.className = 'small ' + (c || 'muted');
  }

  document.documentElement.classList.remove('loading');
  if (!id) {
    // Opened from Add-ons rather than from a title: say where it belongs.
    $('title').textContent = 'Open this from a title';
    $('about').textContent = 'This check runs on one movie or show. Open it from that title’s menu in the Library: Check this title’s subtitles. The plugin’s status is on its card in Add-ons.';
    return;
  }
  $('title').textContent = 'Title ' + id;
  $('go').hidden = false;

  // The title's name, read through HolyArrs as the plugin (library.read).
  window.addEventListener('message', function (e) {
    var d = e.data;
    if (e.source !== window.parent || !d || typeof d !== 'object' || d.id !== 'whisper-title') return;
    if (d.status === 200 && d.body && typeof d.body.name === 'string' && d.body.name) $('title').textContent = d.body.name;
  });
  window.parent.postMessage({ id: 'whisper-title', method: 'GET', path: '/api/v1/titles/' + id }, '*');

  // The title's newest reports: report-title-<id>.js answers
  // whisperTitleReports([...]). Reading them queues nothing, so they load
  // with the page.
  window.whisperTitleReports = function (reps) {
    if (!Array.isArray(reps) || !reps.length || !window.whisperRenderReport) return;
    var list = $('report-list');
    reps.forEach(function (rep) {
      var box = document.createElement('div');
      box.className = 'report';
      window.whisperRenderReport(rep, box);
      list.appendChild(box);
    });
    $('reports').hidden = false;
  };
  if (window.whisperRenderReport) {
    var rs = document.createElement('script');
    rs.addEventListener('load', function () { rs.remove(); });
    rs.addEventListener('error', function () {
      rs.remove();
      $('reports').hidden = false;
      $('report-list').textContent = 'Couldn’t load the reports. Open this page again from the title’s menu.';
    });
    rs.setAttribute('src', 'report-title-' + id + '.js');
    document.body.appendChild(rs);
  }

  // The title's subtitles, one Check button each: check-list-<id>.js answers
  // whisperCheckList({rows}); a button loads check-<id>-<subtitle id>.js,
  // which queues that subtitle alone and answers whisperCheckOneAnswer.
  // Reading the list queues nothing. Only plain ids reach a file name.
  var said = {};
  function el(tag, c, text) { var e = document.createElement(tag); if (c) e.className = c; if (text != null) e.textContent = String(text); return e; }
  // "English · hearing impaired": the language's name where the browser
  // knows it, else its code.
  var names = null;
  try { names = new Intl.DisplayNames(['en'], { type: 'language' }); } catch (e) { names = null; }
  function langName(code) {
    var c = String(code || '');
    if (!c) return 'Unknown language';
    try { return (names && names.of(c)) || c; } catch (e) { return c; }
  }
  function subWords(r) {
    return [langName(r.language), r.hi ? 'hearing impaired' : '', r.forced ? 'forced' : ''].filter(Boolean).join(' · ');
  }
  window.whisperCheckList = function (d) {
    var ul = $('subs');
    while (ul.firstChild) ul.removeChild(ul.firstChild);
    if (!d || typeof d !== 'object' || d.title !== id) return;
    $('subs-card').hidden = false;
    if (d.error) { ul.appendChild(el('li', 'empty', d.error)); return; }
    // The same bound as the file name the plugin answers: 1 to 12 digits.
    var rows = (Array.isArray(d.rows) ? d.rows : []).filter(function (r) {
      return r && Number.isSafeInteger(r.id) && r.id > 0 && r.id <= 999999999999;
    });
    if (!rows.length) { ul.appendChild(el('li', 'empty', 'HolyArrs has no subtitle file beside this title’s videos.')); return; }
    rows.forEach(function (r) {
      var li = el('li', 'sub');
      // The video in a few words, the subtitle by language; the full file
      // names only on hover.
      var label = typeof r.label === 'string' ? r.label : '';
      var name = el('div', 'name', label || subWords(r));
      name.title = label ? String(r.video || '') : String(r.file || '');
      li.appendChild(name);
      // Only a subtitle the plugin can queue gets a Check button.
      if (r.ok) {
        var b = el('button', 'act sm', 'Check');
        b.type = 'button';
        b.setAttribute('data-sub', String(r.id));
        b.setAttribute('aria-label', 'Check ' + (label ? label + ', ' : '') + subWords(r));
        b.addEventListener('click', function () { checkOne(r.id, b); });
        li.appendChild(b);
      }
      if (label) {
        var meta = el('div', 'meta', subWords(r));
        meta.title = String(r.file || '');
        li.appendChild(meta);
      }
      if (!r.ok) {
        var why = String(r.why || 'it can’t be checked');
        li.appendChild(el('div', r.waits ? 'badge info' : 'badge', r.waits ? why.charAt(0).toUpperCase() + why.slice(1) : 'Can’t check: ' + why));
      }
      var note = el('div', 'note', '');
      note.setAttribute('data-note', String(r.id));
      li.appendChild(note);
      ul.appendChild(li);
    });
    if (d.more) ul.appendChild(el('li', 'empty', d.more + ' more not listed; Check now covers them.'));
  };
  function checkOne(sub, b) {
    if (said[sub]) return;
    said[sub] = true;
    b.disabled = true;
    var s = document.createElement('script');
    s.addEventListener('load', function () { s.remove(); if (said[sub]) window.whisperCheckOneAnswer({ subtitle: sub, state: 'unknown', text: 'The plugin gave no answer. Try again in a moment.' }); });
    s.addEventListener('error', function () { s.remove(); window.whisperCheckOneAnswer({ subtitle: sub, state: 'unknown', text: 'Couldn’t reach the plugin. Open this page again from the title’s menu.' }); });
    s.setAttribute('src', 'check-' + id + '-' + sub + '.js');
    document.body.appendChild(s);
  }
  window.whisperCheckOneAnswer = function (a) {
    if (!a || typeof a !== 'object' || !Number.isSafeInteger(a.subtitle) || !said[a.subtitle]) return;
    delete said[a.subtitle];
    var note = document.querySelector('[data-note="' + a.subtitle + '"]');
    if (note) { note.textContent = String(a.text || ''); note.className = 'note ' + (cls[a.state] || 'muted'); }
    var b = document.querySelector('[data-sub="' + a.subtitle + '"]');
    if (b && a.state !== 'queued' && a.state !== 'already') b.disabled = false;
  };
  var ls = document.createElement('script');
  ls.addEventListener('load', function () { ls.remove(); });
  ls.addEventListener('error', function () {
    ls.remove();
    $('subs-card').hidden = false;
    $('subs').textContent = 'Couldn’t load the list. Open this page again from the title’s menu.';
  });
  ls.setAttribute('src', 'check-list-' + id + '.js');
  document.body.appendChild(ls);

  window.whisperCheckAnswer = function (a) {
    busy = false;
    $('go').disabled = false;
    if (!a || typeof a !== 'object' || typeof a.text !== 'string') { say('The plugin gave no answer. Try again in a moment.', 'fail'); return; }
    say(a.text, cls[a.state] || 'muted');
  };

  $('go').addEventListener('click', function () {
    if (busy) return;
    busy = true;
    $('go').disabled = true;
    say('Asking the plugin…', 'muted');
    var s = document.createElement('script');
    s.addEventListener('load', function () { s.remove(); if (busy) window.whisperCheckAnswer(null); });
    s.addEventListener('error', function () {
      s.remove();
      busy = false;
      $('go').disabled = false;
      say('Couldn’t reach the plugin. If this page has been open a while, open it again from the title’s menu.', 'fail');
    });
    s.setAttribute('src', 'check-' + id + '.js');
    document.body.appendChild(s);
  });
})();
