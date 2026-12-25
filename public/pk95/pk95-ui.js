/*
 * PK95 Design: das Verhalten der Bausteine, ohne Abhängigkeiten. Alles hängt an Attributen
 * (data-pk-…) und gilt auch für später eingefügtes HTML.
 *
 *   pk95ui.toast('success' | 'error', text)
 *   pk95ui.confirm({ title, text, button, tone: 'red' | 'blue' })  → Promise<boolean>
 *   pk95ui.chart(element, daten)   zeichnet neu, wenn neue Zahlen da sind
 *   pk95ui.sort(tabelle, spalte, 'ascending' | 'descending')   sortiert wie ein Klick auf den Spaltenkopf
 *   pk95ui.checkConnection()       wenn eine Anfrage nicht durchkam: prüft und zeigt notfalls den Hinweis
 *
 * data-pk-remote an Schalter oder Spaltenkopf: Der Server ändert den Zustand, das Skript lässt ihn stehen.
 */
(function () {
  'use strict';
  var SELF = document.currentScript ? document.currentScript.src : location.href;
  var PATHS = {
    check: 'M4.5 12.75l6 6 9-13.5',
    x: 'M6 18L18 6M6 6l12 12',
    minus: 'M19.5 12h-15',
    plus: 'M12 4.5v15m7.5-7.5h-15',
    clock: 'M12 6v6h4.5m4.5 0a9 9 0 11-18 0 9 9 0 0118 0z',
    calendar: 'M6.75 3v2.25M17.25 3v2.25M3 18.75V7.5a2.25 2.25 0 012.25-2.25h13.5A2.25 2.25 0 0121 7.5v11.25m-18 0A2.25 2.25 0 005.25 21h13.5A2.25 2.25 0 0021 18.75m-18 0v-7.5A2.25 2.25 0 015.25 9h13.5A2.25 2.25 0 0121 11.25v7.5',
    upload: 'M3 16.5v2.25A2.25 2.25 0 005.25 21h13.5A2.25 2.25 0 0021 18.75V16.5m-13.5-9L12 3m0 0l4.5 4.5M12 3v13.5',
    chevron: 'M19.5 8.25l-7.5 7.5-7.5-7.5',
    warn: 'M12 9v3.75m-9.303 3.376c-.866 1.5.217 3.374 1.948 3.374h14.71c1.73 0 2.813-1.874 1.948-3.374L13.949 3.378c-.866-1.5-3.032-1.5-3.898 0L2.697 16.126zM12 15.75h.007v.008H12v-.008z',
    info: 'M11.25 11.25l.041-.02a.75.75 0 011.063.852l-.708 2.836a.75.75 0 001.063.853l.041-.021M21 12a9 9 0 11-18 0 9 9 0 0118 0zm-9-3.75h.008v.008H12V8.25z'
  };
  function icon(name) {
    return '<svg class="pk-icon" viewBox="0 0 24 24" aria-hidden="true"><path d="' + PATHS[name] + '"/></svg>';
  }
  function closest(event, selector) {
    return event.target instanceof Element ? event.target.closest(selector) : null;
  }
  function make(tag, className, html) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (html) node.innerHTML = html;
    return node;
  }
  // Offene Dialoge liegen über allem; Meldung und Kurzhinweis müssen deshalb als popover darüber.
  function raise(node) {
    if (!node.showPopover) return;
    node.setAttribute('popover', 'manual');
    if (node.matches(':popover-open')) node.hidePopover();
    node.showPopover();
  }

  /* ---- Meldung ---- */
  var toasts;
  function toast(kind, text) {
    if (!toasts || !toasts.isConnected) {
      toasts = make('div', 'pk-toasts');
      document.body.append(toasts);
    }
    var error = kind === 'error';
    var node = make('div', 'pk-toast' + (error ? ' pk-toast--red' : ''),
      '<span>' + icon(error ? 'warn' : 'check') + '</span><p></p><button type="button" class="pk-iconbtn" aria-label="Schließen">' + icon('x') + '</button>');
    node.setAttribute('role', error ? 'alert' : 'status');
    node.querySelector('p').textContent = text;
    node.querySelector('button').addEventListener('click', function () { node.remove(); });
    toasts.append(node);
    raise(toasts);
    if (!error) setTimeout(function () { node.remove(); }, 4000);
  }

  /* ---- Rückfrage ---- */
  function confirm(options) {
    return new Promise(function (resolve) {
      var blue = options.tone === 'blue';
      var dialog = make('dialog', 'pk-dialog',
        '<div class="pk-dialog__ask"><span' + (blue ? ' class="blue"' : '') + '>' + icon(blue ? 'info' : 'warn') + '</span><div><h2></h2><p></p></div></div>' +
        '<div class="pk-dialog__foot"><button type="button" class="pk-btn pk-btn--plain">Abbrechen</button><button type="button" class="pk-btn' + (blue ? '' : ' pk-btn--red') + '"></button></div>');
      var buttons = dialog.querySelectorAll('button');
      dialog.querySelector('h2').textContent = options.title;
      dialog.querySelector('p').textContent = options.text || '';
      dialog.querySelector('p').hidden = !options.text;
      dialog.setAttribute('aria-label', options.title);
      buttons[1].textContent = options.button || 'OK';
      function done(answer) { dialog.close(); dialog.remove(); resolve(answer); }
      buttons[0].addEventListener('click', function () { done(false); });
      buttons[1].addEventListener('click', function () { done(true); });
      document.body.append(dialog);
      dialog.showModal();
      buttons[0].focus();
    });
  }

  /* ---- Formulardialog: nur X und "Abbrechen" schließen, mit Rückfrage bei Änderungen ---- */
  function closeDialog(dialog) {
    if (!dialog.dataset.dirty) { dialog.close(); return; }
    confirm({ title: 'Änderungen verwerfen?', text: 'Deine Eingaben sind noch nicht gespeichert.', button: 'Verwerfen' }).then(function (yes) {
      if (!yes) return;
      delete dialog.dataset.dirty;
      dialog.querySelectorAll('form').forEach(function (form) { form.reset(); });
      dialog.close();
    });
  }
  // Esc schließt keinen Dialog: Eingaben gehen so nicht verloren.
  document.addEventListener('cancel', function (event) {
    if (event.target.matches && event.target.matches('.pk-dialog')) event.preventDefault();
  }, true);
  document.addEventListener('input', function (event) {
    var dialog = closest(event, '.pk-dialog');
    if (dialog) dialog.dataset.dirty = '1';
    var filter = closest(event, '[data-pk-filter]');
    if (filter) filterTable(filter);
  });
  // Erst das Schließen verwirft den Merker: Lehnt der Server das Speichern ab, fragt der Dialog weiter nach.
  document.addEventListener('close', function (event) {
    if (event.target.matches && event.target.matches('.pk-dialog')) delete event.target.dataset.dirty;
  }, true);

  /* ---- Tabelle: suchen und sortieren ---- */
  function filterTable(input) {
    var table = document.querySelector(input.dataset.pkFilter);
    if (!table) return;
    var words = input.value.trim().toLowerCase();
    var shown = 0;
    Array.from(table.tBodies).forEach(function (body) {
      var hits = 0, head = body.querySelector('.pk-table__group');
      Array.from(body.rows).forEach(function (row) {
        if (row === head) return;
        row.hidden = words !== '' && !row.textContent.toLowerCase().includes(words);
        if (!row.hidden) hits++;
      });
      if (head) head.hidden = !hits; // eine Überschrift ohne Treffer geht mit
      shown += hits;
    });
    table.dispatchEvent(new CustomEvent('pk-filtered', { bubbles: true, detail: { shown: shown } }));
  }
  function sortTable(table, index, direction) {
    var up = direction === 'ascending';
    function value(row) { var cell = row.cells[index]; return cell ? cell.dataset.value || cell.textContent.trim() : ''; }
    Array.from(table.tHead.rows[0].cells).forEach(function (cell, i) { if (i === index) cell.setAttribute('aria-sort', direction); else cell.removeAttribute('aria-sort'); });
    // Mit Gruppen sortiert jede für sich, ihre Überschrift bleibt oben
    Array.from(table.tBodies).forEach(function (body) {
      Array.from(body.rows).filter(function (row) { return !row.classList.contains('pk-table__group'); }).sort(function (a, b) {
        return (up ? 1 : -1) * value(a).localeCompare(value(b), 'de', { numeric: true });
      }).forEach(function (row) { body.append(row); });
    });
  }

  /* ---- Reiter ---- */
  function selectTab(tab) {
    // Mehrere Reiter dürfen sich eine Fläche teilen: Die des gewählten bleibt immer sichtbar.
    var shown = document.getElementById(tab.getAttribute('aria-controls'));
    tab.closest('[role="tablist"]').querySelectorAll('[role="tab"]').forEach(function (other) {
      var on = other === tab;
      other.setAttribute('aria-selected', String(on));
      other.tabIndex = on ? 0 : -1;
      var panel = document.getElementById(other.getAttribute('aria-controls'));
      if (panel) panel.hidden = panel !== shown;
    });
  }
  document.addEventListener('keydown', function (event) {
    if (event.key === 'Escape') {
      if (document.querySelector('.pk-dialog[open]')) event.preventDefault();
      hideTip();
      document.querySelectorAll('.pk-menu[open]').forEach(function (menu) { menu.open = false; menu.querySelector('summary').focus(); });
      if (document.body.classList.contains('pk-menu-open')) toggleMenu(false);
      return;
    }
    var tab = closest(event, '.pk-tabs [role="tab"]');
    if (!tab || (event.key !== 'ArrowRight' && event.key !== 'ArrowLeft')) return;
    var tabs = Array.from(tab.parentNode.querySelectorAll('[role="tab"]'));
    var next = tabs[(tabs.indexOf(tab) + (event.key === 'ArrowRight' ? 1 : -1) + tabs.length) % tabs.length];
    selectTab(next);
    next.focus();
  });

  /* ---- Seitenleiste ---- */
  function toggleMenu(open) {
    var small = matchMedia('(max-width: 1023px)').matches;
    // Eingeklappt gilt auch für die nächste Seite, theme.js setzt es vor dem Zeichnen.
    var on = small ? document.body.classList.toggle('pk-menu-open', open) : document.documentElement.classList.toggle('pk-menu-collapsed', open);
    if (!small) try { localStorage.setItem('menu-eingeklappt', on ? '1' : '0'); } catch (e) { /* gesperrter Speicher */ }
    document.querySelectorAll('[data-pk-menu]').forEach(function (button) { button.setAttribute('aria-expanded', String(small ? on : !on)); });
  }

  /* ---- Klicks ---- */
  document.addEventListener('click', function (event) {
    var hit;
    document.querySelectorAll('.pk-menu[open]').forEach(function (menu) {
      if (!menu.contains(event.target) || closest(event, '.pk-menu__box a, .pk-menu__box button')) menu.open = false;
    });
    if (closest(event, '[data-pk-theme]')) {
      var dark = !document.documentElement.classList.contains('dark');
      try { localStorage.setItem('color-theme', dark ? 'dark' : 'light'); } catch (e) { /* gesperrter Speicher */ }
      document.documentElement.classList.toggle('dark', dark);
      document.documentElement.classList.toggle('light', !dark);
      document.dispatchEvent(new CustomEvent('pk-theme', { detail: { dark: dark } }));
    } else if (closest(event, '[data-pk-menu]')) {
      toggleMenu();
    } else if (closest(event, '.pk-scrim')) {
      toggleMenu(false);
    } else if ((hit = closest(event, '[data-pk-open]'))) {
      document.getElementById(hit.dataset.pkOpen).showModal();
    } else if ((hit = closest(event, '[data-pk-close]'))) {
      closeDialog(hit.closest('dialog'));
    } else if ((hit = closest(event, '.pk-segments button'))) {
      hit.parentNode.querySelectorAll('button').forEach(function (button) { button.setAttribute('aria-pressed', String(button === hit)); });
      hit.dispatchEvent(new CustomEvent('pk-change', { bubbles: true, detail: { value: hit.value || hit.textContent.trim() } }));
    } else if ((hit = closest(event, '.pk-tabs [role="tab"]'))) {
      selectTab(hit);
    } else if ((hit = closest(event, '.pk-switch:not([data-pk-remote])'))) {
      hit.setAttribute('aria-checked', String(hit.getAttribute('aria-checked') !== 'true'));
      hit.dispatchEvent(new CustomEvent('pk-change', { bubbles: true, detail: { value: hit.getAttribute('aria-checked') === 'true' } }));
    } else if ((hit = closest(event, '.pk-table th button:not([data-pk-remote])'))) {
      var column = hit.closest('th');
      sortTable(column.closest('table'), column.cellIndex, column.getAttribute('aria-sort') === 'ascending' ? 'descending' : 'ascending');
    } else if ((hit = closest(event, '[data-pk-password]'))) {
      var input = hit.parentNode.querySelector('input');
      input.type = input.type === 'password' ? 'text' : 'password';
      hit.setAttribute('aria-pressed', String(input.type === 'text'));
    } else if ((hit = closest(event, '[data-pk-secret]'))) {
      var secret = hit.closest('.pk-secret');
      setSecret(secret, hit.dataset.pkSecret, true);
      secret.dispatchEvent(new Event('input', { bubbles: true }));
    } else if ((hit = closest(event, '[data-pk-copy]'))) {
      copy(hit);
    }
  });
  // data-pk-copy="Text", oder leer: der Inhalt des <pre> daneben
  function copy(button) {
    var text = button.dataset.pkCopy || button.parentNode.querySelector('pre').textContent;
    navigator.clipboard.writeText(text).then(function () {
      tipFor(button, 'Kopiert');
    }, function () {
      toast('error', 'Der Browser erlaubt das Kopieren hier nicht. Markiere den Text und kopiere ihn von Hand.');
    });
  }

  /* ---- Kurzhinweis (data-pk-tip) ---- */
  var tip;
  function tipFor(target, text) {
    if (!tip || !tip.isConnected) { tip = make('div', 'pk-tip'); tip.setAttribute('role', 'tooltip'); document.body.append(tip); }
    tip.hidden = false;
    tip.textContent = text;
    raise(tip);
    var box = target.getBoundingClientRect();
    var own = tip.getBoundingClientRect();
    var top = box.top - own.height - 6;
    tip.style.top = (top < 4 ? box.bottom + 6 : top) + 'px';
    tip.style.left = Math.max(4, Math.min(innerWidth - own.width - 4, box.left + box.width / 2 - own.width / 2)) + 'px';
  }
  function hideTip() { if (tip) { if (tip.hidePopover && tip.matches(':popover-open')) tip.hidePopover(); tip.hidden = true; } }
  document.addEventListener('pointerover', function (event) {
    var target = closest(event, '[data-pk-tip]');
    if (target) tipFor(target, target.dataset.pkTip); else hideTip();
  });
  document.addEventListener('focusin', function (event) {
    var target = closest(event, '[data-pk-tip]');
    if (target && target.matches(':focus-visible')) tipFor(target, target.dataset.pkTip);
  });
  document.addEventListener('focusout', hideTip);
  document.addEventListener('scroll', hideTip, true);

  /* ---- Diagramm: <div class="pk-chart" data-pk-chart><script type="application/json">{…}</script></div> ----
   * { type: 'bars' | 'lines', label, labels: […], unit, max,
   *   series: [{ name, color: 'blue' | 'green' | 'yellow' | 'red' | 'gray', values: [Zahl oder null] }],
   *   extra: { name, values: [Zahl oder Text oder null] } }   steht beim Zeigen und in der Tabelle, wird nicht gezeichnet */
  // Reihenfolge im Stapel von unten: Blau und Grau trennen Grün von Rot (Rot-Grün-Schwäche).
  var STACK = ['green', 'blue', 'gray', 'yellow', 'red'];
  function svg(tag, attributes, text) {
    var node = document.createElementNS('http://www.w3.org/2000/svg', tag);
    Object.keys(attributes).forEach(function (name) { node.setAttribute(name, attributes[name]); });
    if (text !== undefined) node.textContent = text;
    return node;
  }
  function known(value) { return typeof value === 'number' && isFinite(value); }
  function seriesColor(color) { return 'var(--pk-' + (color === 'gray' ? 'muted' : STACK.includes(color) ? color : 'blue') + ')'; }
  function scale(data, values) {
    var low = Math.min.apply(null, values.concat(0));
    var top = data.max || Math.max.apply(null, values.concat(0)) || (low ? 0 : 1);
    var whole = values.every(function (v) { return v % 1 === 0; });
    var raw = (top - low) / 4;
    var power = Math.pow(10, Math.floor(Math.log10(raw)));
    var step = [1, 2, 2.5, 5, 10].map(function (n) { return n * power; }).find(function (n) { return n >= raw * 0.999; });
    if (whole) step = Math.max(1, step);
    if (whole && step % 1) step = Math.ceil(step);
    return { step: step, top: data.max || Math.ceil(top / step - 1e-9) * step, below: Math.ceil(-low / step - 1e-9) };
  }
  function chart(root, data) {
    var bars = data.type !== 'lines';
    var number = new Intl.NumberFormat(document.documentElement.lang || 'de', { maximumFractionDigits: 2 });
    function show(value) { return known(value) ? number.format(value) + (data.unit ? ' ' + data.unit : '') : 'keine Daten'; }
    var labels = data.labels || [];
    var extra = data.extra;
    function extraAt(i) { var value = extra.values[i]; return known(value) ? number.format(value) : value || 'keine Daten'; }
    var series = (data.series || []).slice();
    if (bars) series.sort(function (a, b) { return STACK.indexOf(a.color) - STACK.indexOf(b.color); });
    var old = root.querySelector('details');
    Array.from(root.children).forEach(function (child) { if (child.tagName !== 'SCRIPT') child.remove(); });
    root.classList.toggle('pk-chart--bars', bars);
    root.classList.toggle('pk-chart--lines', !bars);
    if (root.pkResize) root.pkResize.disconnect();
    if (!labels.length || !series.length) {
      var none = make('p', 'pk-muted');
      none.textContent = 'Noch keine Daten';
      root.append(none);
      return;
    }
    if (series.length > 1) {
      var legend = make('ul', 'pk-legend');
      series.forEach(function (one) {
        var item = make('li');
        item.textContent = one.name;
        item.style.setProperty('--pk-series', seriesColor(one.color));
        legend.append(item);
      });
      root.append(legend);
    }
    var box = make('div');
    var details = make('details', '', '<summary>Als Tabelle zeigen</summary><div class="pk-tablewrap" tabindex="0"><table class="pk-table"><thead><tr><th></th></tr></thead><tbody></tbody></table></div>');
    details.open = Boolean(old && old.open);
    details.querySelector('.pk-tablewrap').setAttribute('aria-label', (data.label || 'Diagramm') + ' als Tabelle');
    details.querySelector('.pk-tablewrap').setAttribute('role', 'region');
    details.querySelector('th').textContent = data.labelsName || 'Zeit';
    series.forEach(function (one) {
      var cell = make('th', 'pk-table__num');
      cell.textContent = one.name;
      details.querySelector('thead tr').append(cell);
    });
    if (extra) {
      var extraHead = make('th', 'pk-table__num');
      extraHead.textContent = extra.name;
      details.querySelector('thead tr').append(extraHead);
    }
    labels.forEach(function (label, i) {
      var row = make('tr');
      row.append(make('td'));
      row.firstChild.textContent = label;
      series.forEach(function (one) {
        var cell = make('td', 'pk-table__num');
        cell.textContent = show(one.values[i]);
        row.append(cell);
      });
      if (extra) {
        var more = make('td', 'pk-table__num');
        more.textContent = extraAt(i);
        row.append(more);
      }
      details.querySelector('tbody').append(row);
    });
    root.append(box, details);

    function draw() {
      var W = Math.max(200, box.clientWidth), H = 260, TOP = 10, BOTTOM = 28;
      // Säulen beginnen immer bei 0. Eine Linie darf darunter gehen, dann reicht die Achse mit.
      var all = bars
        ? labels.map(function (_, i) { return series.reduce(function (sum, one) { return sum + (known(one.values[i]) ? one.values[i] : 0); }, 0); })
        : series.reduce(function (list, one) { return list.concat(one.values.filter(known)); }, []);
      var axis = scale(data, all);
      var ticks = [];
      for (var n = -axis.below; n * axis.step <= axis.top + axis.step * 1e-4; n++) ticks.push(n * axis.step);
      var bottom = -axis.below * axis.step;
      var LEFT = Math.max.apply(null, ticks.map(function (t) { return show(t).length; })) * 7 + 12;
      var slot = (W - LEFT) / labels.length;
      function y(value) { return TOP + (H - TOP - BOTTOM) * (axis.top - Math.min(value, axis.top)) / (axis.top - bottom); }
      function x(i) { return LEFT + (i + 0.5) * slot; }
      var picture = svg('svg', { viewBox: '0 0 ' + W + ' ' + H, height: H, role: 'group', 'aria-label': data.label || 'Diagramm' });
      ticks.forEach(function (t) {
        picture.append(svg('line', { class: 'pk-chart__grid' + (axis.below && !t ? ' pk-chart__grid--zero' : ''), x1: LEFT, x2: W, y1: y(t), y2: y(t) }));
        picture.append(svg('text', { x: LEFT - 10, y: y(t) + 4, 'text-anchor': 'end' }, show(t)));
      });
      // Nur so viele Beschriftungen, wie nebeneinander passen
      var widest = Math.max.apply(null, labels.map(function (l) { return String(l).length; })) * 7 + 14;
      var every = Math.ceil(widest / slot);
      labels.forEach(function (label, i) {
        // Die letzte rückt vom Rand weg. Käme sie dabei der vorigen zu nah, fällt sie weg.
        var at = Math.min(x(i), W - widest / 2 + 7);
        if (i % every || (i && at - x(i - every) < widest - 7)) return;
        picture.append(svg('text', { x: at, y: H - 8, 'text-anchor': 'middle' }, label));
      });
      // Linien, die erste Reihe liegt oben. Eine Lücke in den Daten bleibt eine Lücke.
      if (!bars) series.slice().reverse().forEach(function (one) {
        var path = '';
        labels.forEach(function (_, i) {
          if (known(one.values[i])) path += (path && known(one.values[i - 1]) ? 'L' : 'M') + x(i).toFixed(1) + ' ' + y(one.values[i]).toFixed(1);
        });
        var line = svg('path', { class: 'pk-chart__line', d: path });
        line.style.setProperty('--pk-series', seriesColor(one.color));
        picture.append(line);
      });
      labels.forEach(function (label, i) {
        var lines = series.map(function (one) { return (series.length > 1 ? one.name + ': ' : '') + show(one.values[i]); });
        if (bars) lines.reverse();
        if (extra) lines.push(extra.name + ': ' + extraAt(i));
        var group = svg('g', { tabindex: i ? -1 : 0, role: 'img', 'aria-label': label + ': ' + lines.join(', '), 'data-pk-tip': label + '\n' + lines.join('\n') });
        group.append(svg('rect', { class: 'pk-chart__hit', x: (LEFT + i * slot).toFixed(1), y: TOP, width: slot.toFixed(1), height: H - TOP - BOTTOM }));
        if (bars) {
          var width = Math.min(24, slot * 0.64), left = x(i) - width / 2, sum = 0;
          var parts = series.filter(function (one) { return one.values[i] > 0; });
          parts.forEach(function (one, n) {
            var top = y(sum + one.values[i]), bottom = y(sum);
            if (n && bottom - top > 3) bottom -= 2;
            var height = Math.max(1, bottom - top), r = n === parts.length - 1 ? Math.min(3, height, width / 2) : 0;
            var part = svg('path', { class: 'pk-chart__fill', d: 'M' + left.toFixed(1) + ' ' + bottom.toFixed(1) + 'v' + (r - height).toFixed(1) + 'q0 ' + -r + ' ' + r + ' ' + -r + 'h' + (width - 2 * r).toFixed(1) + 'q' + r + ' 0 ' + r + ' ' + r + 'v' + (height - r).toFixed(1) + 'z' });
            part.style.setProperty('--pk-series', seriesColor(one.color));
            group.append(part);
            sum += one.values[i];
          });
        } else {
          group.append(svg('line', { class: 'pk-chart__cross', x1: x(i), x2: x(i), y1: TOP, y2: H - BOTTOM }));
          series.slice().reverse().forEach(function (one) {
            if (!known(one.values[i])) return;
            var alone = !known(one.values[i - 1]) && !known(one.values[i + 1]);
            var dot = svg('circle', { class: 'pk-chart__dot' + (alone ? ' pk-chart__dot--alone' : ''), cx: x(i), cy: y(one.values[i]), r: 5 });
            dot.style.setProperty('--pk-series', seriesColor(one.color));
            group.append(dot);
          });
        }
        picture.append(group);
      });
      box.replaceChildren(picture);
    }
    var width = box.clientWidth;
    draw();
    root.pkResize = new ResizeObserver(function () {
      if (box.clientWidth === width || !box.clientWidth) return;
      width = box.clientWidth;
      draw();
    });
    root.pkResize.observe(box);
  }
  // Ein Halt für die Tabulatortaste, die Pfeiltasten gehen von Wert zu Wert.
  document.addEventListener('keydown', function (event) {
    var group = closest(event, '.pk-chart g');
    if (!group || !['ArrowRight', 'ArrowLeft', 'Home', 'End'].includes(event.key)) return;
    event.preventDefault();
    var groups = Array.from(group.parentNode.querySelectorAll('g'));
    var at = groups.indexOf(group);
    var next = groups[event.key === 'Home' ? 0 : event.key === 'End' ? groups.length - 1 : Math.max(0, Math.min(groups.length - 1, at + (event.key === 'ArrowRight' ? 1 : -1)))];
    group.setAttribute('tabindex', -1);
    next.setAttribute('tabindex', 0);
    next.focus();
  });

  /* ---- Gemeinsames der Felder, die das Skript aufbaut ----
   * Das echte Feld bleibt im Formular und behält Name, Wert und Prüfung. Gezeichnet wird unseres. */
  function wrapField(control, className) {
    // Kopie eines schon gebauten Feldes (geklonte Zeile): die alte Hülle hat kein Verhalten
    var old = control.closest('.' + className);
    if (old) old.replaceWith(control);
    var wrap = make('div', className);
    wrap.style.cssText = control.style.cssText;
    control.removeAttribute('style');
    control.before(wrap);
    wrap.append(control);
    return wrap;
  }
  function nameOf(control, fallback) {
    var label = control.labels && control.labels[0];
    var words = label && label.cloneNode(true); // das Feld kann in der Beschriftung stecken
    if (words) words.querySelectorAll('select, input, button, .pk-combo, .pk-date, .pk-number').forEach(function (inner) { inner.remove(); });
    return (words && words.textContent.trim()) || control.getAttribute('aria-label') || fallback;
  }
  function mirror(control, shown) {
    ['aria-invalid', 'aria-describedby'].forEach(function (attribute) {
      if (control.hasAttribute(attribute)) shown.setAttribute(attribute, control.getAttribute(attribute)); else shown.removeAttribute(attribute);
    });
  }
  // Setzt die App den Wert selbst (feld.value = …), meldet der Browser das nicht.
  function watch(control, properties, sync) {
    var proto = Object.getPrototypeOf(control);
    properties.forEach(function (property) {
      var own = Object.getOwnPropertyDescriptor(proto, property);
      Object.defineProperty(control, property, { configurable: true, get: function () { return own.get.call(control); }, set: function (value) { own.set.call(control, value); sync(); } });
    });
  }
  // Gleicht die Hülle an, wenn die App das Feld auf anderem Weg geändert hat: feld.dispatchEvent(new Event('pk-sync')).
  function onSync(control, run) { control.addEventListener('pk-sync', function (event) { event.stopPropagation(); run(); }); }
  function fire(control, names) {
    names.forEach(function (name) { control.dispatchEvent(new Event(name, { bubbles: true })); });
  }
  function onReset(control, run) {
    if (control.form) control.form.addEventListener('reset', function () { setTimeout(run); });
  }
  // Aufklappendes Fenster an einem Feld. Mit width ist es eine Liste, die so hoch wird, wie Platz ist.
  function floating(wrap, anchor, box, options) {
    box.setAttribute('popover', 'manual');
    function place() {
      var at = anchor.getBoundingClientRect();
      var below = innerHeight - at.bottom - 12, above = at.top - 12;
      if (options.width) {
        box.style.width = Math.min(options.width(at.width), innerWidth - 16) + 'px';
        box.style.maxHeight = '320px';
      }
      var height = box.offsetHeight;
      var up = below < height && above > below;
      if (options.width) box.style.maxHeight = Math.min(320, up ? above : below) + 'px';
      if (options.width || height <= Math.max(below, above)) {
        box.style.top = up ? 'auto' : at.bottom + 4 + 'px';
        box.style.bottom = up ? innerHeight - at.top + 4 + 'px' : 'auto';
      } else {
        box.style.top = Math.max(8, innerHeight - height - 8) + 'px';
        box.style.bottom = 'auto';
      }
      box.style.left = Math.max(8, Math.min(at.left, innerWidth - box.offsetWidth - 8)) + 'px';
    }
    function isOpen() { return box.matches(':popover-open'); }
    function outside(event) { if (!wrap.contains(event.target)) close(); }
    function left(event) { if (event.relatedTarget && !wrap.contains(event.relatedTarget)) close(); }
    function scrolled(event) { if (!box.contains(event.target)) place(); }
    function listen(method) {
      document[method]('pointerdown', outside, true);
      document[method]('scroll', scrolled, true);
      window[method]('resize', place);
      wrap[method]('focusout', left);
    }
    function show() { box.showPopover(); listen('addEventListener'); }
    function close(focus) {
      if (!isOpen()) return;
      listen('removeEventListener');
      box.hidePopover();
      options.closed();
      if (focus) focus.focus();
    }
    return { show: show, close: close, place: place, isOpen: isOpen };
  }

  /* ---- Prüfung: die Meldung steht unter dem Feld statt in der Sprechblase des Browsers ----
   * Eigener Text: data-pk-error="…" am Feld. */
  var problemCount = 0, firstProblem = null;
  function plain(control, value) {
    return control.type === 'date' ? showDate(value) : control.type === 'number' ? Number(value).toLocaleString('de-DE') : value;
  }
  function problemText(control) {
    var is = control.validity, type = control.type;
    if (is.customError) return control.validationMessage;
    if (control.dataset.pkError) return control.dataset.pkError;
    if (is.valueMissing) return type === 'checkbox' ? 'Bitte ankreuzen.' : type === 'radio' || control.tagName === 'SELECT' ? 'Bitte etwas auswählen.' : type === 'file' ? 'Bitte eine Datei auswählen.' : 'Bitte ausfüllen.';
    if (is.badInput) return type === 'number' ? 'Bitte eine Zahl eingeben.' : 'Diese Eingabe ist nicht lesbar.';
    if (is.typeMismatch) return type === 'email' ? 'Das ist keine E-Mail-Adresse. Beispiel: name@example.com' : 'Das ist keine Webadresse. Beispiel: https://example.com';
    if (is.tooShort) return 'Bitte mindestens ' + control.minLength + ' Zeichen eingeben.';
    if (is.tooLong) return 'Bitte höchstens ' + control.maxLength + ' Zeichen eingeben.';
    if (is.rangeUnderflow || is.rangeOverflow) {
      if (control.min !== '' && control.max !== '') return 'Erlaubt ist ' + plain(control, control.min) + ' bis ' + plain(control, control.max) + '.';
      var day = type === 'date';
      return is.rangeUnderflow ? (day ? 'Frühestens ' : 'Mindestens ') + plain(control, control.min) + '.' : (day ? 'Spätestens ' : 'Höchstens ') + plain(control, control.max) + '.';
    }
    if (is.stepMismatch && type === 'number') {
      var step = Number(control.step) || 1, base = Number(control.min) || 0;
      if (step === 1) return 'Bitte eine ganze Zahl eingeben.';
      var near = base + Math.floor((Number(control.value) - base) / step) * step;
      return 'Nur Schritte von ' + plain(control, step) + ', zum Beispiel ' + plain(control, Number(near.toPrecision(12))) + ' oder ' + plain(control, Number((near + step).toPrecision(12))) + '.';
    }
    return 'Das Format stimmt nicht.' + (control.title ? ' ' + control.title : '');
  }
  function describe(control, id, on) {
    var ids = (control.getAttribute('aria-describedby') || '').split(/\s+/).filter(function (one) { return one && one !== id; });
    if (on) ids.push(id);
    if (ids.length) control.setAttribute('aria-describedby', ids.join(' ')); else control.removeAttribute('aria-describedby');
  }
  function complain(control) {
    var node = control.pkProblem;
    if (!node || !node.isConnected) {
      var field = control.closest('.pk-field'), check = control.closest('.pk-check');
      node = field && field.querySelector('[data-pk-problem]');
      if (node && !node.pkControls) { node.remove(); node = null; } // mitkopiert
      if (!node && control.type === 'radio') { // eine Meldung je Gruppe
        var first = Array.from(control.form ? control.form.elements : []).find(function (one) { return one.type === 'radio' && one.name === control.name && one.pkProblem; });
        node = first && first.pkProblem;
      }
      if (!node) {
        node = make('span', 'pk-error', icon('warn') + '<span></span>');
        node.id = 'pk-problem-' + (++problemCount);
        node.setAttribute('data-pk-problem', '');
        node.pkControls = [];
        if (field) field.append(node);
        else if (check) (check.querySelector('span') || check).append(node);
        else (control.closest('.pk-combo, .pk-date, .pk-number, .pk-file, .pk-inputwrap') || control).after(node);
      }
      node.pkControls.push(control);
      control.pkProblem = node;
      describe(control, node.id, true);
      control.pkMarked = control.getAttribute('aria-invalid') !== 'true';
      if (control.pkMarked) control.setAttribute('aria-invalid', 'true');
    }
    recheck(control);
  }
  function recheck(control) {
    var node = control.pkProblem;
    if (!node) return;
    node.pkControls = node.pkControls.filter(function (one) {
      if (one.isConnected && one.willValidate && !one.validity.valid) return true;
      describe(one, node.id, false);
      if (one.pkMarked) one.removeAttribute('aria-invalid');
      one.pkProblem = null;
      return false;
    });
    if (node.pkControls.length) node.lastChild.textContent = problemText(node.pkControls[0]); else node.remove();
  }
  document.addEventListener('invalid', function (event) {
    var control = event.target;
    if (!control.closest('.pk')) return;
    event.preventDefault();
    complain(control);
    if (firstProblem) return;
    firstProblem = control;
    setTimeout(function () { firstProblem.focus(); firstProblem = null; });
  }, true);
  ['input', 'change'].forEach(function (name) {
    document.addEventListener(name, function (event) {
      var control = event.target;
      if (control.type === 'radio' && control.form) control.form.querySelectorAll('input[type="radio"]').forEach(recheck); else recheck(control);
    }, true);
  });
  document.addEventListener('reset', function (event) {
    var form = event.target;
    setTimeout(function () {
      form.querySelectorAll('[data-pk-problem]').forEach(function (node) {
        (node.pkControls || []).forEach(function (one) {
          describe(one, node.id, false);
          if (one.pkMarked) one.removeAttribute('aria-invalid');
          one.pkProblem = null;
        });
        node.remove();
      });
    });
  });

  /* ---- Dropdown: jedes <select> auf der Seite. Der Wert bleibt im <select>. ----
   * Ab zehn Möglichkeiten mit Suche; data-pk-search="ja" oder "nein" legt es fest.
   * data-many: was bei multiple hinter der Zahl steht, zum Beispiel "Gruppen". */
  var comboCount = 0;
  function dropdown(select) {
    var name = nameOf(select, 'Auswahl');
    var focused = document.activeElement === select;
    var id = 'pk-combo-' + (++comboCount);
    var wrap = wrapField(select, 'pk-combo');
    var button = make('button', 'pk-input pk-combo__button', '<span></span>' + icon('chevron'));
    var popup = make('div', 'pk-popup', '<div class="pk-combo__search"><input class="pk-input" type="text" autocomplete="off" spellcheck="false" placeholder="Suchen …" role="combobox" aria-autocomplete="list" aria-expanded="true"></div><ul class="pk-combo__list" role="listbox"></ul>');
    var search = popup.querySelector('input');
    var list = popup.querySelector('ul');
    var items = [];
    var active = 0;
    var searching = false;
    var typed = '', typedAt = 0;
    select.classList.forEach(function (one) { button.classList.add(one); });
    wrap.append(button, popup);
    select.tabIndex = -1;
    select.setAttribute('aria-hidden', 'true');
    button.type = 'button';
    var pop = floating(wrap, button, popup, {
      width: function (own) { return Math.max(own, searching ? 220 : 160); },
      closed: function () { button.setAttribute('aria-expanded', 'false'); button.removeAttribute('aria-activedescendant'); }
    });
    list.id = id;
    if (select.multiple) list.setAttribute('aria-multiselectable', 'true');
    [['role', 'combobox'], ['aria-haspopup', 'listbox'], ['aria-expanded', 'false'], ['aria-controls', id], ['aria-label', name]].forEach(function (pair) { button.setAttribute(pair[0], pair[1]); });
    search.setAttribute('aria-controls', id);
    search.setAttribute('aria-label', name + ' durchsuchen');
    list.setAttribute('aria-label', name);

    function sync() {
      var chosen = Array.from(select.selectedOptions).filter(function (option) { return option.value !== ''; });
      var text = button.firstChild;
      var empty = Array.from(select.options).find(function (option) { return option.value === ''; });
      text.className = chosen.length ? '' : 'empty';
      text.textContent = chosen.length > 1 ? chosen.length + ' ' + (select.dataset.many || 'ausgewählt') : chosen.length ? chosen[0].textContent : select.dataset.placeholder || (empty && empty.textContent) || 'Bitte wählen';
      button.disabled = select.disabled; // ein gesperrtes fieldset sperrt den Knopf von selbst
      wrap.hidden = select.hidden;
      mirror(select, button);
    }
    function mark(target, text, words) {
      var at = words ? text.toLowerCase().indexOf(words) : -1;
      if (at < 0) { target.textContent = text; return; }
      var hit = make('mark');
      hit.textContent = text.slice(at, at + words.length);
      target.append(text.slice(0, at), hit, text.slice(at + words.length));
    }
    function render() {
      var words = search.value.trim().toLowerCase();
      var group = null;
      list.replaceChildren();
      items = Array.from(select.options).filter(function (option) {
        return !option.hidden && (option.value !== '' || (!words && !select.multiple && !select.required)) && (option.textContent + ' ' + (option.dataset.hint || '')).toLowerCase().includes(words);
      });
      items.forEach(function (option, i) {
        var parent = option.parentNode.tagName === 'OPTGROUP' ? option.parentNode : null;
        if (parent !== group) {
          group = parent;
          if (parent) {
            var head = make('li', 'pk-combo__head');
            head.setAttribute('role', 'presentation');
            head.textContent = parent.label;
            list.append(head);
          }
        }
        var row = make('li', 'pk-combo__option', icon('check') + '<span></span>');
        row.id = id + '-' + i;
        row.dataset.index = i;
        row.setAttribute('role', 'option');
        row.setAttribute('aria-selected', String(option.selected));
        if (blocked(option)) row.setAttribute('aria-disabled', 'true');
        mark(row.querySelector('span'), option.textContent.trim(), words);
        if (option.dataset.hint) { var hint = make('small'); hint.textContent = option.dataset.hint; row.append(hint); }
        list.append(row);
      });
      if (!items.length) {
        var none = make('li', 'pk-combo__none');
        none.setAttribute('role', 'presentation');
        none.textContent = 'Keine Treffer';
        list.append(none);
      }
      if (items[active] && blocked(items[active])) step(1); else move(active, true);
    }
    function blocked(option) { return option.disabled || (option.parentNode.tagName === 'OPTGROUP' && option.parentNode.disabled); }
    function step(by) {
      var to = active + by;
      while (items[to] && blocked(items[to])) to += by;
      move(items[to] ? to : active, true);
    }
    function move(to, scroll) {
      active = Math.max(0, Math.min(items.length - 1, to));
      list.querySelectorAll('.pk-combo__option').forEach(function (row, i) {
        row.classList.toggle('active', i === active);
        if (i === active && scroll) row.scrollIntoView({ block: 'nearest' });
      });
      var field = searching ? search : button;
      if (items.length) field.setAttribute('aria-activedescendant', id + '-' + active); else field.removeAttribute('aria-activedescendant');
    }
    function open() {
      if (pop.isOpen() || button.matches(':disabled')) return;
      search.value = '';
      searching = select.dataset.pkSearch ? select.dataset.pkSearch !== 'nein' : select.options.length >= 10;
      search.parentNode.hidden = !searching;
      pop.show();
      render();
      pop.place();
      move(Math.max(0, items.findIndex(function (option) { return option.selected; })), true);
      if (searching) search.focus(); else button.focus();
      button.setAttribute('aria-expanded', 'true');
    }
    function close() { pop.close(button); }
    function choose(option) {
      if (!option || blocked(option)) return;
      option.selected = select.multiple ? !option.selected : true;
      fire(select, ['input', 'change']);
      if (select.multiple) render(); else close();
    }

    button.addEventListener('click', function () { if (pop.isOpen()) close(); else open(); });
    // Anfangsbuchstaben springen zur passenden Zeile, derselbe Buchstabe noch einmal zur nächsten.
    function jump(letter) {
      var now = Date.now();
      typed = now - typedAt < 700 ? typed + letter : letter;
      typedAt = now;
      var same = typed.split('').every(function (one) { return one === typed[0]; });
      var words = same ? typed[0] : typed;
      for (var n = same ? 1 : 0; n <= items.length; n++) {
        var i = (active + n) % items.length;
        if (items[i] && !blocked(items[i]) && items[i].textContent.trim().toLowerCase().startsWith(words)) { move(i, true); return; }
      }
    }
    // Tasten in der offenen Liste, mit und ohne Suche gleich
    function keys(event) {
      if (event.key === 'ArrowDown') { event.preventDefault(); step(1); }
      else if (event.key === 'ArrowUp') { event.preventDefault(); step(-1); }
      else if (event.key === 'Enter') { event.preventDefault(); choose(items[active]); }
      else if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close(); }
      else if (event.key === 'Tab') close();
      else return false;
      return true;
    }
    button.addEventListener('keyup', function (event) { if (event.key === ' ') event.preventDefault(); });
    button.addEventListener('keydown', function (event) {
      if (event.ctrlKey || event.metaKey || event.altKey) return;
      var letter = event.key.length === 1 && event.key !== ' ';
      if (!pop.isOpen()) {
        if (['ArrowDown', 'ArrowUp', 'Enter', ' '].includes(event.key)) { event.preventDefault(); open(); }
        else if (letter) { open(); if (!searching) jump(event.key.toLowerCase()); } // sonst landet der Buchstabe in der Suche
        return;
      }
      if (keys(event)) return;
      if (event.key === ' ') { event.preventDefault(); choose(items[active]); }
      else if (event.key === 'Home') { event.preventDefault(); active = -1; step(1); }
      else if (event.key === 'End') { event.preventDefault(); active = items.length; step(-1); }
      else if (letter) jump(event.key.toLowerCase());
    });
    // Die Suche ist keine Eingabe ins Formular: Der Dialog darf sie nicht als Änderung zählen.
    search.addEventListener('input', function (event) { event.stopPropagation(); active = 0; render(); });
    search.addEventListener('change', function (event) { event.stopPropagation(); });
    search.addEventListener('keydown', function (event) { if (!event.isComposing) keys(event); });
    list.addEventListener('pointerdown', function (event) { event.preventDefault(); });
    list.addEventListener('pointermove', function (event) {
      var row = closest(event, '.pk-combo__option');
      if (row && Number(row.dataset.index) !== active && !blocked(items[row.dataset.index])) move(Number(row.dataset.index));
    });
    list.addEventListener('click', function (event) {
      var row = closest(event, '.pk-combo__option');
      if (row) choose(items[row.dataset.index]);
    });
    select.addEventListener('focus', function () { button.focus(); }); // Klick auf die Beschriftung, Pflichtfeld leer
    select.addEventListener('change', sync);
    onReset(select, sync);
    new MutationObserver(sync).observe(select, { childList: true, subtree: true, attributes: true, attributeFilter: ['disabled', 'hidden', 'aria-invalid', 'aria-describedby', 'selected'] });
    watch(select, ['value', 'selectedIndex'], sync);
    // Bibliotheken wie Alpine wählen die Möglichkeiten einzeln aus (option.selected = …).
    var known = new WeakSet(), waiting = false;
    function later() {
      if (waiting) return;
      waiting = true;
      queueMicrotask(function () { waiting = false; sync(); });
    }
    function watchOptions() {
      Array.from(select.options).forEach(function (option) { if (!known.has(option)) { known.add(option); watch(option, ['selected'], later); } });
    }
    new MutationObserver(watchOptions).observe(select, { childList: true, subtree: true });
    watchOptions();
    onSync(select, sync);
    sync();
    if (focused) button.focus();
  }

  /* ---- Datum und Uhrzeit: jedes <input type="date"> und <input type="time"> ----
   * Tippen geht immer (24.12.2026, 24.12., 24122026, 7:30, 730), der Knopf öffnet Kalender oder Uhrzeit. */
  function two(number) { return String(number).padStart(2, '0'); }
  function isoDate(day) { return String(day.getFullYear()).padStart(4, '0') + '-' + two(day.getMonth() + 1) + '-' + two(day.getDate()); }
  function toDay(value) {
    var part = /^(\d{4})-(\d\d)-(\d\d)$/.exec(value);
    return part && new Date(Number(part[1]), part[2] - 1, Number(part[3]), 12);
  }
  function showDate(value) { var part = value.split('-'); return part.length === 3 ? part[2] + '.' + part[1] + '.' + part[0] : ''; }
  function readDate(text) {
    var part = /^(\d{4})-(\d\d)-(\d\d)$/.exec(text), year, month, date;
    if (part) { year = part[1]; month = part[2]; date = part[3]; } else {
      part = /^(\d{1,2})\.\s*(\d{1,2})\.?\s*(\d{4}|\d{2})?$/.exec(text) || /^(\d\d)(\d\d)(\d{4}|\d{2})$/.exec(text);
      if (!part) return null;
      date = part[1]; month = part[2]; year = part[3] || String(new Date().getFullYear());
      if (year.length === 2) year = '20' + year;
    }
    var day = new Date(Number(year), month - 1, Number(date), 12);
    return day.getMonth() === month - 1 && day.getDate() === Number(date) && day.getFullYear() === Number(year) ? isoDate(day) : null;
  }
  function showTime(value) { return value.replace(/^(\d\d:\d\d):00(\.0+)?$/, '$1'); }
  function readTime(text) {
    var part = /^(\d{1,2})(?:[:.,]?(\d\d))?(?::(\d\d))?$/.exec(text);
    if (!part || part[1] > 23 || (part[2] || 0) > 59 || (part[3] || 0) > 59) return null;
    return two(part[1]) + ':' + (part[2] || '00') + (part[3] && part[3] !== '00' ? ':' + part[3] : '');
  }
  function dateField(input) {
    var time = input.type === 'time';
    var read = time ? readTime : readDate, show = time ? showTime : showDate;
    var name = nameOf(input, time ? 'Uhrzeit' : 'Datum');
    var focused = document.activeElement === input;
    var wrap = wrapField(input, 'pk-date');
    var text = make('input', 'pk-input');
    var button = make('button', 'pk-iconbtn', icon(time ? 'clock' : 'calendar'));
    var box = make('div', 'pk-popup ' + (time ? 'pk-clock' : 'pk-calendar'));
    var back = null; // wohin der Fokus nach dem Schließen geht
    input.classList.forEach(function (one) { text.classList.add(one); });
    wrap.append(text, button, box);
    input.tabIndex = -1;
    input.setAttribute('aria-hidden', 'true');
    text.type = 'text';
    text.autocomplete = 'off';
    text.inputMode = 'numeric';
    text.placeholder = time ? 'HH:MM' : 'TT.MM.JJJJ';
    text.setAttribute('aria-label', name);
    button.type = 'button';
    button.setAttribute('aria-label', name + (time ? ': Uhrzeit wählen' : ': Kalender öffnen'));
    button.setAttribute('aria-haspopup', 'dialog');
    button.setAttribute('aria-expanded', 'false');
    box.setAttribute('role', 'dialog');
    box.setAttribute('aria-label', name);
    var pop = floating(wrap, text, box, { closed: function () { button.setAttribute('aria-expanded', 'false'); } });

    function sync(force) {
      // Halb Getipptes bleibt stehen, solange es dem Wert nicht widerspricht.
      if (force === true || (read(text.value.trim()) || '') !== (time ? showTime(input.value) : input.value)) text.value = show(input.value);
      if (force === true || input.value) input.setCustomValidity('');
      text.disabled = input.disabled;
      text.readOnly = input.readOnly;
      button.disabled = input.disabled || input.readOnly;
      wrap.hidden = input.hidden;
      if (input.required) text.setAttribute('aria-required', 'true'); else text.removeAttribute('aria-required');
      mirror(input, text);
    }
    function set(value) {
      if (value === input.value) return;
      input.value = value;
      fire(input, ['input', 'change']);
    }
    function pick(value) { set(value); sync(true); recheck(input); }

    text.addEventListener('input', function (event) {
      event.stopPropagation();
      if ((event.inputType || '').startsWith('insert') && text.selectionStart === text.value.length) {
        var mark = time ? ':' : '.';
        if (time ? /^([01]\d|2[0-3])$/.test(text.value) : /^\d\d$|^\d{1,2}\.\d\d$/.test(text.value)) text.value += mark;
        text.value = text.value.replace(time ? /[:.,]{2,}/ : /\.{2,}/, mark); // selbst getippter Punkt nach dem gesetzten
      }
      var value = (time ? /^\d\d:\d\d$/ : /^\d{1,2}\.\d{1,2}\.\d{4}$/).test(text.value) && read(text.value);
      if (value) set(value);
    });
    text.addEventListener('change', function (event) {
      event.stopPropagation();
      var raw = text.value.trim(), value = raw === '' ? '' : read(raw);
      if (value !== null) { pick(value); if (value && !input.validity.valid) complain(input); return; }
      set('');
      text.value = raw;
      input.setCustomValidity(time ? 'Diese Uhrzeit gibt es nicht. Beispiel: 07:30' : 'Dieses Datum gibt es nicht. Beispiel: 24.12.2026');
      complain(input);
    });
    text.addEventListener('keydown', function (event) {
      if (event.key !== 'ArrowDown' || pop.isOpen()) return;
      event.preventDefault();
      open();
    });
    button.addEventListener('click', function () { if (pop.isOpen()) pop.close(back); else open(); });
    box.addEventListener('keydown', function (event) {
      if (event.key !== 'Escape') return;
      event.preventDefault();
      event.stopPropagation();
      pop.close(back);
    });
    function open() {
      if (button.matches(':disabled')) return;
      back = document.activeElement === text ? text : button;
      if (back === text) text.blur(); // Getipptes erst übernehmen
      pop.show();
      start();
      pop.place();
      button.setAttribute('aria-expanded', 'true');
    }
    var start = time ? clock(input, box, pick, function () { pop.close(back); }) : calendar(input, box, pick, function () { pop.close(back); });

    Array.from(input.labels || []).forEach(function (label) {
      label.addEventListener('click', function (event) {
        if (event.target.closest('button, input')) return;
        event.preventDefault();
        if (!wrap.contains(event.target)) text.focus();
      });
    });
    input.addEventListener('focus', function () { text.focus(); });
    input.addEventListener('change', sync);
    onReset(input, function () { sync(true); });
    new MutationObserver(sync).observe(input, { attributes: true, attributeFilter: ['disabled', 'readonly', 'required', 'hidden', 'value', 'aria-invalid', 'aria-describedby'] });
    watch(input, ['value', 'valueAsDate', 'valueAsNumber'], sync);
    onSync(input, sync);
    sync(true);
    if (focused) text.focus();
  }
  function calendar(input, box, pick, close) {
    box.innerHTML = '<div class="pk-calendar__head"><button type="button" class="pk-iconbtn" aria-label="Voriger Monat">' + icon('chevron') + '</button><b aria-live="polite"></b><button type="button" class="pk-iconbtn" aria-label="Nächster Monat">' + icon('chevron') + '</button></div>' +
      '<table role="grid"><thead><tr>' + ['Montag', 'Dienstag', 'Mittwoch', 'Donnerstag', 'Freitag', 'Samstag', 'Sonntag'].map(function (day) { return '<th scope="col" abbr="' + day + '">' + day.slice(0, 2) + '</th>'; }).join('') + '</tr></thead><tbody></tbody></table>' +
      '<div class="pk-calendar__foot"><button type="button" class="pk-link">Heute</button><button type="button" class="pk-link">Leeren</button></div>';
    var title = box.querySelector('b'), body = box.querySelector('tbody');
    var turn = box.querySelectorAll('.pk-calendar__head button'), foot = box.querySelectorAll('.pk-calendar__foot button');
    var cursor;
    function allowed(value) { return (!input.min || value >= input.min) && (!input.max || value <= input.max); }
    function months(day, by) {
      var last = new Date(day.getFullYear(), day.getMonth() + by + 1, 0, 12);
      return new Date(last.getFullYear(), last.getMonth(), Math.min(day.getDate(), last.getDate()), 12);
    }
    function days(day, by) { return new Date(day.getFullYear(), day.getMonth(), day.getDate() + by, 12); }
    function draw(focus) {
      var now = isoDate(new Date()), at = isoDate(cursor);
      var day = new Date(cursor.getFullYear(), cursor.getMonth(), 1, 12);
      day = days(day, -((day.getDay() + 6) % 7));
      title.textContent = cursor.toLocaleDateString('de-DE', { month: 'long', year: 'numeric' });
      body.replaceChildren();
      for (var week = 0; week < 6; week++) {
        var row = make('tr');
        for (var n = 0; n < 7; n++, day = days(day, 1)) {
          var value = isoDate(day), cell = make('td'), one = make('button');
          one.type = 'button';
          one.dataset.day = value;
          one.textContent = day.getDate();
          one.tabIndex = value === at ? 0 : -1;
          one.setAttribute('aria-label', day.toLocaleDateString('de-DE', { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' }));
          if (day.getMonth() !== cursor.getMonth()) one.className = 'other';
          if (value === now) one.setAttribute('aria-current', 'date');
          if (!allowed(value)) one.setAttribute('aria-disabled', 'true');
          cell.setAttribute('role', 'gridcell');
          cell.setAttribute('aria-selected', String(value === input.value));
          cell.append(one);
          row.append(cell);
        }
        body.append(row);
      }
      foot[0].hidden = !allowed(now);
      foot[1].hidden = input.required || !input.value;
      if (focus) body.querySelector('[tabindex="0"]').focus();
    }
    function choose(value) { if (allowed(value)) { pick(value); close(); } }
    turn[0].addEventListener('click', function () { cursor = months(cursor, -1); draw(); });
    turn[1].addEventListener('click', function () { cursor = months(cursor, 1); draw(); });
    foot[0].addEventListener('click', function () { choose(isoDate(new Date())); });
    foot[1].addEventListener('click', function () { pick(''); close(); });
    body.addEventListener('click', function (event) {
      var one = closest(event, 'button');
      if (one) choose(one.dataset.day);
    });
    body.addEventListener('keydown', function (event) {
      var week = (cursor.getDay() + 6) % 7, year = event.shiftKey ? 12 : 1;
      var to = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7, Home: -week, End: 6 - week }[event.key];
      if (event.key === 'PageUp') cursor = months(cursor, -year);
      else if (event.key === 'PageDown') cursor = months(cursor, year);
      else if (to !== undefined) cursor = days(cursor, to);
      else return;
      event.preventDefault();
      draw(true);
    });
    return function () {
      var now = isoDate(new Date());
      cursor = toDay(input.value) || toDay(input.min && now < input.min ? input.min : input.max && now > input.max ? input.max : now);
      draw(true);
    };
  }
  function clock(input, box, pick, close) {
    var lists = ['Stunde', 'Minute'].map(function (label, column) {
      var part = make('div', '', '<b aria-hidden="true">' + label + '</b><ul role="listbox" tabindex="0"></ul>');
      var list = part.querySelector('ul');
      list.setAttribute('aria-label', label);
      box.append(part);
      list.addEventListener('click', function (event) {
        var row = closest(event, 'li');
        if (!row) return;
        choose(column, row.textContent);
        if (column === 1) close(); else lists[1].focus();
      });
      list.addEventListener('keydown', function (event) {
        var rows = Array.from(list.children);
        var at = rows.findIndex(function (row) { return row.getAttribute('aria-selected') === 'true'; });
        var to = { ArrowDown: at + 1, ArrowUp: at < 0 ? 0 : at - 1, Home: 0, End: rows.length - 1 }[event.key];
        if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); close(); return; }
        if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') { event.preventDefault(); lists[event.key === 'ArrowLeft' ? 0 : 1].focus(); return; }
        if (to === undefined) return;
        event.preventDefault();
        if (rows[to]) choose(column, rows[to].textContent);
      });
      return list;
    });
    function parts() { return input.value ? input.value.split(':') : ['', '']; }
    function choose(column, text) {
      var now = parts();
      now[column] = text;
      pick((now[0] || '00') + ':' + (now[1] || '00'));
      draw();
    }
    function draw() {
      var now = parts(), step = Math.max(5, Math.round(Number(input.step) / 60) || 5), minutes = [];
      for (var minute = 0; minute < 60; minute++) if (minute % step === 0 || two(minute) === now[1]) minutes.push(two(minute));
      [Array.from({ length: 24 }, function (_, hour) { return two(hour); }), minutes].forEach(function (values, column) {
        var list = lists[column], before = list.scrollTop, chosen = null;
        list.replaceChildren();
        list.removeAttribute('aria-activedescendant');
        values.forEach(function (value) {
          var row = make('li');
          row.id = list.dataset.id + '-' + value;
          row.textContent = value;
          row.setAttribute('role', 'option');
          row.setAttribute('aria-selected', String(value === now[column]));
          if (value === now[column]) chosen = row;
          list.append(row);
        });
        list.scrollTop = before;
        if (!chosen) return;
        list.setAttribute('aria-activedescendant', chosen.id);
        var top = chosen.offsetTop - list.offsetTop;
        if (top < list.scrollTop || top + chosen.offsetHeight > list.scrollTop + list.clientHeight) list.scrollTop = top - (list.clientHeight - chosen.offsetHeight) / 2;
      });
    }
    lists.forEach(function (list) { list.dataset.id = 'pk-clock-' + (++clockCount); });
    return function () { draw(); lists[0].focus(); };
  }
  var clockCount = 0;

  /* ---- Zahl: jedes <input type="number"> bekommt Minus und Plus, gedrückt halten zählt weiter ---- */
  function numberField(input) {
    var name = nameOf(input, 'Wert');
    var focused = document.activeElement === input;
    var wrap = wrapField(input, 'pk-number');
    input.classList.add('pk-input');
    var before, timer;
    function step(by) {
      var old = input.value;
      if (input.step === 'any') {
        var next = (Number(old) || 0) + by;
        if (input.min !== '') next = Math.max(next, Number(input.min));
        if (input.max !== '') next = Math.min(next, Number(input.max));
        input.value = String(Number(next.toPrecision(12)));
      } else if (by > 0) input.stepUp(); else input.stepDown();
      if (input.value !== old) fire(input, ['input']);
    }
    function stop() {
      if (!timer) return;
      clearTimeout(timer);
      timer = null;
      if (input.value !== before) fire(input, ['change']);
    }
    var buttons = [-1, 1].map(function (by) {
      var button = make('button', 'pk-iconbtn', icon(by < 0 ? 'minus' : 'plus'));
      button.type = 'button';
      button.tabIndex = -1; // mit der Tastatur zählen die Pfeiltasten im Feld
      button.setAttribute('aria-label', name + (by < 0 ? ' verringern' : ' erhöhen'));
      function hold(wait) { timer = setTimeout(function () { step(by); hold(60); }, wait); }
      button.addEventListener('pointerdown', function (event) {
        if (event.button !== 0) return;
        event.preventDefault();
        before = input.value;
        step(by);
        hold(400);
      });
      ['pointerup', 'pointerleave', 'pointercancel'].forEach(function (end) { button.addEventListener(end, stop); });
      button.addEventListener('contextmenu', function (event) { if (timer) event.preventDefault(); }); // langes Drücken am Telefon
      button.addEventListener('click', function (event) { // ohne Zeiger, zum Beispiel Vorlesehilfe
        if (event.detail !== 0) return;
        before = input.value;
        step(by);
        if (input.value !== before) fire(input, ['change']);
      });
      wrap.append(button);
      return button;
    });
    function sync() {
      wrap.hidden = input.hidden;
      buttons.forEach(function (button) { button.disabled = input.disabled || input.readOnly; });
      if (input.disabled || input.readOnly) stop();
    }
    new MutationObserver(sync).observe(input, { attributes: true, attributeFilter: ['disabled', 'readonly', 'hidden'] });
    onSync(input, sync);
    sync();
    if (focused) input.focus();
  }

  /* ---- Datei: jedes sichtbare <input type="file"> wird ein Feld zum Klicken und Hineinziehen ---- */
  var FILE_KINDS = { 'image/*': 'Bilder', 'image/png': 'PNG', 'image/jpeg': 'JPG', 'image/svg+xml': 'SVG', 'image/webp': 'WebP', 'application/pdf': 'PDF', 'text/csv': 'CSV', 'application/json': 'JSON', 'application/zip': 'ZIP' };
  function fileSize(bytes) {
    var unit = bytes < 1000 ? [1, 'Byte'] : bytes < 1e6 ? [1e3, 'KB'] : bytes < 1e9 ? [1e6, 'MB'] : [1e9, 'GB'];
    return (bytes / unit[0]).toLocaleString('de-DE', { maximumFractionDigits: unit[0] < 1e6 ? 0 : 1 }) + ' ' + unit[1];
  }
  function fileField(input) {
    var wrap = wrapField(input, 'pk-file');
    var zone = make('div', 'pk-file__zone', icon('upload') + '<span><span class="pk-file__text"><b></b><span> oder hierher ziehen</span></span><small></small></span>');
    var list = make('ul', 'pk-file__list');
    var wrong = make('span', 'pk-error', icon('warn') + '<span></span>');
    var rejected = false;
    wrong.setAttribute('role', 'alert');
    wrong.hidden = true;
    wrap.append(zone, list, wrong);
    zone.append(input);
    if (!input.title) input.title = ''; // sonst zeigt der Browser seinen eigenen Hinweis

    function kinds() { return input.accept.split(',').map(function (one) { return one.trim().toLowerCase(); }).filter(Boolean); }
    function kindNames() { return kinds().map(function (one) { return one[0] === '.' ? one : FILE_KINDS[one]; }).filter(Boolean).join(', '); }
    // Beim Hineinziehen achtet der Browser nicht auf accept.
    function fits(file) {
      var all = kinds(), type = file.type || 'application/octet-stream';
      return !all.length || all.some(function (one) {
        return one[0] === '.' ? file.name.toLowerCase().endsWith(one) : one.endsWith('/*') ? type.startsWith(one.slice(0, -1)) : type === one;
      });
    }
    function sync() {
      var files = Array.from(input.files);
      zone.querySelector('b').textContent = input.multiple ? 'Dateien auswählen' : files.length ? 'Andere Datei auswählen' : 'Datei auswählen';
      zone.querySelector('small').textContent = kindNames();
      zone.querySelector('small').hidden = !kindNames();
      wrap.hidden = input.hidden;
      list.hidden = !files.length;
      list.replaceChildren();
      files.forEach(function (file) {
        var row = make('li', '', icon('check') + '<span></span><small></small><button type="button" class="pk-iconbtn">' + icon('x') + '</button>');
        var remove = row.querySelector('button');
        row.querySelector('span').textContent = file.name;
        row.querySelector('small').textContent = fileSize(file.size);
        remove.setAttribute('aria-label', file.name + ' entfernen');
        remove.disabled = input.disabled;
        remove.addEventListener('click', function () {
          var rest = new DataTransfer();
          files.forEach(function (one) { if (one !== file) rest.items.add(one); });
          input.files = rest.files;
          fire(input, ['input', 'change']);
          input.focus();
        });
        list.append(row);
      });
    }
    // Vor der App prüfen: eine unpassende Datei kommt dort nie an.
    ['input', 'change'].forEach(function (name) {
      wrap.addEventListener(name, function (event) {
        if (event.target !== input) return;
        var bad = Array.from(input.files).find(function (file) { return !fits(file); });
        if (bad) {
          rejected = true;
          input.value = '';
          wrong.lastChild.textContent = bad.name + ' passt nicht. Erlaubt: ' + (kindNames() || input.accept) + '.';
          wrong.hidden = false;
        } else if (!rejected) wrong.hidden = true;
        if (rejected) event.stopImmediatePropagation();
        if (name === 'change') rejected = false;
        sync();
      }, true);
    });
    input.addEventListener('dragenter', function () { zone.classList.add('over'); });
    ['dragleave', 'drop'].forEach(function (name) { input.addEventListener(name, function () { zone.classList.remove('over'); }); });
    onReset(input, function () { wrong.hidden = true; sync(); });
    new MutationObserver(sync).observe(input, { attributes: true, attributeFilter: ['disabled', 'hidden', 'accept', 'multiple'] });
    watch(input, ['value', 'files'], sync);
    sync();
  }

  /* ---- Mehrzeiliges Feld: wächst mit dem Text, der Ziehgriff entfällt ---- */
  function textArea(area) {
    if (area.rows > 2) area.style.minHeight = 'calc(' + area.rows + 'lh + 18px)';
    if (CSS.supports('field-sizing', 'content')) return;
    function grow() {
      if (!area.offsetParent) return; // noch nicht zu sehen
      area.style.height = 'auto';
      area.style.height = area.scrollHeight + 2 + 'px';
    }
    ['input', 'focus'].forEach(function (name) { area.addEventListener(name, grow); });
    onReset(area, grow);
    grow();
  }

  /* ---- Gespeichertes Passwort: data-state set | edit | cleared ----
   * Nur Felder des sichtbaren Zustands werden abgeschickt: gar keins = unverändert. */
  function setSecret(root, state, focus) {
    root.dataset.state = state;
    ['set', 'edit', 'cleared'].forEach(function (name) {
      var part = root.querySelector('.pk-secret__' + name);
      if (!part) return;
      part.querySelectorAll('input').forEach(function (input) {
        input.disabled = name !== state;
        if (name === 'edit' && name !== state) input.value = '';
      });
      if (name === state && focus) part.querySelector('input:not([type="hidden"]), button').focus();
    });
  }
  document.addEventListener('reset', function (event) {
    event.target.querySelectorAll('.pk-secret').forEach(function (root) { if (root.querySelector('.pk-secret__set')) setSecret(root, 'set'); });
  });

  /* ---- Menüpunkt mit Unterpunkten: merkt sich offen oder zu (data-pk-remember="name") ---- */
  document.addEventListener('toggle', function (event) {
    var name = event.target.dataset && event.target.dataset.pkRemember;
    if (!name) return;
    try { localStorage.setItem('pk95-menu-' + name, event.target.open ? '1' : '0'); } catch (e) { /* gesperrter Speicher */ }
  }, true);
  function recall(details) {
    if (details.querySelector('[aria-current="page"]')) { details.open = true; return; }
    try {
      var stored = localStorage.getItem('pk95-menu-' + details.dataset.pkRemember);
      if (stored) details.open = stored === '1';
    } catch (e) { /* gesperrter Speicher */ }
  }

  /* ---- Verbindung: Hinweis unter der Kopfleiste, solange der Server nicht antwortet ----
   * Geprüft wird, wenn der Browser offline meldet oder die App checkConnection() ruft, danach alle
   * 5 Sekunden. Ist der Server wieder da, verschwindet der Hinweis und pk-online wird gemeldet. */
  var lost = null, checking = false, nextCheck;
  function checkConnection() {
    if (checking) return;
    checking = true;
    clearTimeout(nextCheck);
    fetch(SELF, { method: 'HEAD', cache: 'no-store', signal: AbortSignal.timeout(5000) }).then(function (response) { return response.status < 500; }).catch(function () { return false; }).then(function (there) {
      checking = false;
      if (!there) {
        if (!lost || !lost.isConnected) {
          lost = make('div', 'pk-offline', '<span class="pk-spinner"></span><span></span>');
          lost.setAttribute('role', 'status');
          document.body.append(lost);
          document.body.classList.add('pk-is-offline');
          raise(lost);
          lost.lastChild.textContent = 'Keine Verbindung, wird erneut versucht';
        }
        nextCheck = setTimeout(checkConnection, 5000);
      } else if (lost) {
        lost.remove();
        lost = null;
        document.body.classList.remove('pk-is-offline');
        document.dispatchEvent(new CustomEvent('pk-online'));
      }
    });
  }
  window.addEventListener('offline', checkConnection);
  window.addEventListener('online', checkConnection);

  /* ---- Fehlerseiten: warten und von selbst weitermachen ---- */
  // data-pk-wait="60": Knopf oder Link ist so viele Sekunden gesperrt und zählt herunter.
  function countdown(target) {
    var end = Date.now() + Number(target.dataset.pkWait) * 1000, text = target.textContent, href = target.getAttribute('href');
    (function tick() {
      var left = Math.ceil((end - Date.now()) / 1000);
      var waiting = left > 0;
      target.textContent = waiting ? text + ' in ' + Math.floor(left / 60) + ':' + two(left % 60) : text;
      if (href === null) target.disabled = waiting;
      else if (waiting) { target.removeAttribute('href'); target.setAttribute('role', 'link'); target.setAttribute('aria-disabled', 'true'); } else { target.setAttribute('href', href); target.removeAttribute('role'); target.removeAttribute('aria-disabled'); }
      if (waiting) setTimeout(tick, 250);
    })();
  }
  // data-pk-retry="10": fragt alle so viele Sekunden nach und lädt neu, sobald die richtige Seite kommt.
  // Steht auch in den eigenständigen Fehlerseiten und benutzt deshalb nichts anderes aus dieser Datei.
  function retry(node) {
    var left = Number(node.dataset.pkRetry);
    function tick() {
      if (!node.isConnected) return;
      if (left > 0) {
        node.textContent = 'Nächster Versuch in ' + left + (left === 1 ? ' Sekunde' : ' Sekunden');
        left--;
        setTimeout(tick, 1000);
        return;
      }
      node.textContent = 'Wird versucht …';
      fetch(location.href, { cache: 'no-store', signal: AbortSignal.timeout(10000) }).then(function (response) {
        // Manche Server schicken auch die Fehlerseite mit Status 200.
        return response.status < 500 && response.text().then(function (html) { return !html.includes('data-pk-retry'); });
      }).catch(function () { return false; }).then(function (back) {
        if (back) { location.replace(location.pathname + location.search); return; }
        left = Number(node.dataset.pkRetry);
        tick();
      });
    }
    tick();
  }

  /* ---- Bereichsleiste: die aktuelle Seite in Sicht holen, am Rand zeigen, dass es weitergeht ---- */
  function tabbar(bar) {
    function edges() {
      var rest = bar.scrollWidth - bar.clientWidth;
      bar.dataset.more = (bar.scrollLeft > 1 ? 'left ' : '') + (bar.scrollLeft < rest - 1 ? 'right' : '');
    }
    var current = bar.querySelector('[aria-current="page"], [aria-pressed="true"]');
    if (current) bar.scrollLeft += current.getBoundingClientRect().left - bar.getBoundingClientRect().left - (bar.clientWidth - current.offsetWidth) / 2;
    bar.addEventListener('scroll', edges, { passive: true });
    var size = new ResizeObserver(edges); // auch die Punkte: sie wachsen, wenn die Schrift geladen ist
    [bar].concat(Array.from(bar.querySelectorAll('a, button'))).forEach(function (one) { size.observe(one); });
    edges();
  }

  /* ---- Programmkarten: die Gruppe über der ersten Karte jeder Zeile, auf dem Handy ein Streifen ---- */
  function cardIndex(root) {
    function label() {
      var cells = Array.from(root.querySelectorAll('li')), tops = cells.map(function (cell) { return cell.offsetTop; });
      cells.forEach(function (cell, i) {
        var first = !cell.previousElementSibling, row = i === 0 || tops[i] !== tops[i - 1];
        cell.dataset.pkLabel = first || row ? cell.parentNode.getAttribute('aria-label') || '' : '';
        cell.toggleAttribute('data-pk-again', !first && row);
        cell.toggleAttribute('data-pk-end', i === cells.length - 1 || tops[i] !== tops[i + 1]);
        var card = cell.querySelector('.pk-index__card'), name = card && card.querySelector('b');
        if (!name) return;
        if (name.scrollWidth > name.clientWidth) card.dataset.pkTip = name.textContent; // abgeschnitten: der ganze Name als Kurzhinweis
        else delete card.dataset.pkTip;
      });
    }
    new ResizeObserver(label).observe(root);
    new MutationObserver(label).observe(root, { childList: true, subtree: true });
    if (document.fonts) document.fonts.ready.then(label); // mit der richtigen Schrift ist der Name breiter
    label();
    tabbar(root);
  }

  /* ---- Bausteine, die das Skript aufbaut, auch in später eingefügtem HTML ---- */
  var built = new WeakSet();
  function each(node, selector, run) {
    var found = Array.from(node.querySelectorAll(selector));
    if (node.matches(selector)) found.unshift(node);
    found.forEach(function (one) { if (!built.has(one)) { built.add(one); run(one); } });
  }
  function build(node) {
    each(node, '[data-pk-chart] > script[type="application/json"]', function (source) {
      try { chart(source.parentNode, JSON.parse(source.textContent)); } catch (e) { console.error('PK95 Design: Diagramm nicht lesbar', source.parentNode, e); }
    });
    each(node, '.pk select', dropdown);
    each(node, '.pk input[type="date"], .pk input[type="time"]', dateField);
    each(node, '.pk input[type="number"]', numberField);
    each(node, '.pk input[type="file"]:not([hidden], .hidden, .sr-only)', fileField);
    each(node, '.pk textarea', textArea);
    each(node, '.pk-secret[data-state]', function (root) { setSecret(root, root.dataset.state); });
    each(node, 'details[data-pk-remember]', recall);
    each(node, '.pk-tabbar', tabbar);
    each(node, '.pk-index', cardIndex);
    each(node, '[data-pk-menu]', function (button) { button.setAttribute('aria-expanded', String(!matchMedia('(max-width: 1023px)').matches && !document.documentElement.classList.contains('pk-menu-collapsed'))); });
    each(node, '[data-pk-wait]', countdown);
    each(node, '[data-pk-retry]', retry);
  }
  build(document.body);
  new MutationObserver(function (changes) {
    changes.forEach(function (change) {
      change.addedNodes.forEach(function (node) { if (node.nodeType === 1 && node.isConnected) build(node); });
    });
  }).observe(document.documentElement, { childList: true, subtree: true }); // auch wenn eine App den ganzen body tauscht

  window.pk95ui = { toast: toast, confirm: confirm, chart: chart, sort: sortTable, checkConnection: checkConnection };
})();
