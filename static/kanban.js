// Production kanban drag-and-drop (EgyPrint gap audit 2026-12-14).
//
// Cards on /work-orders?view=board are draggable (HTML5 drag);
// dropping one on a stage column POSTs the EXISTING stage endpoint
// (POST /work-orders/{id}/stage, form-encoded stage + csrf_token,
// same origin) — the server's permission and transition rules are
// unchanged, so a refused move (403/422) leaves the card where it
// was and shows the server's message. The card only moves in the
// DOM after the server accepts; the live client (live.js, SSE with
// 15s polling fallback) then re-reads the stage fragment and keeps
// every open board in sync. No stage names live in this script:
// the column's data-kanban-column carries the canonical value the
// server rendered.
(function () {
  'use strict';

  var board = document.querySelector('[data-kanban-board]');
  if (!board) {
    return;
  }
  var csrf = board.getAttribute('data-csrf-token') || '';
  var errorBox = document.querySelector('[data-kanban-error]');
  var dragged = null;

  function showError(message) {
    if (!errorBox) {
      return;
    }
    errorBox.textContent = message;
    errorBox.hidden = !message;
  }

  function recount(column) {
    if (!column) {
      return;
    }
    var badge = column.querySelector('[data-kanban-count]');
    if (badge) {
      badge.textContent = column.querySelectorAll('[data-order-id]').length;
    }
  }

  board.addEventListener('dragstart', function (event) {
    var card = event.target.closest('[data-order-id]');
    if (!card) {
      return;
    }
    dragged = card;
    event.dataTransfer.effectAllowed = 'move';
    event.dataTransfer.setData('text/plain', card.getAttribute('data-order-id'));
  });

  board.addEventListener('dragend', function () {
    dragged = null;
  });

  var columns = board.querySelectorAll('[data-kanban-column]');
  columns.forEach(function (column) {
    column.addEventListener('dragover', function (event) {
      if (!dragged) {
        return;
      }
      event.preventDefault();
      event.dataTransfer.dropEffect = 'move';
    });

    column.addEventListener('drop', function (event) {
      event.preventDefault();
      var card = dragged;
      dragged = null;
      if (!card || card.parentElement === column) {
        return;
      }
      var orderID = card.getAttribute('data-order-id');
      var stage = column.getAttribute('data-kanban-column');
      var body = new URLSearchParams();
      body.set('csrf_token', csrf);
      body.set('stage', stage);
      showError('');
      fetch('/work-orders/' + encodeURIComponent(orderID) + '/stage', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: body.toString()
      }).then(function (resp) {
        if (resp.redirected && resp.url.indexOf('/login') !== -1) {
          window.location.reload();
          return null;
        }
        if (!resp.ok) {
          return resp.text().then(function (text) {
            showError(text.trim() || 'النقل اترفض — راجع صلاحيتك أو ترتيب المراحل');
          });
        }
        // Accepted: move the card now; live.js re-reads the stage
        // fragment on the SSE event and confirms the badge.
        var empty = column.querySelector('.empty');
        if (empty) {
          empty.remove();
        }
        var from = card.parentElement;
        column.appendChild(card);
        recount(from);
        recount(column);
        return null;
      }).catch(function () {
        showError('النقل ما وصلش للسيرفر — جرب تاني');
      });
    });
  });
})();
