'use strict';
// Exercises app/js/platform/tizen.js against fakes of webapis.epaper / deviced / timer and tizen.alarm.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('fs');
const vm = require('vm');

function load(opts = {}) {
  const store = opts.store ?? {};
  const clock = { t: opts.t0 ?? Date.UTC(2026, 11, 11, 9, 0, 0) };
  const timers = [];
  const calls = [];
  let idle = '5MIN';
  let panelAhead = opts.panelAhead ?? 0;   // seconds the panel's own clock reads ahead
  const deny = (name) => { if ((opts.deny || []).includes(name)) { const e = new Error('no privilege'); e.name = 'SecurityError'; throw e; } };
  const epaper = {
    getVersion: () => '1.0',
    isScheduledPlayBootReason: () => opts.boot ?? 0,
    setScheduleWakeupTime: (t) => { deny('set'); calls.push(['set', t]); return calls.length; },
    getNetworkStandby: () => opts.standby ?? 'ON',
    setNetworkStandby: (v) => calls.push(['standby', v]),
    setScreenRefreshTime: (v) => calls.push(['refreshTime', v]),
    setAutoSleepTime: (v) => { calls.push(['autoSleep', v]); idle = v; },
    getAutoSleepTime: () => idle,
    goToSleep: () => { deny('sleep'); calls.push(['sleep']); }
  };
  const ctx = {
    console, JSON, Math, Promise, Number, String,
    fetch: opts.fetch,
    Date: class extends Date { constructor(...a) { a.length ? super(...a) : super(clock.t); } static now() { return clock.t; } },
    setTimeout: (fn, ms) => { timers.push({ fn, ms, cleared: false }); return timers.length; },
    clearTimeout: (id) => { if (timers[id - 1]) timers[id - 1].cleared = true; },
    document: { addEventListener() {}, hidden: false },
    navigator: { getBattery: async () => ({ level: 0.42, charging: opts.navCharging ?? false }) },
    localStorage: { getItem: (k) => store[k] ?? null, setItem: (k, v) => { store[k] = String(v); } },
    webapis: {
      epaper: opts.noEpaper ? undefined : epaper,
      network: { getMac: () => 'aa-bb-cc-dd-ee-ff', getIp: () => '192.168.3.40', getWiFiSignalStrengthLevel: () => 4 },
      productinfo: { getRealModel: () => 'LH32EMDIBGBXEN', getFirmware: () => 'S-RSEDWWC-1130.7' },
      deviced: opts.noDeviced ? undefined : { getBatteryCapacity: () => 75, getBatteryPowerSource: () => opts.source ?? 'NO_CHARGER' },
      timer: {
        setCurrentTime: (f) => { calls.push(['clock', f]); panelAhead = 0; },
        getCurrentTime: () => { if (opts.noTimerRead) throw new Error('not supported'); const d = new Date(clock.t + panelAhead * 1000); return { year: d.getFullYear(), month: d.getMonth() + 1, day: d.getDate(), hour: d.getHours(), minute: d.getMinutes(), second: d.getSeconds() }; },
        getNTP: () => 'ON'
      }
    },
    tizen: {
      application: { getCurrentApplication: () => ({ appInfo: { id: 'TessEM32dx.Tesserae' } }) },
      alarm: { removeAll: () => calls.push(['tzRemoveAll']), add: (a, id) => calls.push(['tzAlarm', a.date.getTime(), id]) },
      AlarmAbsolute: function (d) { this.date = d; }
    }
  };
  ctx.self = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(__dirname + '/../app/js/platform/tizen.js', 'utf8'), ctx);
  const statuses = [];
  const images = [];
  const ui = { status: (m) => statuses.push(m), showImage: async (...a) => { images.push(a); }, showPage: async () => {} };
  const p = ctx.TesseraePlatforms.tizen(ui, { _now: () => clock.t, _setTimeout: ctx.setTimeout, _clearTimeout: ctx.clearTimeout, clockDriftPct: opts.learn ? undefined : (opts.drift ?? 0), ...(opts.cfg || {}) });
  return { p, calls, timers, clock, statuses, store, images };
}
// The timers still pending, as the platform left them.
const live = (timers) => timers.filter((t) => !t.cleared);
const names = (calls) => calls.map((c) => c[0]);
const MIN = 60000;
// The wake-up is armed for a whole minute of the panel's clock: the first one at or after the aim.
function assertFirstMinuteFrom(at, aimMs, what) {
  assert.equal(at % MIN, 0, (what || 'the wake-up') + ' is not on a whole minute: ' + new Date(at).toISOString());
  assert.ok(at >= aimMs && at - aimMs < MIN, (what || 'the wake-up') + ' at ' + new Date(at).toISOString() + ' is not the first minute from ' + new Date(aimMs).toISOString());
}
// Until the app has measured its own, it counts on a check-in 30 s into the armed minute and
// wants it no sooner than 5 s after the moment Tesserae expects: so it aims 25 s before it.
const AIM_BEFORE_S = 30 - 5;

