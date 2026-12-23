// Behavioural test for the portal mode of live.js (Stage 10, F10).
//
// Run: node static/live.test.js   (no dependencies; stubs the DOM,
// EventSource, fetch and timers, then executes live.js in a vm).
//
// Why the cap exists: browsers allow ~6 concurrent connections per
// origin over HTTP/1.1, and an SSE stream holds its connection
// indefinitely. One stream per portal row therefore starves the
// status-fragment fetches once a customer has >=6 jobs in
// production: live refreshes AND the 15s polling fallback queue
// behind streams that never end. live.js must cap concurrent
// portal streams at the first 4 rows (leaving headroom connections
// for fragment fetches) and run every remaining row polling-only.
'use strict';

const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SOURCE = fs.readFileSync(path.join(__dirname, 'live.js'), 'utf8');
const TOKEN = 'a'.repeat(64);

// runPortal executes live.js on a fake /p/<token> page with rowCount
// job rows (ids order-1..order-N) and returns everything it touched.
function runPortal(rowCount, fetchStatus) {
  const rows = [];
  for (let i = 1; i <= rowCount; i++) {
    const id = 'order-' + i;
    rows.push({
      id,
      cell: { innerHTML: '' },
      getAttribute(name) {
        return name === 'data-order-id' ? id : null;
      },
      querySelector(sel) {
        return sel === '[data-stage-cell]' ? this.cell : null;
      },
    });
  }

  const sources = [];
  class FakeEventSource {
    constructor(url) {
      this.url = url;
      this.listeners = {};
      this.closed = false;
      sources.push(this);
    }
    addEventListener(type, fn) {
      this.listeners[type] = fn;
    }
    close() {
      this.closed = true;
    }
  }

  const intervals = new Map(); // handle -> {fn, ms}
  let nextHandle = 1;
  const cleared = [];
  const fetches = [];

  const sandbox = {
    window: { location: { pathname: '/p/' + TOKEN }, addEventListener() {} },
    document: {
      activeElement: null,
      querySelectorAll(sel) {
        if (sel === '[data-order-id]') {
          return rows;
        }
        return []; // shell menus / selects: none on a portal page
      },
      addEventListener() {},
      querySelector(sel) {
        const m = sel.match(/^\[data-order-id="(.+)"\]$/);
        return m ? rows.find((r) => r.id === m[1]) || null : null;
      },
    },
    CSS: { escape: (s) => s },
    EventSource: FakeEventSource,
    fetch(url) {
      fetches.push(url);
      const status = fetchStatus || 200;
      return Promise.resolve({
        redirected: false,
        status,
        ok: status === 200,
        text: () => Promise.resolve('<span data-stage="x"></span>'),
      });
    },
    setInterval(fn, ms) {
      const handle = nextHandle++;
      intervals.set(handle, { fn, ms });
      return handle;
    },
    clearInterval(handle) {
      cleared.push(handle);
      intervals.delete(handle);
    },
  };

  vm.runInNewContext(SOURCE, sandbox, { filename: 'live.js' });
  return { rows, sources, intervals, cleared, fetches };
}

function streamOrderIDs(sources) {
  return sources.map((s) => {
    const m = s.url.match(/^\/events\?order=([^&]+)&portal_token=/);
    assert.ok(m, 'unexpected stream URL: ' + s.url);
    return decodeURIComponent(m[1]);
  });
}

async function flush() {
  // Let the fetch promise chains in refreshRow settle.
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
}

// Shell chrome (design Group 1): top-bar menus close each other, an
// outside click and Esc close all, and selects mirror the chosen
// option into title=.
function runShell() {
  function fakeMenu() {
    const listeners = {};
    const summary = {
      focused: false,
      focus() { this.focused = true; },
    };
    return {
      open: false,
      summary,
      listeners,
      addEventListener(type, fn) { listeners[type] = fn; },
      contains(target) { return target === this; },
      querySelector(sel) { return sel === 'summary' ? summary : null; },
    };
  }
  const menus = [fakeMenu(), fakeMenu()];
  const selectListeners = {};
  const select = {
    options: [{ text: 'SM102 — 1010' }, { text: 'ماكينة طويلة الاسم — سعر الورقة 6.00' }],
    selectedIndex: 1,
    title: '',
    addEventListener(type, fn) { selectListeners[type] = fn; },
  };
  const docListeners = {};
  const sandbox = {
    window: { location: { pathname: '/customers' }, addEventListener() {} },
    document: {
      activeElement: null,
      querySelectorAll(sel) {
        if (sel.includes('.shell-apps')) return menus;
        if (sel === 'select') return [select];
        return [];
      },
      querySelector() { return null; },
      addEventListener(type, fn) { docListeners[type] = fn; },
    },
    CSS: { escape: (x) => x },
    EventSource: class {},
    fetch: () => Promise.reject(new Error('no fetch in shell test')),
    setInterval: () => 1,
    clearInterval() {},
  };
  vm.runInNewContext(SOURCE, sandbox, { filename: 'live.js' });
  return { menus, select, selectListeners, docListeners };
}

