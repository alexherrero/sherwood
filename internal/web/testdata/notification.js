// Runs the served sw.js and app.js against fakes and checks what tapping a
// notification does. push_test.go runs it: node notification.js sw.js app.js
'use strict';
const assert = require('node:assert');
const fs = require('node:fs');
const vm = require('node:vm');
const [swSource, appSource] = process.argv.slice(2).map((p) => fs.readFileSync(p, 'utf8'));
const origin = 'https://sherwood.test';

// page is an open window as the worker sees it. script, when set, is what its
// app.js does with a message.
function page(log, opts) {
  const w = {
    url: opts.url || origin + '/portfolio',
    focus: () => { log.push('focus'); return opts.focusFails ? Promise.reject(new Error('no')) : Promise.resolve(w); },
    navigate: (url) => { log.push('navigate ' + url); return opts.navigateFails ? Promise.reject(new TypeError('no')) : Promise.resolve(w); },
    postMessage: (data, ports) => { log.push('ask ' + data.open); if (opts.script) { opts.script({ data, ports }); } },
  };
  return w;
}

async function tap(path, windows, log) {
  const handlers = {};
  const self = {
    location: new URL(origin + '/sw.js'),
    addEventListener: (name, fn) => { handlers[name] = fn; },
    clients: {
      matchAll: () => Promise.resolve(windows),
      openWindow: (url) => { log.push('openWindow ' + url); return Promise.resolve(null); },
    },
  };
  vm.runInNewContext(swSource, { self, URL, Promise, MessageChannel, caches: {}, fetch: null, Response: null,
    setTimeout: (fn) => setTimeout(fn, 30) });
  let done;
  handlers.notificationclick({ notification: { close() {}, data: { path } }, waitUntil: (p) => { done = p; } });
  await done;
}

// appPage runs app.js and returns its message handler and what it did.
function appPage() {
  const did = [];
  const shown = {};
  let onMessage;
  const main = { replaceChildren: (n) => did.push('show ' + n.textContent) };
  vm.runInNewContext(appSource, {
    navigator: { serviceWorker: { addEventListener: (n, fn) => { onMessage = fn; }, startMessages() {}, register: () => Promise.resolve() } },
    window: {
      addEventListener: (n, fn) => { shown[n] = fn; },
      location: { assign: (p) => did.push('go ' + p), reload: () => did.push('reload') },
    },
    document: {
      addEventListener() {},
      querySelector: () => null,
      querySelectorAll: () => [],
      getElementById: (id) => (id === 'main' ? main : null),
      createElement: () => ({ setAttribute() {} }),
    },
  });
  return { did, shown, script: (m) => onMessage(m) };
}

(async function () {
  let log = [];
  const app = appPage();
  await tap('/approvals', [page(log, { script: app.script })], log);
  assert.deepStrictEqual(log, ['focus', 'ask /approvals'], 'an open page goes there itself');
  assert.deepStrictEqual(app.did, ['show Opening…', 'go /approvals']);
  app.shown.pageshow({ persisted: true });
  assert.strictEqual(app.did.pop(), 'reload', 'going back restores the page');

  log = [];
  await tap('/approvals', [page(log, {})], log);
  assert.deepStrictEqual(log, ['focus', 'ask /approvals', 'navigate ' + origin + '/approvals'], 'a silent page is navigated');

  log = [];
  await tap('/approvals', [page(log, { navigateFails: true })], log);
  assert.strictEqual(log.pop(), 'openWindow ' + origin + '/approvals', 'a failed navigate opens the view');

  log = [];
  await tap('/approvals', [page(log, { focusFails: true })], log);
  assert.deepStrictEqual(log, ['focus', 'openWindow ' + origin + '/approvals']);

  log = [];
  await tap('/approvals', [], log);
  assert.deepStrictEqual(log, ['openWindow ' + origin + '/approvals'], 'a closed app opens on the view');

  log = [];
  await tap('https://evil.test/', [], log);
  assert.deepStrictEqual(log, ['openWindow ' + origin + '/']);

  const wary = appPage();
  for (const open of ['//evil.test', 'https://evil.test/', '/approvals?x=1', undefined, 7]) {
    wary.script({ data: { open }, ports: [] });
  }
  wary.script({ data: null, ports: [] });
  assert.deepStrictEqual(wary.did, [], 'only the app\'s own views');
})().catch(function (e) { console.error(e); process.exit(1); });
