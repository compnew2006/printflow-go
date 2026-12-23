// POS cashier client (EgyPrint gap audit 2026-12-14): keyboard
// shortcuts, on-screen numpad and modal dialogs for /pos.
//
// Same-origin external file like live.js, so CSP default-src 'self'
// allows it and the page needs no inline script. Progressive
// enhancement only: every action is a normal server form — F2 just
// focuses the product search, F9 submits the existing checkout
// form, the numpad types into the existing tendered input, and the
// dimension/returns <dialog>s contain the existing add-line/refund
// forms (rendered open server-side so a no-JS browser still sees
// them; this script closes them on load and reopens them as modals).
// No pricing logic here, ever: totals stay server-computed.
(function () {
  'use strict';

  var search = document.querySelector('#pos-product-search');
  var tendered = document.querySelector('#pos-tendered');
  var checkout = document.querySelector('#pos-checkout-form');

  // Wallet-link forms (inner tour 2026-12-23): the link button
  // stayed enabled with the empty placeholder (or no wallets at
  // all) picked, so clicking it only produced the browser's
  // English validation bubble. Disable it until a real wallet is
  // chosen and keep the Arabic hint visible meanwhile. The server
  // renders the button enabled so a no-JS browser can still link
  // (the server validates with an Arabic error); this only
  // tightens the JS path.
  var walletForms = document.querySelectorAll('[data-pos-wallet-link]');
  for (var w = 0; w < walletForms.length; w++) {
    (function (form) {
      var select = form.querySelector('[data-pos-wallet-select]');
      var submit = form.querySelector('[data-pos-wallet-submit]');
      var hint = form.querySelector('[data-pos-wallet-hint]');
      if (!select || !submit) {
        return;
      }
      var sync = function () {
        var valid = select.value !== '';
        submit.disabled = !valid;
        if (hint) {
          hint.hidden = valid;
        }
      };
      select.addEventListener('change', sync);
      sync();
    })(walletForms[w]);
  }

  // Dialogs: close the server-rendered open fallback, wire the
  // openers/closers, and auto-open one the server marked (returns
  // search results after a GET ?rq= round-trip).
  var dialogs = document.querySelectorAll('[data-pos-dialog]');
  for (var i = 0; i < dialogs.length; i++) {
    if (dialogs[i].open) {
      dialogs[i].close();
    }
    if (dialogs[i].hasAttribute('data-pos-autopen') &&
        typeof dialogs[i].showModal === 'function') {
      dialogs[i].showModal();
    }
  }
  var openers = document.querySelectorAll('[data-pos-open]');
  for (var j = 0; j < openers.length; j++) {
    openers[j].addEventListener('click', function () {
      var dialog = document.getElementById(this.getAttribute('data-pos-open'));
      if (dialog && typeof dialog.showModal === 'function') {
        dialog.showModal();
        var first = typeof dialog.querySelector === 'function' ?
          dialog.querySelector('input') : null;
        if (first) {
          first.focus();
        }
      }
    });
  }
  var closers = document.querySelectorAll('[data-pos-close]');
  for (var k = 0; k < closers.length; k++) {
    closers[k].addEventListener('click', function () {
      var dialog = this.closest('dialog');
      if (dialog) {
        dialog.close();
      }
    });
  }

  // Numpad: appends to the tendered input exactly like typing —
  // digits, one decimal point, backspace, clear. The server still
  // parses and validates the amount at checkout.
  var keys = document.querySelectorAll('[data-pos-key]');
  for (var n = 0; n < keys.length; n++) {
    keys[n].addEventListener('click', function () {
      if (!tendered) {
        return;
      }
      var key = this.getAttribute('data-pos-key');
      if (key === 'C') {
        tendered.value = '';
      } else if (key === '⌫') {
        tendered.value = tendered.value.slice(0, -1);
      } else if (key === '.') {
        if (tendered.value.indexOf('.') === -1) {
          tendered.value += tendered.value === '' ? '0.' : '.';
        }
      } else if (tendered.value.length < 12) {
        tendered.value += key;
      }
      tendered.focus();
    });
  }

  // F2 = product search, F9 = checkout. F9 is ignored while a
  // modal is open so confirming dimensions/returns can never sell
  // the cart by accident.
  document.addEventListener('keydown', function (event) {
    if (event.key === 'F2' && search) {
      event.preventDefault();
      search.focus();
      search.select();
    } else if (event.key === 'F9' && checkout) {
      if (document.querySelector('dialog[open]')) {
        return;
      }
      event.preventDefault();
      if (typeof checkout.requestSubmit === 'function') {
        checkout.requestSubmit();
      } else {
        checkout.submit();
      }
    }
  });
})();
