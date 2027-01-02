'use strict';
// Runs app/js/main.js (the wake -> cycle -> sleep loop) against stand-ins for everything it
// wires together, to see which lines it sends to Tesserae's device log and when.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('fs');
const vm = require('vm');

function boot(opts = {}) {
  const logs = [];
  const slept = [];
  const element = () => ({ classList: { add() {}, remove() {}, contains: () => false }, focus() {}, value: '', textContent: '' });
  const platform = {
    name: 'fake',
    notes: opts.startNotes ?? ['start: woke=alarm'],
    start: () => Promise.resolve({ reason: 'alarm' }),
    sleep(plan) {
      slept.push(plan);
      // as tizen.js does: what the check-in showed is only worked out here
      (opts.sleepNotes ?? []).forEach((n) => this.notes.push(n));
      return Promise.resolve({ mode: 'settling' });
    }
  };
  function Cycle() {
    this.client = { log: (session, level, msg) => { logs.push({ session, level, msg, sleptBefore: slept.length }); return Promise.resolve(); } };
    this.state = () => ({ serverUrl: 'http://tesserae.test', deviceId: 'dev1', token: opts.token ?? 'tok' });
    this.save = () => {};
    this.runWake = () => Promise.resolve({ sleepS: 900, reason: 'refresh (200)', stayAwake: false, anchorAt: 1 });
  }
  Cycle.DEFAULTS = { rotation: 0 };
  const ctx = {
    console, URLSearchParams, setTimeout, clearTimeout,
    location: { search: '' },
    fetch: async () => ({ ok: true, json: async () => ({ fwVersion: '9.9.9', keepFrame: false }) }),
    document: { getElementById: element, addEventListener() {} },
    localStorage: {},
    innerWidth: 2560, innerHeight: 1440,
    TesseraeUI: function () { this.status = () => {}; },
    TesseraePlatforms: { sim: () => platform },
    TesseraeStore: function () { this.clear = () => {}; },
    TesseraeClient: { Client: function () {} },
    TesseraeCycle: Cycle
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(__dirname + '/../app/js/main.js', 'utf8'), ctx);
  return { logs, slept, platform };
}
const settled = async () => { for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r)); };

test('what the platform notes while it plans the sleep is sent in the same run (2027-01-01: the lag line never arrived)', async () => {
  const lag = 'the alarm rang 0 s after its aim; check-in 16 s after it rang, 46 s after the moment Tesserae expected; lag now 16 s';
  const { logs, slept } = boot({ sleepNotes: [lag] });
  await settled();
  assert.equal(slept.length, 1);
  assert.deepEqual(logs.map((l) => l.msg), ['[fake] start: woke=alarm', '[fake] ' + lag]);
  assert.equal(logs[0].sleptBefore, 0);       // the start line still goes out before the sleep is planned
  assert.equal(logs[1].sleptBefore, 1);
  assert.equal(logs[1].level, 'warn');
  assert.equal(JSON.stringify(logs[1].session), JSON.stringify({ base: 'http://tesserae.test', deviceId: 'dev1', token: 'tok' }));
});

test('each line is sent once, and a run with nothing new sends nothing more', async () => {
  const { logs } = boot();
  await settled();
  assert.deepEqual(logs.map((l) => l.msg), ['[fake] start: woke=alarm']);
  const quiet = boot({ startNotes: [] });
  await settled();
  assert.equal(quiet.logs.length, 0);
  assert.equal(quiet.slept.length, 1);
});

test('an unpaired panel sends nothing (there is no token to send it with)', async () => {
  const { logs, slept } = boot({ token: '', sleepNotes: ['something'] });
  await settled();
  assert.equal(logs.length, 0);
  assert.equal(slept.length, 1);
});
