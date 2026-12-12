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
    window: { location: { pathname: '/p/' + TOKEN } },
    document: {
      activeElement: null,
      querySelectorAll(sel) {
        assert.strictEqual(sel, '[data-order-id]');
        return rows;
      },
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

  console.log('live.test.js: all portal stream-cap assertions passed');
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
