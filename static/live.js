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
// No pricing logic here, ever: the fragment carries the stage only,
// and this script only swaps server-rendered markup.
(function () {
  'use strict';

  var rows = document.querySelectorAll('[data-order-id]');
  if (rows.length === 0) {
    return;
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
  // page, so it is never swapped in and live updates stop.
  function refreshRow(orderID) {
    if (stopped) {
      return;
    }
    var row = rowFor(orderID);
    if (!row) {
      return;
    }
    fetch('/orders/' + encodeURIComponent(orderID) + '/status-fragment', {
      credentials: 'same-origin'
    }).then(function (resp) {
      if (resp.redirected) {
        stopLive();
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
      }
    }).catch(function () {
      // Offline or aborted: keep the current cell.
    });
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
