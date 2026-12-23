// Behavioural test for workorder.js (Enter guard on pricing line
// forms). Run: node static/workorder.test.js
'use strict';
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const SOURCE = fs.readFileSync(path.join(__dirname, 'workorder.js'), 'utf8');

function form() {
  return {
    listeners: {},
    submitted: 0,
    addEventListener(t, fn) { this.listeners[t] = fn; },
    requestSubmit() { this.submitted++; },
  };
}
const guarded = form();
const plain = form();
const documentStub = {
  querySelectorAll(sel) {
    return sel === 'form[data-no-enter-submit]' ? [guarded] : [];
  },
};
vm.runInNewContext(SOURCE, { document: documentStub });

assert.strictEqual(typeof guarded.listeners.keydown, 'function',
  'guarded line form gets a keydown handler');
assert.strictEqual(plain.listeners.keydown, undefined,
  'unguarded forms are untouched');

function press(target, opts) {
  const ev = Object.assign({
    key: 'Enter', target, ctrlKey: false, metaKey: false,
    defaultPrevented: false,
    preventDefault() { this.defaultPrevented = true; },
  }, opts || {});
  guarded.listeners.keydown(ev);
  return ev;
}

// Enter in a field or a dropdown must NOT submit the line.
for (const target of [
  { tagName: 'INPUT', type: 'text' },
  { tagName: 'INPUT', type: 'number' },
  { tagName: 'INPUT', type: 'checkbox' },
  { tagName: 'SELECT' },
]) {
  const ev = press(target);
  assert.strictEqual(ev.defaultPrevented, true,
    'Enter prevented on ' + target.tagName + '/' + (target.type || ''));
}
assert.strictEqual(guarded.submitted, 0, 'plain Enter never submits');

// The explicit submit button keeps working with Enter (a11y).
let ev = press({ tagName: 'BUTTON', type: 'submit' });
assert.strictEqual(ev.defaultPrevented, false, 'Enter on submit button allowed');
ev = press({ tagName: 'INPUT', type: 'submit' });
assert.strictEqual(ev.defaultPrevented, false, 'Enter on submit input allowed');

// Textarea newline is not a submit.
ev = press({ tagName: 'TEXTAREA' });
assert.strictEqual(ev.defaultPrevented, false, 'Enter in textarea allowed');

// Other keys pass through.
ev = press({ tagName: 'INPUT', type: 'text' }, { key: 'a' });
assert.strictEqual(ev.defaultPrevented, false, 'non-Enter keys untouched');
ev = press({ tagName: 'SELECT' }, { key: 'ArrowDown' });
assert.strictEqual(ev.defaultPrevented, false, 'dropdown arrows untouched');

// Ctrl/Cmd+Enter is the explicit keyboard submit.
ev = press({ tagName: 'INPUT', type: 'text' }, { ctrlKey: true });
assert.strictEqual(ev.defaultPrevented, true, 'Ctrl+Enter handled explicitly');
assert.strictEqual(guarded.submitted, 1, 'Ctrl+Enter submits once');
ev = press({ tagName: 'SELECT' }, { metaKey: true });
assert.strictEqual(guarded.submitted, 2, 'Cmd+Enter submits once');
// In a textarea plain Enter is a newline (above), Ctrl+Enter submits.
ev = press({ tagName: 'TEXTAREA' }, { ctrlKey: true });
assert.strictEqual(ev.defaultPrevented, true, 'Ctrl+Enter in textarea handled');
assert.strictEqual(guarded.submitted, 3, 'Ctrl+Enter in textarea submits once');

// Enter confirming an IME composition belongs to the input method:
// never prevented, never a submit — even with Ctrl held.
ev = press({ tagName: 'INPUT', type: 'text' }, { isComposing: true });
assert.strictEqual(ev.defaultPrevented, false, 'composing Enter untouched');
ev = press({ tagName: 'INPUT', type: 'text' }, { isComposing: true, ctrlKey: true });
assert.strictEqual(ev.defaultPrevented, false, 'composing Ctrl+Enter untouched');
assert.strictEqual(guarded.submitted, 3, 'composing Enter never submits');

console.log('workorder.test.js: ok');
