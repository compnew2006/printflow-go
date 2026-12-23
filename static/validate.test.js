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
    tagName, type, validity, message: null,
    setCustomValidity(m) {
      this.message = m;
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
preset.message = 'رسالة مقصودة';
fire('invalid', preset);
assert.strictEqual(preset.message, 'رسالة مقصودة', 'existing custom message kept');

console.log('validate.test.js ok');
