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
//     GET /orders/{id}/status-fragment, and swaps the stage cell.
//     It NEVER applies the event payload blindly: the hub drops
//     events for slow subscribers, so the fragment (current server
//     state) is the only truth. The event is just a "this order
//     changed" signal — only its order id is read.
//   - There is no event replay, so on every (re)connect (onopen) it
//     refreshes all visible rows once to catch anything missed.
//   - Fallback: if EventSource is unavailable or errors, it polls
//     the visible rows' fragments every 15s until the stream is
//     open again (EventSource auto-reconnects on its own).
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

  // refreshRow re-reads one order's status fragment and swaps its
  // stage cell. A failed read (offline, session expired, order gone)
  // leaves the cell as-is; the next event, reconnect refresh or poll
  // retries.
  function refreshRow(orderID) {
    var row = rowFor(orderID);
    if (!row) {
      return;
    }
    fetch('/orders/' + encodeURIComponent(orderID) + '/status-fragment', {
      credentials: 'same-origin'
    }).then(function (resp) {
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

  var pollTimer = null;
  function startPolling() {
    if (pollTimer !== null) {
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

  var source = new EventSource('/events');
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
