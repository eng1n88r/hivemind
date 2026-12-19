'use strict';
(function () {
  let saved = null;
  try { saved = localStorage.getItem('hm_theme'); } catch (_) { saved = null; }
  if (saved === 'light' || saved === 'dark') document.documentElement.setAttribute('data-theme', saved);
})();
