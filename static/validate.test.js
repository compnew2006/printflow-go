// Behavioural test for validate.js (Arabic validation messages).
// Run: node static/validate.test.js
'use strict';
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const SOURCE = fs.readFileSync(path.join(__dirname, 'validate.js'), 'utf8');

const listeners = {};
const documentStub = {
  addEventListener(t, fn, capture) { listeners[t] = { fn, capture }; },
};
vm.runInNewContext(SOURCE, { document: documentStub, window: {} });

assert.strictEqual(listeners.invalid.capture, true, 'invalid heard in capture phase');

function field(tagName, type, validity) {
  return {
    tagName, type, validity, message: null, validationMessage: '',
    setCustomValidity(m) {
      this.message = m;
      this.validationMessage = m;
      this.validity.customError = m !== '';
    },
  };
}
const fire = (type, target) => listeners[type].fn({ target });

const name = field('INPUT', 'text', { valueMissing: true });
fire('invalid', name);
assert.match(name.message, /مطلوبة/, 'required text gets Arabic message');
fire('input', name);
assert.strictEqual(name.message, '', 'editing clears the custom message');

const wallet = field('SELECT', 'select-one', { valueMissing: true });
fire('invalid', wallet);
assert.match(wallet.message, /اختار قيمة من القائمة/, 'required select asks for a pick');

const email = field('INPUT', 'email', { typeMismatch: true });
fire('invalid', email);
assert.match(email.message, /بريد إلكتروني/, 'email mismatch is Arabic');

const preset = field('INPUT', 'text', { valueMissing: true, customError: true });
preset.setCustomValidity('رسالة مقصودة');
fire('invalid', preset);
assert.strictEqual(preset.message, 'رسالة مقصودة', 'existing custom message kept');
// Editing must not clear a message another script set: only the
// messages validate.js itself put on a field are cleared on edit.
fire('input', preset);
assert.strictEqual(preset.message, 'رسالة مقصودة', 'edit keeps another script\'s message');
fire('change', preset);
assert.strictEqual(preset.message, 'رسالة مقصودة', 'change keeps another script\'s message');

// If another script replaces our message after we set it, the
// replacement is theirs — editing must not clear it either.
const replaced = field('INPUT', 'text', { valueMissing: true });
fire('invalid', replaced);
assert.match(replaced.message, /مطلوبة/, 'our message set first');
replaced.setCustomValidity('رسالة سكربت تاني');
fire('input', replaced);
assert.strictEqual(replaced.message, 'رسالة سكربت تاني', 'edit keeps a message that replaced ours');

// Our own message still clears on change, not only on input.
const changed = field('INPUT', 'text', { valueMissing: true });
fire('invalid', changed);
fire('change', changed);
assert.strictEqual(changed.message, '', 'change clears our custom message');

console.log('validate.test.js ok');
