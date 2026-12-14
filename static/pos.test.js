// Behavioural test for pos.js (POS shortcuts/numpad/dialogs).
// Run: node static/pos.test.js
'use strict';
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const SOURCE = fs.readFileSync(path.join(__dirname, 'pos.js'), 'utf8');

function el(attrs) {
  return {
    attrs: attrs || {}, value: '', open: false, focused: false,
    listeners: {},
    getAttribute(n) { return this.attrs[n] || null; },
    hasAttribute(n) { return n in this.attrs; },
    addEventListener(t, fn) { this.listeners[t] = fn; },
    focus() { this.focused = true; },
    select() { this.selected = true; },
    showModal() { this.open = true; this.modal = true; },
    close() { this.open = false; },
    requestSubmit() { this.submitted = true; },
  };
}

const search = el({ id: 'pos-product-search' });
const tendered = el({ id: 'pos-tendered' });
const checkout = el({ id: 'pos-checkout-form' });
const dialog = el({ id: 'dim-x', 'data-pos-dialog': '' });
dialog.open = true; // server renders open (no-JS fallback); JS closes it
const opener = el({ 'data-pos-open': 'dim-x' });
const closer = el({ 'data-pos-close': '' });
closer.closest = () => dialog;
const keys = ['1', '2', '.', '.', '5', '⌫', 'C', '7'].map((k) => el({ 'data-pos-key': k }));
let keydown = null;
const byId = { 'pos-product-search': search, 'pos-tendered': tendered, 'pos-checkout-form': checkout, 'dim-x': dialog };
const documentStub = {
  querySelector(sel) {
    if (sel.startsWith('#')) return byId[sel.slice(1)] || null;
    if (sel === 'dialog[open]') return dialog.open ? dialog : null;
    return null;
  },
  querySelectorAll(sel) {
    if (sel === '[data-pos-key]') return keys;
    if (sel === '[data-pos-open]') return [opener];
    if (sel === '[data-pos-close]') return [closer];
    if (sel === '[data-pos-dialog]') return [dialog];
    return [];
  },
  getElementById(id) { return byId[id] || null; },
  addEventListener(t, fn) { if (t === 'keydown') keydown = fn; },
};
vm.runInNewContext(SOURCE, { document: documentStub, window: {} });

assert.strictEqual(dialog.open, false, 'JS closes server-open dialogs on load');
opener.listeners.click.call(opener);
assert.strictEqual(dialog.open, true, 'opener showModal');
assert.strictEqual(dialog.modal, true);
closer.listeners.click.call(closer);
assert.strictEqual(dialog.open, false, 'closer closes dialog');

let prevented = 0;
const ev = (key) => ({ key, preventDefault() { prevented++; } });
keydown(ev('F2'));
assert.strictEqual(search.focused, true, 'F2 focuses product search');
keydown(ev('F9'));
assert.strictEqual(checkout.submitted, true, 'F9 submits checkout');
dialog.open = true;
checkout.submitted = false;
keydown(ev('F9'));
assert.strictEqual(checkout.submitted, false, 'F9 ignored while a dialog is open');
dialog.open = false;
assert.ok(prevented >= 2, 'F2/F9 preventDefault');

for (const k of keys) k.listeners.click.call(k);
assert.strictEqual(tendered.value, '7', 'numpad appends, one dot, backspace, clear');
console.log('pos.test.js ok');
