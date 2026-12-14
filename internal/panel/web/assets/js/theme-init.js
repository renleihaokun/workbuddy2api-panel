(function () {
  'use strict';
  try {
    var theme = localStorage.getItem('wb2api.theme');
    if (theme === 'light' || theme === 'dark') {
      document.documentElement.setAttribute('data-theme', theme);
    }
  } catch (_) {
    /* 隐私模式或存储被禁用时保持 CSS 的 auto 行为。 */
  }
})();
