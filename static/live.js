// Live order-status client (Stage 6, Task L2, ADR-8).
//
// The tracking page's rows carry data-order-id and a
// [data-stage-cell]; this script keeps those cells current for the
// workshop, designer and management views alike:
//
//   - It opens the tenant feed, EventSource('/events') (same origin;
//     CSP default-src 'self' covers it, and this file itself is the
//     external script that CSP allows — no inline script anywhere).
//   - On a stage event it re-reads that row's server fragment,
//     GET /orders/{id}/status-fragment, swaps the stage cell, and
//     syncs the row's «نقل لمرحلة» select to the fragment's
//     data-stage (the canonical stage name the server rendered —
//     no stage names live in this script), so the select never
//     shows a stale stage until reload. The select is left alone
//     while it is focused (the user is mid-interaction with it);
//     the next event, reconnect refresh or poll syncs it then.
//     It NEVER applies the event payload blindly: the hub drops
//     events for slow subscribers, so the fragment (current server
//     state) is the only truth. The event is just a "this order
//     changed" signal — only its order id is read.
//   - There is no event replay, so on every (re)connect (onopen) it
//     refreshes all visible rows once to catch anything missed.
//   - Fallback: if EventSource is unavailable or errors, it polls
//     the visible rows' fragments every 15s until the stream is
//     open again (EventSource auto-reconnects on its own).
//   - If the session expires while the page is open, the fragment
//     fetch is redirected to /login; that response is NOT swapped
//     in (it would paint the login page into every stage cell) and
//     live updates stop — the page needs a reload and re-login.
//
// Customer portal mode (Stage 10, Task F10): on /p/<token> the same
// rows are the customer's own jobs. The token is read from the page
// path (the URL already is the credential — it is never stored),
// and the fragment re-read is
// /p/<token>/orders/<id>/status-fragment. Concurrent streams are
// capped (PORTAL_STREAM_CAP below): the first rows open their own
// token-scoped stream,
// EventSource('/events?order=<id>&portal_token=<token>'), with the
// same 15s polling fallback per row while its stream is down, and
// every row past the cap is polling-only at 15s. A 404 fragment
// means the token died (revoked/expired): that row's stream and
// polling stop instead of retrying a dead credential.
//
// No pricing logic here, ever: the fragment carries the stage only,
// and this script only swaps server-rendered markup.
//
// Shell chrome (design Group 1): the shell loads this file on every
// authenticated page, so the top-bar <details> menus (apps launcher,
// notifications, user menu, display prefs) behave like menus —
// opening one closes the others, an outside click closes all, and
// Esc closes all and returns focus to the summary. Selects mirror
// their chosen option into title= so a long machine/price label
// ellipsised by the custom select is still readable in full.
//
// Submit busy state (open-UI polish PR-C): a POST submit marks its
// submitter busy (in-button spinner + aria-busy, see style.css) and
// guards against double submits until the server-rendered next
// page arrives — busy only, never a fake success check. See the
// submit handler below for the exclusions and the deferred-disable
// entry-list rule.
(function () {
  'use strict';

  // The shell and a page template must never run this twice
  // (double EventSource streams on the tracking page).
  if (window.__printflowLive) {
    return;
  }
  window.__printflowLive = true;

  // Print toolbar (invoice print copy, work ticket): CSP forbids
  // inline handlers, so the button carries data-print-button and
  // this same-origin script wires it. The toolbar itself is
  // hidden by the print stylesheet.
  document.querySelectorAll('[data-print-button]').forEach(function (btn) {
    btn.addEventListener('click', function () { window.print(); });
  });

  var menus = document.querySelectorAll(
    '.shell-apps, .shell-notifications, .shell-user-menu, .shell-prefs'
  );
  function closeMenus(except) {
    menus.forEach(function (menu) {
      if (menu !== except) {
        menu.open = false;
      }
    });
  }
  menus.forEach(function (menu) {
    menu.addEventListener('toggle', function () {
      if (menu.open) {
        closeMenus(menu);
      }
    });
  });
  if (menus.length > 0) {
    document.addEventListener('click', function (event) {
      var inside = false;
      menus.forEach(function (menu) {
        if (menu.contains(event.target)) {
          inside = true;
        }
      });
      if (!inside) {
        closeMenus(null);
      }
    });
    document.addEventListener('keydown', function (event) {
      if (event.key !== 'Escape') {
        return;
      }
      menus.forEach(function (menu) {
        if (menu.open) {
          menu.open = false;
          var summary = menu.querySelector('summary');
          if (summary) {
            summary.focus();
          }
        }
      });
    });
  }

  // Sticky offset sync: page sticky bars (pricing tabs) stick at
  // var(--sticky-offset), but the shell chrome height is not a
  // fixed rem value — at large font sizes the top bar wraps to an
  // extra row (390px/20px measured 202px vs the 139px CSS guess)
  // and the tabs slid under it. Measure the real sticky chrome
  // (top bar + sub-bar when it is sticky) and publish its height.
  // Sticky page bars are progressive enhancement: the CSS
  // default keeps them static (never hidden under chrome with
  // no JS), and .has-measured-sticky is added only after the
  // first measurement publishes the exact px offset.
  var topbar = document.querySelector('.shell-topbar');
  if (topbar) {
    var subbar = document.querySelector('.shell-subbar');
    var syncStickyOffset = function () {
      var height = topbar.getBoundingClientRect().height;
      if (subbar && window.getComputedStyle(subbar).position === 'sticky') {
        height += subbar.getBoundingClientRect().height;
      }
      document.documentElement.style.setProperty(
        '--sticky-offset', Math.ceil(height) + 'px');
    };
    syncStickyOffset();
    document.documentElement.classList.add('has-measured-sticky');
    window.addEventListener('resize', syncStickyOffset);
    if (window.ResizeObserver) {
      var observer = new ResizeObserver(syncStickyOffset);
      observer.observe(topbar);
      if (subbar) {
        observer.observe(subbar);
      }
    }
  }

  document.querySelectorAll('select').forEach(function (select) {
    function syncTitle() {
      var option = select.options[select.selectedIndex];
      select.title = option ? option.text : '';
    }
    syncTitle();
    select.addEventListener('change', syncTitle);
  });

  // Submit busy state (open-UI polish PR-C): pattern adapted
  // (primary CTA morphs to an in-button spinner while in flight),
  // busy only — the server-rendered next page is the success
  // signal, a failed submit re-renders its error on a fresh DOM,
  // so there is deliberately no success check and no timeout
  // restore (a slow proof upload must not re-enable into a
  // duplicate submit; busy lasts until navigation). Registered
  // on document (bubble) so it runs after any form-level handler:
  // an already-prevented submit is left untouched, and the
  // deferred tick re-checks defaultPrevented for a handler
  // registered after this one.
  //
  // CRITICAL entry-list rule: the submitter is disabled on the
  // next tick, never synchronously. Disabling inside the submit
  // handler drops the submitter's name/value from the entry list
  // the browser constructs after the event (verified headless:
  // sync disable lost decision=approve, setTimeout(0) kept it;
  // storefront_request.html's approve/reject buttons carry
  // name="decision", and that page is shell-excluded today, but
  // the rule must hold wherever this file loads). The guard flag
  // + spinner class + aria-busy apply synchronously, so the
  // one-tick window cannot double-submit.
  //
  // Exclusions: GET forms (search/filter/report period — 18 in
  // the templates), target/formTarget other than _self,
  // data-no-busy opt-out (for any future POST that answers with
  // a download instead of a page; today's CSV/backup downloads
  // are GET anchors, no POST form downloads), and submits
  // already prevented. No checkValidity call: the submit event
  // only fires after interactive validation passes (or on a
  // novalidate form, where submission proceeds anyway) — either
  // way the request is going out. POS F9 requestSubmit() passes
  // no submitter, so the form's own submit button is the
  // fallback; the pos.js checkout.submit() fallback for engines
  // without requestSubmit bypasses the submit event entirely
  // (no busy state, sale unchanged). The guard is per-form: a
  // second submitter on the same form is prevented, but two
  // different forms may be busy simultaneously (no global lock;
  // each navigates on its own response). Known limit: disabling
  // the focused submitter drops focus to <body> — accepted,
  // because the next server-rendered page replaces the DOM and
  // keeping a disabled-but-focused button is not possible;
  // aria-busy announces the state meanwhile.
  var busyForms = [];
  function restoreBusy(form) {
    var btn = form.__printflowBusyButton;
    var wasDisabled = form.__printflowBusyWasDisabled;
    form.__printflowBusy = false;
    form.__printflowBusyButton = null;
    form.__printflowBusyWasDisabled = false;
    form.removeAttribute('aria-busy');
    if (btn) {
      btn.classList.remove('is-busy');
      btn.removeAttribute('aria-busy');
      // Restore the prior disabled state, never blindly enable:
      // a button already disabled before the submit (F9 fallback
      // checkout button held disabled by pos.js, programmatic
      // submit) must not become enabled by a bfcache restore or
      // a late-prevent.
      btn.disabled = !!wasDisabled;
      btn.style.removeProperty('--pf-busy-bg');
      btn.style.removeProperty('--pf-busy-color');
      btn.style.removeProperty('--pf-busy-border');
    }
    var i = busyForms.indexOf(form);
    if (i !== -1) {
      busyForms.splice(i, 1);
    }
  }
  document.addEventListener('submit', function (event) {
    var form = event.target;
    if (!form || event.defaultPrevented) {
      return;
    }
    if (form.__printflowBusy) {
      event.preventDefault();
      return;
    }
    var submitter = event.submitter || null;
    // Read attributes, never form.method/form.target: named
    // controls shadow those properties (the POS checkout form's
    // <select name="method"> makes form.method the select
    // element — found headless when F9 checkout never went busy;
    // a name="target" control exists too).
    var method = (submitter && submitter.formMethod) ||
      (form.getAttribute && form.getAttribute('method')) || '';
    if (String(method).toLowerCase() !== 'post') {
      return;
    }
    var target = (submitter && submitter.formTarget) ||
      (form.getAttribute && form.getAttribute('target')) || '';
    if (target && target !== '_self') {
      return;
    }
    if (form.hasAttribute && form.hasAttribute('data-no-busy')) {
      return;
    }
    var btn = submitter || (form.querySelector &&
      form.querySelector(
        'button[type="submit"], input[type="submit"], button:not([type])'));
    form.__printflowBusy = true;
    form.__printflowBusyButton = btn || null;
    form.__printflowBusyWasDisabled = !!(btn && btn.disabled);
    form.setAttribute('aria-busy', 'true');
    busyForms.push(form);
    if (btn) {
      // Capture the button's live colours before disabling so
      // .is-busy keeps its identity instead of the grey disabled
      // palette (variant, dark theme and tenant primary alike).
      if (window.getComputedStyle) {
        var cs = window.getComputedStyle(btn);
        btn.style.setProperty('--pf-busy-bg', cs.backgroundColor);
        btn.style.setProperty('--pf-busy-color', cs.color);
        btn.style.setProperty('--pf-busy-border', cs.borderTopColor);
      }
      btn.classList.add('is-busy');
      btn.setAttribute('aria-busy', 'true');
    }
    setTimeout(function () {
      if (event.defaultPrevented) {
        // A later handler cancelled the submission: restore
        // instead of leaving a stuck busy button.
        restoreBusy(form);
        return;
      }
      if (btn && form.__printflowBusy) {
        btn.disabled = true;
      }
    }, 0);
  });
  // bfcache back: the restored page still carries the busy state
  // from before navigation — clear it so the form is usable.
  window.addEventListener('pageshow', function (event) {
    if (!event.persisted) {
      return;
    }
    busyForms.slice().forEach(restoreBusy);
  });

  // Scroll affordance (UI polish Group B): the production board
  // and the pricing tab bar scroll sideways inside their box;
  // CSS fades the inline-end edge so off-screen columns/tabs
  // read as reachable. Track the position so the fade drops at
  // the scroll end (the last column/tab is never washed out),
  // shows on both edges mid-scroll, and disappears when nothing
  // is off-screen. RTL scrollLeft runs 0 to negative in the
  // standard model, so position is its absolute value.
  document.querySelectorAll('[data-scroll-fade]').forEach(function (el) {
    function syncScrollFade() {
      var max = el.scrollWidth - el.clientWidth;
      var pos = Math.abs(el.scrollLeft);
      el.classList.toggle('scroll-none', max <= 4);
      el.classList.toggle('scroll-at-end', max > 4 && pos >= max - 4);
      el.classList.toggle('scroll-mid', max > 4 && pos > 4 && pos < max - 4);
    }
    syncScrollFade();
    el.addEventListener('scroll', syncScrollFade, { passive: true });
    window.addEventListener('resize', syncScrollFade);
    if (window.ResizeObserver) {
      new ResizeObserver(syncScrollFade).observe(el);
    }
  });

  // Pricing-tabs scrollspy (UI polish Group B): the active tab
  // follows the section in view, not only the :target hash. The
  // pure-CSS :target state stays the no-JS fallback; adding
  // .has-scrollspy hands the active styling to this script (see
  // style.css). Sticky behaviour is untouched — this only marks
  // the link and, when the newly active tab sits off-screen in
  // the bar, scrolls the bar (never the page) to reveal it, so
  // the last tabs are reachable by scrolling the page too.
  var pricingTabs = document.querySelector('[data-pricing-tabs]');
  if (pricingTabs) {
    var spySections = [];
    pricingTabs.querySelectorAll('a[href^="#tab-"]').forEach(function (link) {
      var section = document.getElementById(link.getAttribute('href').slice(1));
      if (section) {
        spySections.push({ id: section.id, link: link, section: section });
      }
    });
    if (spySections.length > 0) {
      document.documentElement.classList.add('has-scrollspy');
      var spyCurrent = null;
      var spyReduced = !!(window.matchMedia &&
        window.matchMedia('(prefers-reduced-motion: reduce)').matches);
      function setSpyActive(id) {
        if (id === spyCurrent) {
          return;
        }
        spyCurrent = id;
        spySections.forEach(function (item) {
          var on = item.id === id;
          item.link.classList.toggle('active', on);
          if (on) {
            item.link.setAttribute('aria-current', 'true');
            var bar = pricingTabs.getBoundingClientRect();
            var tab = item.link.getBoundingClientRect();
            if (tab.left < bar.left || tab.right > bar.right) {
              var delta = tab.left - bar.left - (bar.width - tab.width) / 2;
              if (pricingTabs.scrollTo) {
                pricingTabs.scrollTo({
                  left: pricingTabs.scrollLeft + delta,
                  behavior: spyReduced ? 'auto' : 'smooth'
                });
              } else {
                pricingTabs.scrollLeft += delta;
              }
            }
          } else {
            item.link.removeAttribute('aria-current');
          }
        });
      }
      function spy() {
        // The reading line sits just below the (possibly sticky)
        // tab bar; the active section is the last heading to
        // cross it. Before any heading crosses (top of page)
        // the first tab stays active, matching the CSS default.
        var line = pricingTabs.getBoundingClientRect().bottom + 24;
        var active = spySections[0];
        var activeTop = -Infinity;
        spySections.forEach(function (item) {
          var top = item.section.getBoundingClientRect().top;
          if (top <= line && top > activeTop) {
            active = item;
            activeTop = top;
          }
        });
        setSpyActive(active.id);
      }
      var spyQueued = false;
      function queueSpy() {
        if (spyQueued) {
          return;
        }
        spyQueued = true;
        var run = function () { spyQueued = false; spy(); };
        if (window.requestAnimationFrame) {
          window.requestAnimationFrame(run);
        } else {
          run();
        }
      }
      spy();
      window.addEventListener('scroll', queueSpy, { passive: true });
      window.addEventListener('resize', queueSpy);
      window.addEventListener('hashchange', queueSpy);
    }
  }

  // Stage-settings colour hex (UI polish Group B): the hex code
  // printed beside each colour block follows the picker live;
  // the saved value still posts with the form as before.
  document.querySelectorAll('input[type="color"][data-colour-hex]').forEach(function (input) {
    var out = input.parentElement &&
      input.parentElement.querySelector('.colour-hex');
    if (!out) {
      return;
    }
    input.addEventListener('input', function () {
      out.textContent = input.value;
    });
  });

  // Primary-colour live preview (/settings/appearance): choosing
  // a preset or a custom hex repaints the accent tokens through
  // CSSOM (CSP blocks inline style attributes in HTML, not
  // element.style) using the same derivation as the server
  // (store.DerivePrimaryPalette) — including the automatic
  // on-colour: white text on a dark base, dark text on a light
  // one. Nothing is saved until the form posts; the server
  // re-derives and re-validates on save.
  var primaryForm = document.querySelector('[data-primary-form]');
  if (primaryForm) {
    var picker = primaryForm.querySelector('[data-primary-picker]');
    var hexInput = primaryForm.querySelector('[data-primary-hex]');
    var swatch = primaryForm.querySelector('[data-primary-swatch]');
    var previewHex = primaryForm.querySelector('[data-primary-preview-hex]');
    var shell = document.querySelector('.app-shell');
    var dark = !!(shell && shell.classList.contains('theme-dark'));
    var target = shell || document.documentElement;

    function parseHex(hex) {
      var m = /^#?([0-9a-f]{6})$/i.exec((hex || '').trim());
      if (!m) { return null; }
      var n = parseInt(m[1], 16);
      return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
    }
    function toHex(c) {
      return '#' + c.map(function (v) {
        return ('0' + Math.round(v).toString(16)).slice(-2);
      }).join('');
    }
    function mix(c, other, t) {
      // Round per channel exactly like the server's mix(): contrast
      // is checked on the rounded colour that will be emitted, so
      // the preview never passes a hex the saved palette fails.
      return c.map(function (v, i) {
        return Math.round(v + (other[i] - v) * t);
      });
    }
    function luminance(c) {
      var rgb = c.map(function (v) {
        var f = v / 255;
        return f <= 0.03928 ? f / 12.92 : Math.pow((f + 0.055) / 1.055, 2.4);
      });
      return 0.2126 * rgb[0] + 0.7152 * rgb[1] + 0.0722 * rgb[2];
    }
    function contrast(a, b) {
      var la = luminance(a), lb = luminance(b);
      if (la < lb) { var tmp = la; la = lb; lb = tmp; }
      return (la + 0.05) / (lb + 0.05);
    }
    var WHITE = [255, 255, 255], BLACK = [0, 0, 0], DARK_SURFACE = [27, 35, 30];
    // Surfaces accent-text/focus render on (style.css tokens),
    // mirroring store.lightTextSurfaces etc.: checking only
    // soft/white left yellow text at 3.90:1 on surface-hover.
    var LIGHT_TEXT_SURFACES = [WHITE, [244, 246, 243], [237, 241, 236], [228, 234, 227]];
    var LIGHT_FOCUS_SURFACES = [WHITE, [244, 246, 243], [228, 234, 227]];
    var DARK_TEXT_SURFACES = [DARK_SURFACE, [35, 45, 38], [43, 55, 46]];
    function ensureSurfaceContrast(base, toward, start, surfaces, min) {
      for (var t = start; ; t += 0.01) {
        if (t > 1) { t = 1; }
        var c = mix(base, toward, t);
        var ok = surfaces.every(function (bg) {
          return contrast(c, bg) >= min;
        });
        if (ok || t >= 1) { return c; }
      }
    }
    function onAccentFor(base) {
      if (contrast(WHITE, base) >= 4.5) { return WHITE; }
      var tinted = mix(base, BLACK, 0.88);
      return contrast(tinted, base) >= 4.5 ? tinted : BLACK;
    }
    function ensureFill(fill, on) {
      for (var i = 0; i < 20 && contrast(on, fill) < 4.5; i++) {
        fill = mix(fill, WHITE, 0.25);
      }
      return fill;
    }
    function paint(base) {
      var vars = {};
      if (!dark) {
        var soft = mix(base, WHITE, 0.90);
        var text = ensureSurfaceContrast(base, BLACK, 0,
          [soft].concat(LIGHT_TEXT_SURFACES), 4.5);
        var on = onAccentFor(base);
        var focus = ensureSurfaceContrast(base, BLACK, 0,
          LIGHT_FOCUS_SURFACES, 3);
        vars = {
          '--color-accent': base,
          '--color-accent-hover': ensureFill(mix(base, BLACK, 0.14), on),
          '--color-accent-active': ensureFill(mix(base, BLACK, 0.26), on),
          '--color-accent-soft': soft,
          '--color-accent-text': text,
          '--color-on-accent': on,
          '--color-focus': focus
        };
        target.style.setProperty('--shadow-focus',
          '0 0 0 3px rgba(' + focus.map(Math.round).join(',') + ',.30)');
      } else {
        var onDark = mix(base, BLACK, 0.78);
        var accent = base, t2;
        for (t2 = 0.30; t2 <= 1; t2 += 0.05) {
          accent = mix(base, WHITE, t2);
          if (contrast(accent, DARK_SURFACE) >= 4.5 &&
              contrast(onDark, accent) >= 4.5) { break; }
        }
        var darkSoft = mix(base, DARK_SURFACE, 0.78);
        var darkText = ensureSurfaceContrast(base, WHITE, 0.30,
          [darkSoft].concat(DARK_TEXT_SURFACES), 4.5);
        var hover = mix(accent, WHITE, 0.16);
        var active = mix(accent, BLACK, 0.12);
        if (contrast(onDark, active) < 4.5) { active = accent; }
        vars = {
          '--color-accent': accent,
          '--color-accent-hover': hover,
          '--color-accent-active': active,
          '--color-accent-soft': darkSoft,
          '--color-accent-text': darkText,
          '--color-on-accent': onDark,
          '--color-focus': hover
        };
        target.style.setProperty('--shadow-focus',
          '0 0 0 3px rgba(' + accent.map(Math.round).join(',') + ',.40)');
      }
      Object.keys(vars).forEach(function (name) {
        target.style.setProperty(name, toHex(vars[name]));
      });
      if (swatch) { swatch.style.background = toHex(base); }
      if (previewHex) { previewHex.textContent = toHex(base); }
    }
    function chooseCustom(hex) {
      var base = parseHex(hex);
      if (!base) { return; }
      var custom = primaryForm.querySelector(
        'input[name="primary_preset"][value="custom"]');
      if (custom) { custom.checked = true; }
      if (picker) { picker.value = toHex(base); }
      if (hexInput && document.activeElement !== hexInput) {
        hexInput.value = toHex(base);
      }
      paint(base);
    }
    primaryForm.querySelectorAll('input[name="primary_preset"]')
      .forEach(function (radio) {
        radio.addEventListener('change', function () {
          if (radio.value === 'custom') {
            chooseCustom(hexInput ? hexInput.value : picker.value);
          } else {
            var base = parseHex(radio.value);
            if (base) {
              if (picker) { picker.value = radio.value; }
              if (hexInput) { hexInput.value = radio.value; }
              paint(base);
            }
          }
        });
      });
    if (picker) {
      picker.addEventListener('input', function () { chooseCustom(picker.value); });
    }
    if (hexInput) {
      hexInput.addEventListener('input', function () { chooseCustom(hexInput.value); });
    }
    var initial = parseHex(hexInput ? hexInput.value : '');
    if (initial && swatch) { swatch.style.background = toHex(initial); }
  }

  var rows = document.querySelectorAll('[data-order-id]');
  if (rows.length === 0) {
    return;
  }

  // Portal mode is keyed off the path shape alone: /p/<64-hex>.
  // Every other page (tracking) has no token and uses the session
  // feed below.
  var portalMatch = window.location.pathname.match(/^\/p\/([0-9a-f]{64})$/);
  var portalToken = portalMatch ? portalMatch[1] : null;

  function fragmentURL(orderID) {
    if (portalToken) {
      return '/p/' + portalToken + '/orders/' +
        encodeURIComponent(orderID) + '/status-fragment';
    }
    return '/orders/' + encodeURIComponent(orderID) + '/status-fragment';
  }

  function rowFor(orderID) {
    return document.querySelector(
      '[data-order-id="' + CSS.escape(orderID) + '"]'
    );
  }

  // stopped is set when the session is gone (see refreshRow): no
  // more fetches, polling or stream — only a reload + re-login can
  // revive the page.
  var stopped = false;
  var pollTimer = null;
  var source = null;

  function stopLive() {
    stopped = true;
    stopPolling();
    if (source) {
      source.close();
    }
  }

  // syncSelect points the row's transition select at the stage the
  // just-swapped fragment carries in data-stage. Only when a
  // matching option exists (an unknown/empty value changes
  // nothing), and never while the select is focused — fighting the
  // user mid-interaction would be worse than a briefly stale
  // select; the next refresh after blur syncs it.
  function syncSelect(row, cell) {
    var badge = cell.querySelector('[data-stage]');
    var select = row.querySelector('select[name="stage"]');
    if (!badge || !select) {
      return;
    }
    if (document.activeElement === select) {
      return;
    }
    var stage = badge.getAttribute('data-stage');
    for (var i = 0; i < select.options.length; i++) {
      if (select.options[i].value === stage) {
        select.value = stage;
        return;
      }
    }
  }

  // refreshRow re-reads one order's status fragment and swaps its
  // stage cell. A failed read (offline, order gone) leaves the cell
  // as-is; the next event, reconnect refresh or poll retries. A
  // redirected read means the session expired and fetch followed
  // the 302 to /login: resp.ok is true but the body is the login
  // page, so it is never swapped in and live updates stop. In
  // portal mode onDead is the row's stop: a 404 fragment (token
  // revoked/expired, order gone) ends that row's live updates.
  function refreshRow(orderID, onDead) {
    if (stopped) {
      return;
    }
    var row = rowFor(orderID);
    if (!row) {
      return;
    }
    fetch(fragmentURL(orderID), {
      credentials: 'same-origin'
    }).then(function (resp) {
      if (resp.redirected) {
        if (onDead) {
          onDead();
        } else {
          stopLive();
        }
        return null;
      }
      if (resp.status === 404 && onDead) {
        onDead();
        return null;
      }
      if (!resp.ok) {
        return null;
      }
      return resp.text();
    }).then(function (html) {
      if (html === null) {
        return;
      }
      var cell = row.querySelector('[data-stage-cell]');
      if (cell) {
        cell.innerHTML = html;
        syncSelect(row, cell);
        moveKanbanCard(row, cell);
      }
    }).catch(function () {
      // Offline or aborted: keep the current cell.
    });
  }

  // moveKanbanCard: on the production board (?view=board) the row
  // is a card inside a [data-kanban-column]; after the fragment
  // re-read, move it to the column matching the fragment's
  // canonical data-stage. This is the board's auto-refresh: the
  // same SSE event / 15s polling fallback that updates list rows.
  function moveKanbanCard(card, cell) {
    if (!card.closest || !card.closest('[data-kanban-board]')) {
      return;
    }
    var badge = cell.querySelector('[data-stage]');
    if (!badge) {
      return;
    }
    var stage = badge.getAttribute('data-stage');
    var columns = document.querySelectorAll('[data-kanban-column]');
    for (var i = 0; i < columns.length; i++) {
      if (columns[i].getAttribute('data-kanban-column') === stage &&
          card.parentElement !== columns[i]) {
        var empty = columns[i].querySelector('.empty');
        if (empty) {
          empty.remove();
        }
        var from = card.parentElement;
        columns[i].appendChild(card);
        [from, columns[i]].forEach(function (column) {
          var badge = column && column.querySelector('[data-kanban-count]');
          if (badge) {
            badge.textContent =
              column.querySelectorAll('[data-order-id]').length;
          }
        });
        return;
      }
    }
  }

  function refreshAll() {
    var visible = document.querySelectorAll('[data-order-id]');
    for (var i = 0; i < visible.length; i++) {
      refreshRow(visible[i].getAttribute('data-order-id'));
    }
  }

  function startPolling() {
    if (stopped || pollTimer !== null) {
      return;
    }
    pollTimer = setInterval(refreshAll, 15000);
  }
  function stopPolling() {
    if (pollTimer !== null) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  // Portal mode: token-scoped streams for the first
  // PORTAL_STREAM_CAP job rows, each with its own 15s polling
  // fallback while that stream is down (a row whose stream
  // reconnects stops only its own polling); rows past the cap are
  // polling-only. The cap exists because browsers allow only ~6
  // concurrent connections per origin over HTTP/1.1 and a stream
  // holds its connection indefinitely: at >=6 rows, one stream per
  // row would leave no connection for the status-fragment fetches,
  // so live refreshes and the polling fallback would queue forever
  // behind streams that never end. Capping streams at 4 leaves
  // headroom connections for fragment fetches. The event is just a
  // signal — the fragment re-read is the truth, exactly like the
  // internal feed.
  var PORTAL_STREAM_CAP = 4;
  if (portalToken) {
    for (var i = 0; i < rows.length; i++) {
      wirePortalRow(
        rows[i].getAttribute('data-order-id'),
        i < PORTAL_STREAM_CAP
      );
    }
    return;
  }

  function wirePortalRow(orderID, streamAllowed) {
    var rowPollTimer = null;
    var rowSource = null;
    var dead = false;

    function stopRow() {
      dead = true;
      if (rowPollTimer !== null) {
        clearInterval(rowPollTimer);
        rowPollTimer = null;
      }
      if (rowSource) {
        rowSource.close();
      }
    }
    function refresh() {
      if (!dead) {
        refreshRow(orderID, stopRow);
      }
    }
    function startRowPolling() {
      if (!dead && rowPollTimer === null) {
        rowPollTimer = setInterval(refresh, 15000);
      }
    }
    function stopRowPolling() {
      if (rowPollTimer !== null) {
        clearInterval(rowPollTimer);
        rowPollTimer = null;
      }
    }

    if (!streamAllowed || typeof EventSource === 'undefined') {
      // Past the stream cap (or no EventSource at all): polling-only.
      startRowPolling();
      return;
    }
    rowSource = new EventSource(
      '/events?order=' + encodeURIComponent(orderID) +
      '&portal_token=' + portalToken
    );
    rowSource.addEventListener('stage', function () {
      refresh();
    });
    rowSource.onopen = function () {
      // Connected (or reconnected): no replay, re-read this row.
      stopRowPolling();
      refresh();
    };
    rowSource.onerror = function () {
      // Stream down (auto-reconnect pending, or the token died and
      // the retry 404s): poll the fragment every 15s meanwhile; a
      // 404 fragment stops the row for good (see refreshRow).
      startRowPolling();
    };
  }

  if (typeof EventSource === 'undefined') {
    startPolling();
    return;
  }

  source = new EventSource('/events');
  source.addEventListener('stage', function (event) {
    var data;
    try {
      data = JSON.parse(event.data);
    } catch (e) {
      return;
    }
    if (data && data.order_public_id) {
      refreshRow(data.order_public_id);
    }
  });
  source.onopen = function () {
    // Connected (or reconnected): no replay exists, so re-read every
    // visible row once, then stop any polling fallback.
    stopPolling();
    refreshAll();
  };
  source.onerror = function () {
    // Stream down (EventSource will auto-reconnect): poll the
    // fragments every 15s in the meantime.
    startPolling();
  };
})();

// Platform tenants form (owner live tour 2026-12-23): suggest a slug
// from a Latin shop name until the user edits the slug himself, and
// show/hide the tenant-admin password. Progressive enhancement only —
// the form works unchanged without JS, confirm is checked server-side.
(function () {
  var name = document.querySelector('[data-slug-source]');
  var slug = document.querySelector('[data-slug-suggest]');
  if (name && slug) {
    var touched = slug.value !== '';
    slug.addEventListener('input', function () { touched = true; });
    name.addEventListener('input', function () {
      if (touched) return;
      slug.value = name.value.toLowerCase()
        .replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 32);
    });
  }
  document.querySelectorAll('[data-password-toggle]').forEach(function (btn) {
    btn.addEventListener('click', function () {
      var input = btn.parentElement.querySelector('input');
      if (!input) return;
      var show = input.type === 'password';
      input.type = show ? 'text' : 'password';
      btn.textContent = show ? 'إخفاء' : 'إظهار';
    });
  });
})();
