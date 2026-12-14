(function () {
  'use strict';
  // Runs in the page's head before the first paint. It picks the light or
  // dark look and keeps what the page needs across its own reloads in the
  // address's # part: o, when the page was opened (its address lasts 10
  // minutes from then), and t, the theme HolyArrs last told it.
  //
  // HolyArrs 1.4.0 and newer put the theme picked in HolyArrs in the address
  // (?theme=light or dark) and send {"theme": ...} when it changes. Older
  // ones say nothing, and the page follows the device (status.css).
  var root = document.documentElement;
  var hash = /^#o=(\d+)(?:&t=(light|dark))?$/.exec(location.hash);
  var asked = /[?&]theme=(light|dark)(?:&|$)/.exec(location.search);
  var page = window.whisperPage = {
    opened: hash ? Number(hash[1]) : Date.now(),
    // themed: HolyArrs tells this page its theme, so it is 1.4.0 or newer.
    themed: !!asked,
    theme: (hash && hash[2]) || (asked && asked[1]) || ''
  };
  function keep() {
    // replace, not a new history entry: Back leaves the page as usual.
    var want = '#o=' + page.opened + (page.theme ? '&t=' + page.theme : '');
    if (location.hash !== want) location.replace(want);
  }
  function show(t) {
    if (t !== 'light' && t !== 'dark') return;
    page.theme = t;
    root.setAttribute('data-theme', t);
    root.style.colorScheme = t;
  }
  show(page.theme);
  keep();
  // Only the theme message: HolyArrs's answers to the page's own asks, such
  // as opening a title, and the theme kit's messages are left to others.
  window.addEventListener('message', function (e) {
    if (e.source !== window.parent || !e.data || typeof e.data !== 'object') return;
    var t = e.data.theme;
    if (t !== 'light' && t !== 'dark' || t === page.theme) return;
    show(t);
    keep();
  });
})();
