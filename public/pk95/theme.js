/*
 * Hell oder dunkel, bevor die Seite gezeichnet wird: ohne defer in den <head>.
 * Gleicher Schlüssel wie in PK95 Core ("color-theme"). Ohne eigene Wahl gilt die des Systems.
 */
window.pk95ApplyTheme = function () {
  var stored = null;
  try { stored = localStorage.getItem('color-theme'); } catch (e) { /* gesperrter Speicher */ }
  var dark = stored === 'dark' || (stored !== 'light' && matchMedia('(prefers-color-scheme: dark)').matches);
  document.documentElement.classList.toggle('dark', dark);
  document.documentElement.classList.toggle('light', !dark);
  // Eingeklappte Seitenleiste, gemerkt von pk95-ui.js
  var folded = false;
  try { folded = localStorage.getItem('menu-eingeklappt') === '1'; } catch (e) { /* gesperrter Speicher */ }
  document.documentElement.classList.toggle('pk-menu-collapsed', folded);
};
window.pk95ApplyTheme();
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', window.pk95ApplyTheme);
