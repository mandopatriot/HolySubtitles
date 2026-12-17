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