function shellAssertions() {
  const { menus, select, selectListeners, docListeners } = runShell();
  // Opening one menu closes the other.
  menus[0].open = true;
  menus[0].listeners.toggle();
  menus[1].open = true;
  menus[1].listeners.toggle();
  assert.strictEqual(menus[0].open, false, 'opening prefs closes apps launcher');
  assert.strictEqual(menus[1].open, true);
  // A click inside a menu keeps it open; outside closes all.
  docListeners.click({ target: menus[1] });
  assert.strictEqual(menus[1].open, true, 'inside click keeps menu open');
  docListeners.click({ target: {} });
  assert.strictEqual(menus[1].open, false, 'outside click closes menus');
  // Esc closes and refocuses the summary.
  menus[0].open = true;
  docListeners.keydown({ key: 'Escape' });
  assert.strictEqual(menus[0].open, false, 'Esc closes menus');
  assert.strictEqual(menus[0].summary.focused, true, 'Esc refocuses summary');
  // Select title mirrors the full chosen option, and follows change.
  assert.strictEqual(select.title, 'ماكينة طويلة الاسم — سعر الورقة 6.00');
  select.selectedIndex = 0;
  selectListeners.change();
  assert.strictEqual(select.title, 'SM102 — 1010');
}

// Submit busy state (open-UI polish PR-C): a POST submit marks the
// submitter busy (spinner class + aria-busy) and guards against a
// second submit, but must NOT disable the submitter synchronously:
// disabling inside the submit handler drops the submitter's
// name/value from the constructed entry list (verified headless:
// sync disable lost decision=approve, setTimeout(0) kept it —
// storefront_request.html's approve/reject buttons carry
// name="decision"). GET filter/search forms, target=_blank,
// data-no-busy opt-outs and already-prevented submits stay
// untouched; a bfcache pageshow restores the button.
function runSubmit() {
  const docListeners = {};
  const winListeners = {};
  const timers = [];
  const sandbox = {
    window: {
      location: { pathname: '/customers' },
      addEventListener(type, fn) { winListeners[type] = fn; },
      getComputedStyle() {
        return {
          backgroundColor: 'rgb(22, 101, 52)',
          color: 'rgb(255, 255, 255)',
          borderTopColor: 'rgb(22, 101, 52)',
        };
      },
    },
    document: {
      activeElement: null,
      querySelectorAll() { return []; },
      querySelector() { return null; },
      addEventListener(type, fn) { docListeners[type] = fn; },
    },
    CSS: { escape: (x) => x },
    EventSource: class {},
    fetch: () => Promise.reject(new Error('no fetch in submit test')),
    setInterval: () => 1,
    clearInterval() {},
    setTimeout(fn, ms) { timers.push({ fn, ms }); return timers.length; },
  };
  vm.runInNewContext(SOURCE, sandbox, { filename: 'live.js' });
  return {
    docListeners,
    winListeners,
    flushTimers() {
      const queued = timers.splice(0);
      for (const { fn } of queued) fn();
    },
  };
}

function fakeButton(name, value) {
  const classes = new Set();
  const attrs = {};
  const props = {};
  return {
    name: name || '',
    value: value || '',
    disabled: false,
    classes,
    attrs,
    props,
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); },
    },
    setAttribute(n, v) { attrs[n] = v; },
    removeAttribute(n) { delete attrs[n]; },
    getAttribute(n) { return n in attrs ? attrs[n] : null; },
    style: {
      setProperty(n, v) { props[n] = v; },
      removeProperty(n) { delete props[n]; },
    },
  };
}