test('identity and telemetry use webapis.network / deviced', async () => {
  const { p } = load({ source: 'AC' });
  assert.equal((await p.identity()).mac, 'AA:BB:CC:DD:EE:FF');
  const t = await p.telemetry();
  assert.equal(t.battery_pct, 75); assert.equal(t.charging, true); assert.equal(t.ip, '192.168.3.40');
});

test('without webapis.deviced (firmware 1061.0) battery comes from navigator.getBattery', async () => {
  const { p } = load({ noDeviced: true, navCharging: true });
  const t = await p.telemetry();
  assert.equal(t.battery_pct, 42); assert.equal(t.charging, true);
  assert.equal(await p.onExternalPower(), true);
});

test('arms the wake-up at once, then sleeps only 150 s after page load', async () => {
  const { p, calls, timers, clock } = load();
  const t0 = clock.t;
  const r = await p.sleep({ sleepS: 900, reason: 'refresh', stayAwake: false }, () => {});
  assert.equal(r.mode, 'settling'); assert.equal(r.ms, 150000);
  // Armed before the settle wait: the panel's idle timer may switch it off meanwhile.
  // (The panel clock is set first: the wake-up is armed on it.)
  assert.deepEqual(names(calls), ['clock', 'set', 'tzRemoveAll', 'tzAlarm', 'refreshTime']);
  calls.shift();
  const set = calls[0][1];
  const at = new Date(set.year, set.month - 1, set.day, set.hour, set.minute, set.second).getTime();
  assert.equal(at, t0 + 900 * 1000);
  assert.equal(r.wakeAt, at);
  assert.equal(calls[2][1], at + 30000);   // Tizen launch alarm 30 s later
  assert.equal(JSON.stringify(calls[3]), JSON.stringify(['refreshTime', { hour: new Date(at).getHours(), minute: new Date(at).getMinutes() }]));
  clock.t += 150000;
  await timers[0].fn();
  assert.deepEqual(names(calls).slice(4), ['standby', 'autoSleep', 'sleep']);
  assert.deepEqual(calls[4], ['standby', 'OFF']);
  assert.deepEqual(calls[5], ['autoSleep', '5MIN']);
  assert.equal(names(calls).filter((n) => n === 'set').length, 1); // no second alarm after settling
});

test('start raises the idle timer and reports the wake-up armed before the last sleep', async () => {
  const first = load();
  first.clock.t += 200000;
  const r = await first.p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
  const { p, calls } = load({ store: first.store });   // the next boot: same localStorage
  await p.start(() => {});
  assert.deepEqual(calls[0], ['autoSleep', '10MIN']);
  assert.match(p.notes[0], /autoSleep="5MIN" .*lastArmed=(\S+) idleNow="10MIN"/);
  assert.equal(p.notes[0].match(/lastArmed=(\S+)/)[1], new Date(r.wakeAt).toISOString());
});

test('waits 60 s after a paint', async () => {
  const { p, clock } = load();
  clock.t += 200000;
  await p.showFrame(new Uint8Array(1), { render_id: 'r' });
  const r = await p.sleep({ sleepS: 900, reason: 'refresh', stayAwake: false }, () => {});
  assert.equal(r.mode, 'settling'); assert.equal(r.ms, 60000);
});

test('short intervals and stayAwake poll awake instead of sleeping', async () => {
  const { p, calls } = load();
  assert.equal((await p.sleep({ sleepS: 120, reason: 'refresh', stayAwake: false }, () => {})).mode, 'awake');
  assert.equal((await p.sleep({ sleepS: 30, reason: 'pairing', stayAwake: true }, () => {})).mode, 'awake');
  assert.deepEqual(names(calls), ['clock']);                                    // nothing armed; the clock is set once a run
});

test('on the charger an awake poll keeps one spare wake-up armed', async () => {
  const { p, calls } = load({ source: 'AC' });
  await p.sleep({ sleepS: 30, reason: 'pairing', stayAwake: true }, () => {});
  await p.sleep({ sleepS: 30, reason: 'pairing', stayAwake: true }, () => {});
  assert.equal(names(calls).filter((n) => n === 'set').length, 1);
});

test('does not re-arm the same wake-up minute twice (alarms cannot be cancelled)', async () => {
  const { p, calls, clock } = load();
  clock.t += 200000;
  await p.sleep({ sleepS: 900, reason: 'a', stayAwake: false }, () => {});
  await p.sleep({ sleepS: 900, reason: 'b', stayAwake: false }, () => {});
  assert.equal(names(calls).filter((n) => n === 'set').length, 1);
});

