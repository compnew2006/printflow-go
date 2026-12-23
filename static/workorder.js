// Work-order pricing page client (live tour 2026-12-23): Enter
// inside a pricing line form's fields/dropdowns submitted the whole
// line by accident (picking paper/machine with Enter added a
// half-filled line to the draft).
//
// Same-origin external file like live.js/pos.js, so CSP
// default-src 'self' allows it and the page needs no inline script.
// Progressive enhancement only: without JS the forms submit exactly
// as before. The guard is scoped to forms the template marks
// data-no-enter-submit (the 12 pricing line forms); customer /
// discount / finalise / delete forms keep normal Enter behaviour.
//
// Plain Enter is prevented on inputs and selects only. It stays
// allowed on the explicit submit button/input (keyboard users
// activate the focused button with Enter — that IS the explicit
// submit) and in textareas (newline). Ctrl/Cmd+Enter is the
// explicit keyboard submit from a field, a dropdown or a textarea
// (plain Enter in a textarea still just adds a newline). Enter
// that confirms an IME composition (ev.isComposing) is never
// touched — it belongs to the input method, not the form.
(function () {
  'use strict';

  var forms = document.querySelectorAll('form[data-no-enter-submit]');
  for (var i = 0; i < forms.length; i++) {
    (function (form) {
      form.addEventListener('keydown', function (ev) {
        if (ev.key !== 'Enter' || ev.isComposing) {
          return;
        }
        var target = ev.target || {};
        var tag = target.tagName || '';
        if (tag === 'BUTTON') {
          return;
        }
        if (tag === 'INPUT' && (target.type === 'submit' || target.type === 'button')) {
          return;
        }
        if (tag === 'TEXTAREA' && !ev.ctrlKey && !ev.metaKey) {
          return; // plain Enter in a textarea is a newline
        }
        if (tag !== 'INPUT' && tag !== 'SELECT' && tag !== 'TEXTAREA') {
          return;
        }
        ev.preventDefault();
        if (ev.ctrlKey || ev.metaKey) {
          if (typeof form.requestSubmit === 'function') {
            form.requestSubmit();
          } else if (typeof form.submit === 'function') {
            form.submit();
          }
        }
      });
    })(forms[i]);
  }
})();