function fakeForm(opts) {
  const o = opts || {};
  const attrs = Object.assign({}, o.attrs);
  if (!('method' in attrs)) attrs.method = o.method || 'post';
  if (o.target && !('target' in attrs)) attrs.target = o.target;
  const btn = o.button === undefined ? fakeButton() : o.button;
  return {
    // method/target properties mirror the attributes unless a
    // test shadows them with a named control (see below).
    method: o.methodShadow !== undefined ? o.methodShadow : attrs.method,
    target: o.targetShadow !== undefined ? o.targetShadow : (attrs.target || ''),
    button: btn,
    attrs,
    hasAttribute(n) { return n in attrs; },
    setAttribute(n, v) { attrs[n] = v; },
    removeAttribute(n) { delete attrs[n]; },
    getAttribute(n) { return n in attrs ? attrs[n] : null; },
    querySelector() { return btn; },
  };
}

function submitEvent(form, submitter) {
  return {
    target: form,
    submitter: submitter === undefined ? form.button : submitter,
    defaultPrevented: false,
    preventDefault() { this.defaultPrevented = true; },
  };
}

function submitAssertions() {
  // POST with a named submitter: busy immediately, disabled only
  // after the entry list is constructed (deferred tick), second
  // submit prevented, bfcache pageshow restores everything.
  {
    const { docListeners, winListeners, flushTimers } = runSubmit();
    assert.strictEqual(typeof docListeners.submit, 'function',
      'live.js registers a document submit handler');
    const btn = fakeButton('decision', 'approve');
    const form = fakeForm({ button: btn });
    const ev = submitEvent(form);
    docListeners.submit(ev);
    assert.strictEqual(ev.defaultPrevented, false, 'first submit proceeds');
    assert.ok(btn.classes.has('is-busy'), 'submitter gets is-busy spinner class');
    assert.strictEqual(btn.attrs['aria-busy'], 'true');
    assert.strictEqual(form.attrs['aria-busy'], 'true');
    assert.strictEqual(btn.disabled, false,
      'submitter must not be disabled synchronously (entry list would drop decision=approve)');
    assert.strictEqual(btn.props['--pf-busy-bg'], 'rgb(22, 101, 52)',
      'busy colours captured so disabled styling does not grey the CTA');
    flushTimers();
    assert.strictEqual(btn.disabled, true, 'disabled after the deferred tick');
    const again = submitEvent(form);
    docListeners.submit(again);
    assert.strictEqual(again.defaultPrevented, true, 'double submit prevented');
    // A non-persisted pageshow (normal load) does not restore.
    winListeners.pageshow({ persisted: false });
    assert.strictEqual(btn.disabled, true);
    // bfcache back restores: class, aria, disabled, captured vars,
    // and the guard, so the form can submit again.
    winListeners.pageshow({ persisted: true });
    assert.strictEqual(btn.disabled, false, 'pageshow restores disabled');
    assert.ok(!btn.classes.has('is-busy'), 'pageshow removes is-busy');
    assert.strictEqual(btn.attrs['aria-busy'], undefined);
    assert.strictEqual(form.attrs['aria-busy'], undefined);
    assert.strictEqual(btn.props['--pf-busy-bg'], undefined);
    const third = submitEvent(form);
    docListeners.submit(third);
    assert.strictEqual(third.defaultPrevented, false, 'form submittable after restore');
  }

  // Exclusions stay completely untouched and unguarded.
  for (const [label, form] of [
    ['GET filter form', fakeForm({ method: 'get' })],
    ['data-no-busy opt-out', fakeForm({ attrs: { 'data-no-busy': '' } })],
    ['target=_blank', fakeForm({ target: '_blank' })],
  ]) {
    const { docListeners, flushTimers } = runSubmit();
    const ev = submitEvent(form);
    docListeners.submit(ev);
    flushTimers();
    assert.strictEqual(ev.defaultPrevented, false, label + ' proceeds');
    assert.ok(!form.button.classes.has('is-busy'), label + ' gets no spinner');
    assert.strictEqual(form.button.disabled, false, label + ' not disabled');
    const again = submitEvent(form);
    docListeners.submit(again);
    assert.strictEqual(again.defaultPrevented, false, label + ' not guarded');
  }

  // Already prevented by an earlier handler: untouched. Prevented
  // by a later handler (after ours ran): the deferred tick sees
  // defaultPrevented and restores instead of disabling.
  {
    const { docListeners, flushTimers } = runSubmit();
    const form = fakeForm({});
    const ev = submitEvent(form);
    ev.preventDefault();
    docListeners.submit(ev);
    flushTimers();
    assert.ok(!form.button.classes.has('is-busy'), 'prevented submit untouched');

    const form2 = fakeForm({});
    const ev2 = submitEvent(form2);
    docListeners.submit(ev2);
    assert.ok(form2.button.classes.has('is-busy'));
    ev2.preventDefault(); // a later-registered handler cancels
    flushTimers();
    assert.ok(!form2.button.classes.has('is-busy'),
      'late-prevented submit restores instead of sticking busy');
    assert.strictEqual(form2.button.disabled, false);
    const retry = submitEvent(form2);
    docListeners.submit(retry);
    assert.strictEqual(retry.defaultPrevented, false, 'guard cleared after late prevent');
  }

  // No submitter (POS F9 requestSubmit() passes none): fall back
  // to the form's submit button. No button at all: form-level
  // aria-busy + guard only.
  {
    const { docListeners, flushTimers } = runSubmit();
    const form = fakeForm({});
    docListeners.submit(submitEvent(form, null));
    assert.ok(form.button.classes.has('is-busy'), 'F9 fallback marks checkout button');
    flushTimers();
    assert.strictEqual(form.button.disabled, true);

    const bare = fakeForm({ button: null });
    const ev = submitEvent(bare, null);
    docListeners.submit(ev);
    assert.strictEqual(bare.attrs['aria-busy'], 'true');
    const again = submitEvent(bare, null);
    docListeners.submit(again);
    assert.strictEqual(again.defaultPrevented, true, 'buttonless form still guarded');
  }

  // Named controls shadow form properties: the POS checkout form
  // has <select name="method">, so form.method is the select
  // element, not "post" (found headless — F9 checkout never went
  // busy). The handler must read the attributes, not the
  // properties. Same for a name="target" control.
  {
    const { docListeners, flushTimers } = runSubmit();
    const form = fakeForm({ methodShadow: { tagName: 'SELECT' }, targetShadow: { tagName: 'INPUT' } });
    docListeners.submit(submitEvent(form));
    flushTimers();
    assert.ok(form.button.classes.has('is-busy'),
      'named method/target controls must not shadow the busy check');
    assert.strictEqual(form.button.disabled, true);
  }

  // Submitter overrides: formMethod=get and formTarget=_blank on
  // the button exclude even a POST form.
  {
    const { docListeners, flushTimers } = runSubmit();
    const getBtn = fakeButton();
    getBtn.formMethod = 'get';
    const form = fakeForm({ button: getBtn });
    docListeners.submit(submitEvent(form));
    flushTimers();
    assert.ok(!getBtn.classes.has('is-busy'), 'formMethod=get untouched');
    const blankBtn = fakeButton();
    blankBtn.formTarget = '_blank';
    const form2 = fakeForm({ button: blankBtn });
    docListeners.submit(submitEvent(form2));
    flushTimers();
    assert.ok(!blankBtn.classes.has('is-busy'), 'formTarget=_blank untouched');
  }

  // A second, DIFFERENT submitter on the same form (approve then
  // reject, or a second stage-move button) is prevented too: the
  // guard is per-form, not per-button. The second button itself
  // stays untouched — only the first submitter carries busy.
  {
    const { docListeners, flushTimers } = runSubmit();
    const first = fakeButton('decision', 'approve');
    const second = fakeButton('decision', 'reject');
    const form = fakeForm({ button: first });
    docListeners.submit(submitEvent(form, first));
    flushTimers();
    const ev = submitEvent(form, second);
    docListeners.submit(ev);
    assert.strictEqual(ev.defaultPrevented, true,
      'second different button on same form prevented');
    assert.ok(!second.classes.has('is-busy'), 'second button not marked busy');
    assert.strictEqual(second.disabled, false, 'second button not disabled');
    assert.strictEqual(first.disabled, true, 'first button still busy-disabled');
  }

  // Two different forms may be busy at the same time (documented
  // behaviour: the guard is per-form, there is no global lock —
  // e.g. two stage-move rows submitted in quick succession each
  // navigate on their own response). Both restore on bfcache.
  {
    const { docListeners, winListeners, flushTimers } = runSubmit();
    const formA = fakeForm({});
    const formB = fakeForm({});
    const evA = submitEvent(formA);
    const evB = submitEvent(formB);
    docListeners.submit(evA);
    docListeners.submit(evB);
    assert.strictEqual(evA.defaultPrevented, false, 'first form proceeds');
    assert.strictEqual(evB.defaultPrevented, false,
      'second form not blocked by first form busy state');
    assert.ok(formA.button.classes.has('is-busy'), 'form A busy');
    assert.ok(formB.button.classes.has('is-busy'), 'form B busy simultaneously');
    flushTimers();
    assert.strictEqual(formA.button.disabled, true);
    assert.strictEqual(formB.button.disabled, true);
    winListeners.pageshow({ persisted: true });
    assert.strictEqual(formA.button.disabled, false, 'pageshow restores form A');
    assert.strictEqual(formB.button.disabled, false, 'pageshow restores form B');
    assert.ok(!formA.button.classes.has('is-busy'));
    assert.ok(!formB.button.classes.has('is-busy'));
  }

  // Restore must return the button to its PRIOR disabled state,
  // not blindly enable it: a button already disabled before the
  // submit (e.g. the F9 fallback checkout button disabled by
  // pos.js while the cart is empty, or a programmatic submit)
  // must still be disabled after a bfcache restore or a
  // late-prevent — busy state never grants enablement.
  {
    const { docListeners, winListeners, flushTimers } = runSubmit();
    const btn = fakeButton();
    btn.disabled = true;
    const form = fakeForm({ button: btn });
    docListeners.submit(submitEvent(form));
    assert.ok(btn.classes.has('is-busy'));
    flushTimers();
    assert.strictEqual(btn.disabled, true);
    winListeners.pageshow({ persisted: true });
    assert.ok(!btn.classes.has('is-busy'), 'pageshow removes is-busy');
    assert.strictEqual(btn.disabled, true,
      'pageshow restores prior disabled state, does not enable');

    const btn2 = fakeButton();
    btn2.disabled = true;
    const form2 = fakeForm({ button: btn2 });
    const ev2 = submitEvent(form2);
    docListeners.submit(ev2);
    ev2.preventDefault(); // later handler cancels
    flushTimers();
    assert.ok(!btn2.classes.has('is-busy'), 'late-prevent removes is-busy');
    assert.strictEqual(btn2.disabled, true,
      'late-prevent restores prior disabled state, does not enable');
  }
}

