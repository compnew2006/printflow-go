// Arabic browser-validation messages (inner tour 2026-12-23): the
// UI is Arabic but a required field left empty popped the
// browser's own English bubble ("Please fill out this field").
// This same-origin script (CSP default-src 'self', no inline
// handlers) swaps the native message for an Arabic one via
// setCustomValidity on the capture-phase `invalid` event, and
// clears its own message as soon as the user edits the field so a
// fixed field never stays blocked — a custom message another
// script set is never touched. Server-side validation is
// unchanged and remains the authority; with no JS the browser
// message is the old behaviour, nothing breaks.
(function () {
  'use strict';

  if (window.__printflowValidate) {
    return;
  }
  window.__printflowValidate = true;

  function messageFor(field) {
    var v = field.validity;
    if (!v) {
      return '';
    }
    if (v.valueMissing) {
      if (field.tagName === 'SELECT') {
        return 'اختار قيمة من القائمة — الخانة دي مطلوبة.';
      }
      if (field.type === 'checkbox' || field.type === 'radio') {
        return 'علّم على الخانة دي عشان تكمل.';
      }
      if (field.type === 'file') {
        return 'اختار ملف — الخانة دي مطلوبة.';
      }
      return 'الخانة دي مطلوبة — اكتب قيمة فيها.';
    }
    if (v.typeMismatch) {
      if (field.type === 'email') {
        return 'اكتب بريد إلكتروني صح زي name@example.com.';
      }
      if (field.type === 'url') {
        return 'اكتب رابط صح يبدأ بـ https://.';
      }
      return 'القيمة مش بالصيغة المطلوبة — راجعها وحاول تاني.';
    }
    if (v.patternMismatch) {
      return 'القيمة مش بالصيغة المطلوبة — راجع المثال المكتوب في الخانة.';
    }
    if (v.rangeUnderflow || v.rangeOverflow || v.stepMismatch) {
      return 'القيمة برّه النطاق المسموح — راجع الحد المكتوب جنب الخانة.';
    }
    if (v.tooLong) {
      return 'النص أطول من المسموح — اختصره شوية.';
    }
    if (v.tooShort) {
      return 'النص أقصر من المطلوب — كمّله شوية.';
    }
    if (v.badInput) {
      return 'اكتب قيمة صحيحة في الخانة دي.';
    }
    return '';
  }

  // The exact message this script put on each field, so edit
  // clearing below can tell ours from a custom message another
  // script set (which must survive edits untouched).
  var ownMessages = new WeakMap();

  document.addEventListener('invalid', function (event) {
    var field = event.target;
    if (!field || typeof field.setCustomValidity !== 'function') {
      return;
    }
    // Never stomp a custom message another script set on purpose:
    // a field already carrying a custom error keeps it, and only
    // messages recorded in ownMessages are cleared on edit below.
    if (field.validity && field.validity.customError) {
      return;
    }
    var msg = messageFor(field);
    if (msg) {
      field.setCustomValidity(msg);
      ownMessages.set(field, msg);
    }
  }, true);

  function clear(event) {
    var field = event.target;
    if (!field || typeof field.setCustomValidity !== 'function' ||
        !ownMessages.has(field)) {
      return;
    }
    var own = ownMessages.get(field);
    ownMessages.delete(field);
    // Another script replaced our message after we set it: the
    // current one is theirs, so leave it alone.
    if (typeof field.validationMessage === 'string' &&
        field.validationMessage !== own) {
      return;
    }
    if (field.validity && field.validity.customError) {
      field.setCustomValidity('');
    }
  }
  document.addEventListener('input', clear, true);
  document.addEventListener('change', clear, true);
})();