test('re-arms the same minute after a new start: an early alarm boot used it up (2026-12-14)', async () => {
  // 19:19 the app arms 06:47; at 06:20 the panel boots early on that alarm; Tesserae still
  // says 06:46, so the app must set 06:47 again, not skip it as "already set".
  const store = {};
  const first = load({ store });
  first.clock.t += 200000;
  await first.p.sleep({ sleepS: 900, reason: 'evening', stayAwake: false }, () => {});
  assert.equal(names(first.calls).filter((n) => n === 'set').length, 1);
  const second = load({ store });
  second.clock.t = first.clock.t;
  await second.p.start(() => {});
  await second.p.sleep({ sleepS: 900, reason: 'early boot', stayAwake: false }, () => {});
  assert.equal(names(second.calls).filter((n) => n === 'set').length, 1);
});

test('sets the panel clock once every run even when the app clock is right, and reports it next start', async () => {
  const { p, calls, clock, store } = load({ panelAhead: 1620 });
  clock.t += 200000;
  await p.sleep({ sleepS: 900, reason: 'a', stayAwake: true, serverTime: clock.t / 1000 }, () => {});
  await p.sleep({ sleepS: 900, reason: 'b', stayAwake: true, serverTime: clock.t / 1000 }, () => {});
  assert.equal(names(calls).filter((n) => n === 'clock').length, 1);
  const rec = JSON.parse(store['tesserae.em32dx.clockSet']);
  assert.equal(rec.panelOffBefore, 1620); assert.equal(rec.panelOffAfter, 0); assert.equal(rec.ok, true);
  const next = load({ store, boot: 1, panelAhead: 30 });
  next.clock.t = clock.t;
  await next.p.start(() => {});
  assert.match(next.p.notes[0], /panelAhead=30s ntp="ON" .*lastClockSet=\{.*"panelOffBefore":1620/);
});

test('an alarm boot reports how early it came', async () => {
  const first = load();
  first.clock.t += 200000;
  const r = await first.p.sleep({ sleepS: 3600, reason: 'r', stayAwake: false }, () => {});
  const next = load({ store: first.store, boot: 1 });
  next.clock.t = r.wakeAt - 27 * 60000;
  await next.p.start(() => {});
  assert.match(next.p.notes[0], /earlyBy=1620s/);
});

const setAt = (calls) => { const s = calls.find((c) => c[0] === 'set')[1]; return new Date(s.year, s.month - 1, s.day, s.hour, s.minute, s.second).getTime(); };

test('aims 1.1 % late until it has measured the drift', async () => {
  const { p, calls, clock } = load({ learn: true });
  clock.t += 200000;
  await p.sleep({ sleepS: 72000, reason: 'r', stayAwake: false }, () => {});
  assertFirstMinuteFrom(setAt(calls), clock.t + (72000 - AIM_BEFORE_S) * 1.011 * 1000);
});

test('learns the drift rate from how far the panel clock ran ahead since the last reset', async () => {
  const first = load({ learn: true });
  first.clock.t += 200000;
  await first.p.sleep({ sleepS: 900, reason: 'r', stayAwake: true, serverTime: first.clock.t / 1000 }, () => {});
  // 20 h later the panel clock reads 1.25 % ahead
  const next = load({ learn: true, store: first.store, panelAhead: 900 });
  next.clock.t = first.clock.t + 72000 * 1000;
  await next.p.start(() => {});
  assert.match(next.p.notes[0], /drift=\{"pct":1\.25,"last":1\.25,"overS":72000\} aimPct=1\.25/);
  await next.p.sleep({ sleepS: 36000, reason: 'r', stayAwake: false }, () => {});
  assertFirstMinuteFrom(setAt(next.calls), next.clock.t + (36000 - AIM_BEFORE_S) * 1.0125 * 1000);
});

test('stays awake while the launcher installs a newer version, at most twice per version', async () => {
  const fetch = async () => ({ ok: true, text: async () => '<widget><ver>0.1.8</ver><size>1</size></widget>' });
  const store = {};
  for (const round of [1, 2, 3]) {
    const { p, calls, timers, clock } = load({ store, fetch, cfg: { installUrl: 'http://x/install', fwVersion: '0.1.7' } });
    await p.start(() => {});
    await new Promise((r) => setImmediate(r));
    const r = await p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
    clock.t += r.ms;
    timers[timers.length - 1].fn();
    if (round < 3) {
      assert.ok(!names(calls).includes('sleep'), 'round ' + round + ' must not sleep');
      assert.ok(calls.some((c) => c[0] === 'autoSleep' && c[1] === '20MIN'));
      assert.equal(timers[timers.length - 1].ms, 600000 - r.ms);   // until 10 min after load, then a fresh cycle
    } else {
      assert.ok(names(calls).includes('sleep'), 'the third offer of the same version is not waited for');
    }
  }
});

test('does not wait when the install server has nothing newer', async () => {
  const fetch = async () => ({ ok: true, text: async () => '<widget><ver>0.1.7</ver></widget>' });
  const { p, calls, timers, clock } = load({ fetch, cfg: { installUrl: 'http://x/install', fwVersion: '0.1.7' } });
  await p.start(() => {});
  await new Promise((r) => setImmediate(r));
  const r = await p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
  clock.t += r.ms;
  timers[timers.length - 1].fn();
  assert.ok(names(calls).includes('sleep'));
});

test('a wake that never reached Tesserae sets the panel clock from the app\'s own before it arms the retry', async () => {
  // After 12 h asleep the panel clock is 320 s ahead. A retry in 5 minutes, armed by the app's
  // clock on a panel clock left as it was, would lie 20 s in that clock's past: a lost alarm.
  const { p, calls, clock, store } = load({ panelAhead: 320 });
  clock.t += 200000;
  const r = await p.sleep({ sleepS: 300, reason: 'retry after error', stayAwake: false }, () => {});
  assert.deepEqual(names(calls).slice(0, 2), ['clock', 'set']);
  const c = calls[0][1];
  assert.equal(new Date(c.year, c.month - 1, c.day, c.hour, c.minute, c.second).getTime(), Math.floor(clock.t / 1000) * 1000);
  const rec = JSON.parse(store['tesserae.em32dx.clockSet']);
  assert.equal(rec.panelOffBefore, 320); assert.equal(rec.panelOffAfter, 0); assert.equal(rec.appOff, 0);
  assert.ok(r.wakeAt - clock.t >= 240 * 1000);                                  // and so the wake-up is really 4 minutes off
  // a later check-in in the same run still counts: Tesserae's time wins when it differs
  await p.sleep({ sleepS: 900, reason: 'r', stayAwake: true, serverTime: clock.t / 1000 + 3600 }, () => {});
  assert.equal(names(calls).filter((n) => n === 'clock').length, 2);
});

test('sets the panel clock from server_time when it is off', async () => {
  const { p, calls, clock } = load();
  clock.t += 200000;
  await p.sleep({ sleepS: 900, reason: 'r', stayAwake: false, serverTime: clock.t / 1000 + 3600 }, () => {});
  assert.equal(calls[0][0], 'clock');
});

test('drift compensation aims the alarm later', async () => {
  const { p, calls, clock } = load({ drift: 0.76 });
  clock.t += 200000;
  await p.sleep({ sleepS: 36000, reason: 'r', stayAwake: false }, () => {});
  assertFirstMinuteFrom(setAt(calls), clock.t + (36000 - AIM_BEFORE_S) * 1.0076 * 1000);
});

test('without Partner privilege it stays awake on a JS timer and says why', async () => {
  const { p, statuses, clock } = load({ deny: ['set'] });
  clock.t += 200000;
  const r = await p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
  assert.equal(r.mode, 'awake-fallback');
  assert.ok(statuses.some((s) => /setScheduleWakeupTime failed: SecurityError/.test(s)));
});

test('arms second 0 of a minute, whatever second the run ends on, and the screen refresh on that same minute', async () => {
  for (let k = 0; k < 60; k += 7) {
    const { p, calls, clock } = load();
    clock.t += 200000 + k * 1000 + 377;
    const r = await p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
    const set = calls.find((c) => c[0] === 'set')[1];
    assert.equal(set.second, 0);
    assertFirstMinuteFrom(r.wakeAt, clock.t + (900 - AIM_BEFORE_S) * 1000);
    assert.equal(setAt(calls), r.wakeAt);
    const refresh = calls.find((c) => c[0] === 'refreshTime')[1];
    assert.equal(JSON.stringify(refresh), JSON.stringify({ hour: set.hour, minute: set.minute }));
  }
});

test('caps a wake-up at one week', async () => {
  const { p, calls, clock } = load();
  clock.t += 200000;
  await p.sleep({ sleepS: 30 * 86400, reason: 'r', stayAwake: false }, () => {});
  const at = setAt(calls);
  assert.ok(at - clock.t <= 604800 * 1000 && at - clock.t > 604800 * 1000 - MIN);
  assert.equal(at % MIN, 0);
});

// ---- 0.1.8 -------------------------------------------------------------------------------

test('a wake that starts while the panel settles takes over: the old settle timer cannot put it to sleep', async () => {
  const { p, calls, timers, clock } = load();
  await p.sleep({ sleepS: 900, reason: 'refresh', stayAwake: false }, () => {});   // settling until 150 s after load
  assert.equal(live(timers).length, 1);
  clock.t += 100000;
  p.hold();                                                                       // main.js, as the new wake begins
  assert.equal(live(timers).length, 0);
  clock.t += 45000;
  await p.showFrame(new Uint8Array(1), { render_id: 'r2' });                       // the new wake paints at 145 s
  const r = await p.sleep({ sleepS: 900, reason: 'refresh', stayAwake: false }, () => {});
  assert.equal(r.mode, 'settling'); assert.equal(r.ms, 60000);                    // a full 60 s after that paint
  assert.equal(names(calls).includes('sleep'), false);
});

test('a paint during the settle wait postpones the sleep to 60 s after it', async () => {
  const { p, calls, timers, clock } = load();
  await p.sleep({ sleepS: 900, reason: 'refresh', stayAwake: false }, () => {});
  clock.t += 145000;
  await p.showFrame(new Uint8Array(1), { render_id: 'late' });                     // painted while settling
  clock.t += 5000;
  await timers[0].fn();                                                           // the 150 s settle timer fires
  assert.equal(names(calls).includes('sleep'), false);                            // used to sleep here, 5 s after the paint
  assert.equal(timers.length, 2); assert.equal(timers[1].ms, 55000);
  clock.t += 55000;
  await timers[1].fn();
  assert.deepEqual(names(calls).slice(-3), ['standby', 'autoSleep', 'sleep']);
  assert.equal(names(calls).filter((n) => n === 'set').length, 1);                // still the one alarm
});

test('a kept frame shown as old passes its line on to the page', async () => {
  const { p, images } = load();
  await p.showFrame(new Uint8Array(1), { render_id: 'r' }, { stale: 'No contact' });
  assert.deepEqual(images[0][3], { stale: 'No contact' });
});

// One run that ends in a full sleep; returns what the next start needs.
async function sleptRun(opts = {}) {
  const first = load(opts);
  first.clock.t += 200000;
  const anchorAt = first.clock.t - 2000;
  const r = await first.p.sleep({ sleepS: opts.sleepS ?? 3600, reason: 'r', stayAwake: false, anchorAt }, () => {});
  assert.equal(r.mode, 'sleep');                                                  // long after load and paint: straight down
  return { first, r, anchorAt, target: anchorAt + (opts.sleepS ?? 3600) * 1000 };
}

test('the next check-in is aimed at the moment Tesserae expects: one sleep after it heard from the panel', async () => {
  const { r, target } = await sleptRun();
  // nothing measured yet: the first whole minute from which a check-in 30 s in is 5 s or more after the moment
  assertFirstMinuteFrom(r.wakeAt, target - AIM_BEFORE_S * 1000);
});

// The panel as it behaved on 1 and 2 January 2027: it comes up when its own clock reaches the
// armed minute (that clock has gained `ahead` s asleep), the app is running `upS` later and its
// check-in reaches Tesserae `checkinS` after the minute began.
async function alarmWake(prev, { ahead = 0, upS = 31, checkinS = 33, sleepS = 3600, opts = {} } = {}) {
  const armed = JSON.parse(prev.store['tesserae.em32dx.lastArmed']);
  const began = Math.floor(armed / MIN) * MIN - ahead * 1000;                     // on the true clock
  const next = load({ ...opts, store: prev.store, boot: 1, panelAhead: ahead });
  next.clock.t = began + upS * 1000;
  await next.p.start(() => {});
  const checkin = began + checkinS * 1000;
  next.clock.t = checkin + 2000;
  const r = await next.p.sleep({ sleepS, reason: 'r', stayAwake: false, anchorAt: checkin, serverTime: next.clock.t / 1000 }, () => {});
  return { next, r, began, checkin, target: checkin + sleepS * 1000 };
}
const lagKept = (store) => JSON.parse(store['tesserae.em32dx.minuteLag'] || 'null');

test('an alarm wake measures how far into the armed minute the check-in came, and the next wake-up allows for it', async () => {
  const { first, target } = await sleptRun();
  const a = await alarmWake(first, { upS: 31, checkinS: 33 });
  assert.deepEqual(lagKept(first.store), { s: 33, last: 33, n: 1 });
  const into = Math.round((a.checkin - target) / 1000);
  assert.ok(a.next.p.notes.includes('the armed minute began 0 s after its aim; check-in 33 s into it, ' + into + ' s after the moment Tesserae expected; lag now 33 s'), a.next.p.notes.join(' | '));
  // the next minute is chosen for a check-in 33 s in
  assertFirstMinuteFrom(a.r.wakeAt, a.target + (5 - 33) * 1000);
  // the wake after that checked in 29 s into its minute: the reading is averaged, not replaced
  const b = await alarmWake(a.next, { upS: 27, checkinS: 29 });
  assert.deepEqual(lagKept(first.store), { s: 31, last: 29, n: 2 });
  // late is the safe side, so the smaller of the average and the latest reading counts
  assertFirstMinuteFrom(b.r.wakeAt, b.target + (5 - 29) * 1000);
});

test('whatever second a run ends on, the next check-in comes 5 to 65 s after the moment Tesserae expects', async () => {
  // three wakes in a row for each of a spread of seconds: the first with nothing measured
  for (let k = 0; k < 60; k += 3) {
    let run = load({ drift: 0.74 });
    run.clock.t += 200000 + k * 1000 + 250;
    const anchorAt = run.clock.t - 2000;
    await run.p.sleep({ sleepS: 21600, reason: 'r', stayAwake: false, anchorAt, serverTime: run.clock.t / 1000 }, () => {});
    let target = anchorAt + 21600 * 1000;
    for (let n = 0; n < 3; n++) {
      const armed = JSON.parse(run.store['tesserae.em32dx.lastArmed']);
      const asleepS = (armed - run.clock.t) / 1000 / 1.0074;
      const w = await alarmWake(run, { ahead: Math.round(asleepS * 0.0074), upS: 30.5 + (k % 3), checkinS: 32 + (k % 3), sleepS: 21600 + k, opts: { drift: 0.74 } });
      const after = (w.checkin - target) / 1000;
      // the first wake counts on 30 s of boot where this panel took 32 to 34; after that it knows
      const late = n === 0 ? 4 : 0;
      assert.ok(after >= 5 - 1.5 && after < 65 + late + 1.5, 'second ' + k + ', wake ' + n + ': check-in ' + after.toFixed(1) + ' s after the moment');
      run = w.next; target = w.target;
    }
  }
});

test('the wakes of 1 and 2 January 2027: the check-in is timed from the armed minute, not from the armed second', async () => {
  // 6 AM on the 2nd, armed by 0.1.9 for 06:06:40.469 on a panel clock that had gained 320 s.
  // The app was up at 06:06:32 by that clock, 8 s before the armed second, and Tesserae
  // heard from it 1.3 s later. Counted from the armed second that is -7 s, which 0.1.9 threw
  // away; counted from 06:06:00 it is 33 s, the boot.
  const store = {
    'tesserae.em32dx.lastArmed': String(Date.UTC(2027, 0, 2, 11, 6, 40, 469)),
    'tesserae.em32dx.ringLag': JSON.stringify({ s: 16, last: 16, n: 1 }),          // what 0.1.9 had learned at 6 PM
    'tesserae.em32dx.asleep': 'true'
  };
  const run = load({ store, boot: 1, panelAhead: 320, drift: 0.738, t0: Date.UTC(2027, 0, 2, 11, 1, 12, 126) });
  await run.p.start(() => {});
  assert.match(run.p.notes[0], /earlyBy=328s .* lag=null woke=alarm$/);            // the old reading is not carried over
  const checkin = Date.UTC(2027, 0, 2, 11, 1, 13, 472);
  run.clock.t = checkin + 3000;
  const r = await run.p.sleep({ sleepS: 21595, reason: 'r', stayAwake: false, anchorAt: checkin, serverTime: run.clock.t / 1000 }, () => {});
  assert.deepEqual(lagKept(store), { s: 33, last: 33, n: 1 });
  assert.ok(run.p.notes.some((n) => /check-in 33 s into it; lag now 33 s$/.test(n)), run.p.notes.join(' | '));
  // and the noon wake-up: a whole minute on the panel's clock, for a check-in from 5 s after the moment
  const target = checkin + 21595 * 1000;
  assert.equal(r.wakeAt % MIN, 0);
  const begins = run.clock.t + (r.wakeAt - run.clock.t) / 1.00738;                // when that minute starts on the true clock
  const after = (begins + 33000 - target) / 1000;
  assert.ok(after >= 5 && after < 65, String(after));
});

test('an armed minute that began late because the drift was overestimated is not taken for a slow boot', async () => {
  // The night of 2027-01-01: 3 h 16 min asleep, aimed with 1.1 % drift where the panel clock
  // really gained 0.73 %, so the panel came up 43 s or so after the aim.
  const first = load({ learn: true });
  first.clock.t += 200000;
  const anchorAt = first.clock.t - 2000;
  const r = await first.p.sleep({ sleepS: 11776, reason: 'r', stayAwake: false, anchorAt, serverTime: first.clock.t / 1000 }, () => {});
  const due = JSON.parse(first.store['tesserae.em32dx.due']);
  assert.equal(due.target, anchorAt + 11776 * 1000);
  const ahead = Math.round(0.0073 * (r.wakeAt - first.clock.t) / 1000);            // what the panel clock gained asleep
  const w = await alarmWake(first, { ahead, upS: 31, checkinS: 33, sleepS: 43200, opts: { learn: true } });
  assert.deepEqual(lagKept(first.store), { s: 33, last: 33, n: 1 });               // not 33 + 43
  assert.ok(w.next.p.notes.some((n) => /the armed minute began 4\d s after its aim; check-in 33 s into it, \d+ s after the moment Tesserae expected; lag now 33 s/.test(n)), w.next.p.notes.join(' | '));
  // the next wake-up is stretched by the drift just learned (0.73 %)
  const drift = JSON.parse(first.store['tesserae.em32dx.drift']).pct;
  assert.ok(Math.abs(drift - 0.73) < 0.02, String(drift));
  assertFirstMinuteFrom(w.r.wakeAt, w.next.clock.t + ((w.target - w.next.clock.t) / 1000 + 5 - 33) * (1 + drift / 100) * 1000);
});

test('without a reading of the panel clock there is no measurement', async () => {
  const { first } = await sleptRun();
  const armed = JSON.parse(first.store['tesserae.em32dx.lastArmed']);
  const next = load({ store: first.store, boot: 1, noTimerRead: true });
  next.clock.t = armed + 31000;
  await next.p.start(() => {});
  await next.p.sleep({ sleepS: 3600, reason: 'r', stayAwake: false, anchorAt: next.clock.t }, () => {});
  assert.equal(lagKept(first.store), null);
});

test('only the first check-in of an alarm wake is a measurement', async () => {
  // a press of the power button hours before the alarm
  let { first, target } = await sleptRun();
  let next = load({ store: first.store, boot: 0 });
  next.clock.t = target - 2 * 3600 * 1000;
  await next.p.start(() => {});
  await next.p.sleep({ sleepS: 3600, reason: 'r', stayAwake: false, anchorAt: next.clock.t }, () => {});
  assert.equal(lagKept(first.store), null);
  // an alarm wake that found Tesserae down and got through ten minutes later
  ({ first, target } = await sleptRun());
  let w = await alarmWake(first, { checkinS: 633 });
  assert.equal(lagKept(first.store), null);
  assert.ok(w.next.p.notes.some((n) => /check-in 633 s into it.*not this wake's alarm/.test(n)), w.next.p.notes.join(' | '));
  // an older alarm going off hours before the one last armed (alarms cannot be cancelled)
  ({ first, target } = await sleptRun());
  next = load({ store: first.store, boot: 1 });
  next.clock.t = target - 3000 * 1000;
  await next.p.start(() => {});
  await next.p.sleep({ sleepS: 3600, reason: 'r', stayAwake: false, anchorAt: next.clock.t + 20000 }, () => {});
  assert.equal(lagKept(first.store), null);
  // an alarm wake whose first try failed (a plan with no check-in), then a retry that worked
  ({ first, target } = await sleptRun());
  next = load({ store: first.store, boot: 1 });
  next.clock.t = JSON.parse(first.store['tesserae.em32dx.lastArmed']) + 31000;
  await next.p.start(() => {});
  await next.p.sleep({ sleepS: 60, reason: 'retry after error', stayAwake: false }, () => {});
  next.clock.t += 60000;
  await next.p.sleep({ sleepS: 3600, reason: 'r', stayAwake: false, anchorAt: next.clock.t }, () => {});
  assert.equal(lagKept(first.store), null);
});

test('a wake-up that would come too soon is held to 4 minutes ahead', async () => {
  const { p, calls, clock } = load({ cfg: { wakeLagS: 200 } });
  clock.t += 200000;
  await p.sleep({ sleepS: 300, reason: 'r', stayAwake: false, anchorAt: clock.t - 60000 }, () => {});
  assertFirstMinuteFrom(setAt(calls), clock.t + 240 * 1000);
});

test('a press of the power button on a sleeping panel is passed on as a Tesserae button', async () => {
  const { first } = await sleptRun();
  assert.equal(first.store['tesserae.em32dx.asleep'], 'true');
  const next = load({ store: first.store, boot: 0 });                             // not the alarm
  const trigger = await next.p.start(() => {});
  assert.equal(trigger.reason, 'launch'); assert.equal(trigger.button, 'power'); assert.equal(trigger.fresh, true);
  assert.match(next.p.notes[0], /woke=power button/);
  // the app started again without a sleep in between (an update, a sideload): no press
  const again = load({ store: first.store, boot: 0 });
  const t2 = await again.p.start(() => {});
  assert.equal(t2.button, undefined); assert.match(again.p.notes[0], /woke=launch/);
});

test('the alarm\'s own wake is not a press, and the button can be renamed or switched off', async () => {
  let { first } = await sleptRun();
  let next = load({ store: first.store, boot: 1 });
  let trigger = await next.p.start(() => {});
  assert.equal(trigger.reason, 'scheduled-boot'); assert.equal(trigger.button, undefined);
  assert.match(next.p.notes[0], /woke=alarm/);
  ({ first } = await sleptRun());
  next = load({ store: first.store, boot: 0, cfg: { powerButton: 'refresh' } });
  assert.equal((await next.p.start(() => {})).button, 'refresh');
  ({ first } = await sleptRun());
  next = load({ store: first.store, boot: 0, cfg: { powerButton: '' } });
  assert.equal((await next.p.start(() => {})).button, undefined);
});

test('a panel that refused to sleep, or stayed up, is not remembered as asleep', async () => {
  const refused = load({ deny: ['sleep'] });
  refused.clock.t += 200000;
  await refused.p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
  assert.equal(refused.store['tesserae.em32dx.asleep'], 'false');
  const up = load();
  up.clock.t += 200000;
  await up.p.sleep({ sleepS: 900, reason: 'r', stayAwake: false }, () => {});
  assert.equal(up.store['tesserae.em32dx.asleep'], 'true');
  live(up.timers).pop().fn();                                                     // the still-up safety net
  assert.equal(up.store['tesserae.em32dx.asleep'], 'false');
});

test('a run that stays awake says so once in the device log, with what it was told and on what power', async () => {
  const { p, clock } = load({ source: 'AC' });
  clock.t += 200000;
  await p.sleep({ sleepS: 60, reason: 'refresh (304)', stayAwake: false, anchorAt: clock.t }, () => {});
  await p.sleep({ sleepS: 60, reason: 'refresh (304)', stayAwake: false, anchorAt: clock.t }, () => {});
  const said = p.notes.filter((n) => /^staying awake/.test(n));
  assert.equal(said.join(' | '), 'staying awake: next check-in in 60 s (refresh (304), under 300 s is not worth a cold boot), on external power with a spare wake-up armed');
  const onBattery = load();
  onBattery.clock.t += 200000;
  await onBattery.p.sleep({ sleepS: 30, reason: 'pairing', stayAwake: true }, () => {});
  assert.equal(onBattery.p.notes.filter((n) => /^staying awake/.test(n)).join(' | '), 'staying awake: next check-in in 30 s (pairing, always on), on battery with no wake-up armed');
});

test('on battery, short waits from the server are polled awake for a few minutes only, then the panel sleeps an hour with a wake-up armed', async () => {
  const { p, calls, clock, timers } = load();                                   // NO_CHARGER
  clock.t += 25000;
  let r = await p.sleep({ sleepS: 60, reason: 'refresh (304)', stayAwake: false, anchorAt: clock.t }, () => {});
  assert.equal(r.mode, 'awake');                                                // told to come back in a minute: fine
  assert.equal(names(calls).includes('set'), false);
  clock.t += 240000;
  r = await p.sleep({ sleepS: 60, reason: 'refresh (304)', stayAwake: false, anchorAt: clock.t }, () => {});
  assert.equal(r.mode, 'awake');                                                // 265 s up: still inside the budget
  clock.t += 60000;
  r = await p.sleep({ sleepS: 60, reason: 'refresh (304)', stayAwake: false, anchorAt: clock.t }, () => {});
  assertFirstMinuteFrom(r.wakeAt, clock.t + (3600 - AIM_BEFORE_S) * 1000);      // 325 s up: no more polling
  assert.ok(p.notes.some((n) => /Tesserae asked for the next check-in in 60 s.*On battery, after 325 s up, the panel sleeps 60 min instead\. Set a longer sleep interval/.test(n)));
  // The wake-up is armed, but the panel stays up 5 s more: that line was only just written,
  // and it is the one that tells the owner what to change. main.js sends it in that time.
  assert.equal(r.mode, 'settling'); assert.equal(r.ms, 5000);
  assert.equal(names(calls).includes('sleep'), false);
  assert.equal(names(calls).filter((n) => n === 'set').length, 1);
  clock.t += 5000;
  await live(timers).pop().fn();
  assert.deepEqual(names(calls).slice(-3), ['standby', 'autoSleep', 'sleep']);
  assert.equal(names(calls).filter((n) => n === 'set').length, 1);              // and no second alarm
});

test('with nothing new to say, a panel that has settled goes down at once', async () => {
  const { p, calls, clock } = load();
  clock.t += 200000;                                                            // past the 150 s after page load
  const r = await p.sleep({ sleepS: 900, reason: 'refresh (304)', stayAwake: false, anchorAt: clock.t }, () => {});
  assert.equal(r.mode, 'sleep');
  assert.deepEqual(names(calls).slice(-3), ['standby', 'autoSleep', 'sleep']);
});

test('that limit leaves the charger, retries, pairing and always-on alone', async () => {
  // on external power a boot costs nothing: poll as before, with the spare wake-up
  let t = load({ source: 'AC' });
  t.clock.t += 400000;
  assert.equal((await t.p.sleep({ sleepS: 60, reason: 'refresh (304)', stayAwake: false, anchorAt: t.clock.t }, () => {})).mode, 'awake');
  // a retry after a failed wake (no check-in behind it) keeps its short wait
  t = load();
  t.clock.t += 400000;
  assert.equal((await t.p.sleep({ sleepS: 120, reason: 'retry after error', stayAwake: false }, () => {})).mode, 'awake');
  // pairing and always-on ask to stay awake by name
  t = load();
  t.clock.t += 400000;
  assert.equal((await t.p.sleep({ sleepS: 30, reason: 'pairing', stayAwake: true, anchorAt: t.clock.t }, () => {})).mode, 'awake');
  // and batteryMinSleepS / batteryAwakeS set the numbers
  t = load({ cfg: { batteryMinSleepS: 900, batteryAwakeS: 0 } });
  t.clock.t += 200000;
  const r = await t.p.sleep({ sleepS: 60, reason: 'refresh (200)', stayAwake: false, anchorAt: t.clock.t }, () => {});
  assertFirstMinuteFrom(r.wakeAt, t.clock.t + (900 - AIM_BEFORE_S) * 1000);
});