async function main() {
  // 8 rows: exactly the first 4 get a stream; rows 5-8 are
  // polling-only (one 15s interval each, no EventSource).
  {
    const { sources, intervals, fetches } = runPortal(8);
    assert.strictEqual(sources.length, 4, 'portal streams must cap at 4');
    assert.deepStrictEqual(streamOrderIDs(sources), [
      'order-1',
      'order-2',
      'order-3',
      'order-4',
    ]);
    assert.strictEqual(intervals.size, 4, 'rows past the cap poll only');
    for (const { ms } of intervals.values()) {
      assert.strictEqual(ms, 15000, 'polling-only rows poll every 15s');
    }
    // One polling tick re-reads exactly the polling-only rows'
    // fragments — proof they stay current without a stream, over
    // the headroom connections the cap leaves free.
    for (const { fn } of [...intervals.values()]) {
      fn();
    }
    await flush();
    assert.deepStrictEqual(fetches.sort(), [
      '/p/' + TOKEN + '/orders/order-5/status-fragment',
      '/p/' + TOKEN + '/orders/order-6/status-fragment',
      '/p/' + TOKEN + '/orders/order-7/status-fragment',
      '/p/' + TOKEN + '/orders/order-8/status-fragment',
    ]);
  }

  // 6 rows is the old breaking point (>=6 streams starved every
  // fragment fetch): still 4 streams + 2 polling-only.
  {
    const { sources, intervals } = runPortal(6);
    assert.strictEqual(sources.length, 4);
    assert.strictEqual(intervals.size, 2);
  }

  // At or under the cap every row streams and nothing polls until a
  // stream actually drops.
  {
    const { sources, intervals } = runPortal(4);
    assert.strictEqual(sources.length, 4);
    assert.strictEqual(intervals.size, 0);
    // A dropped stream falls back to its own 15s polling, and a
    // reconnect stops that polling again.
    sources[0].onerror();
    assert.strictEqual(intervals.size, 1);
    assert.strictEqual([...intervals.values()][0].ms, 15000);
    sources[0].onopen();
    assert.strictEqual(intervals.size, 0);
    await flush();
  }

  // A polling-only row whose fragment 404s (token revoked/expired)
  // stops polling instead of retrying a dead credential.
  {
    const { intervals, cleared } = runPortal(5, 404);
    assert.strictEqual(intervals.size, 1);
    const [handle, { fn }] = [...intervals.entries()][0];
    fn();
    await flush();
    assert.deepStrictEqual(cleared, [handle]);
    assert.strictEqual(intervals.size, 0);
  }

  shellAssertions();
  submitAssertions();
  console.log('live.test.js: all portal stream-cap + shell-menu + submit-busy assertions passed');
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
