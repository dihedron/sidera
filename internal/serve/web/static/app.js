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
    showError('The request could not be sent. Check the connection and try again.');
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

  // light, dark, or that of the system; the server reads the cookie
  document.addEventListener('click', function (evt) {
    closeMenus(evt.target.closest('details.user-menu'));
    var button = evt.target.closest('[data-theme-choice]');
    if (!button) {
      return;
    }
    var choice = button.dataset.themeChoice;
    if (choice === 'system') {
      document.documentElement.removeAttribute('data-theme');
      document.cookie = 'sidera_theme=; Path=/; Max-Age=0; SameSite=Strict';
    } else {
      document.documentElement.setAttribute('data-theme', choice);
      document.cookie = 'sidera_theme=' + choice + '; Path=/; Max-Age=31536000; SameSite=Strict';
    }
    document.querySelectorAll('[data-theme-choice]').forEach(function (b) {
      b.setAttribute('aria-pressed', b === button ? 'true' : 'false');
    });
  });
})();
