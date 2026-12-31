// What htmx does not do: a banner for errors of the server, the account menu
// and the theme. DOM methods and textContent only, never an HTML sink.
(function () {
  'use strict';

  function showError(message) {
    var banner = document.getElementById('error-banner');
    banner.textContent = message;
    banner.hidden = false;
  }
  document.addEventListener('htmx:response:error', function (evt) {
    var response = evt.detail.ctx.response;
    if (response && response.status >= 500) {
      showError('The server could not do this (' + response.status + '). Its log says why.');
    }
  });
  document.addEventListener('htmx:error', function () {
    // whether the server got it is not known: a run that was asked for twice
    // would run twice
    showError('The connection was lost before the server answered. The request may have been carried out: reload the page and check before you repeat it.');
  });

  // times come in UTC, and are shown in the time zone of the reader, also in
  // what htmx puts in the page later; UTC stays in the tooltip
  function two(n) {
    return String(n).padStart(2, '0');
  }
  function localTimes() {
    document.querySelectorAll('time[data-local]').forEach(function (el) {
      var at = new Date(el.dateTime);
      var text = [at.getHours(), at.getMinutes(), at.getSeconds()].map(two).join(':');
      if (el.dataset.local === 'date') {
        text = [at.getFullYear(), two(at.getMonth() + 1), two(at.getDate())].join('-') + ' ' + text;
      }
      el.removeAttribute('data-local');
      el.title = el.dateTime.replace('T', ' ').replace('Z', ' UTC');
      el.textContent = text;
    });
  }
  localTimes();
  new MutationObserver(localTimes).observe(document.body, { childList: true, subtree: true });

  // what an operation did is asked for each time that its line is opened; a
  // toggle event does not bubble, but it can be captured
  document.addEventListener('toggle', function (evt) {
    if (evt.target.open) {
      evt.target.querySelectorAll('[data-load]').forEach(function (part) {
        window.htmx.ajax('GET', part.dataset.load, { target: part, swap: 'innerHTML' });
      });
    }
  }, true);

  // a new schedule is in the time zone of whoever makes it, unless they change it
  document.querySelectorAll('input[data-own-zone]').forEach(function (el) {
    el.value = el.value || Intl.DateTimeFormat().resolvedOptions().timeZone || '';
  });

  function closeMenus(except) {
    document.querySelectorAll('details.user-menu[open]').forEach(function (menu) {
      if (menu !== except) {
        menu.removeAttribute('open');
      }
    });
  }
  document.addEventListener('keydown', function (evt) {
    if (evt.key === 'Escape') {
      closeMenus(null);
    }
  });

  document.addEventListener('click', function (evt) {
    closeMenus(evt.target.closest('details.user-menu'));
  });

  // The theme is that of the system until the person switches it; switching
  // back to that of the system follows the system again. The server reads the
  // cookie.
  var root = document.documentElement;
  var system = window.matchMedia('(prefers-color-scheme: dark)');
  var themeSwitch = document.getElementById('theme-switch');
  function isDark() {
    return root.dataset.theme ? root.dataset.theme === 'dark' : system.matches;
  }
  function showTheme() {
    themeSwitch.setAttribute('aria-checked', String(isDark()));
  }
  if (themeSwitch) { // not on the page to sign in
    showTheme();
    system.addEventListener('change', showTheme);
    themeSwitch.addEventListener('click', function () {
      var dark = !isDark();
      if (dark === system.matches) {
        delete root.dataset.theme;
        document.cookie = 'sidera_theme=; Path=/; Max-Age=0; SameSite=Strict';
      } else {
        root.dataset.theme = dark ? 'dark' : 'light';
        document.cookie = 'sidera_theme=' + root.dataset.theme + '; Path=/; Max-Age=31536000; SameSite=Strict';
      }
      showTheme();
    });
  }
})();
