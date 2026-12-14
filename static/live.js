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
(function () {
  'use strict';

  // The shell and a page template must never run this twice
  // (double EventSource streams on the tracking page).
  if (window.__printflowLive) {
    return;
  }
  window.__printflowLive = true;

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

  document.querySelectorAll('select').forEach(function (select) {
    function syncTitle() {
      var option = select.options[select.selectedIndex];
      select.title = option ? option.text : '';
    }
    syncTitle();
    select.addEventListener('change', syncTitle);
  });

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
