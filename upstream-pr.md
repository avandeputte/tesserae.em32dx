<!-- claude-projects-attribution: {"github_login":"avandeputte"} -->
_Requested by **Alex** · [project thread](https://claude.ai/code/project/chan_0174xtMhaPryTWhTCy9FpdNF?thread=cmsg_0174xtMhaPryTWhTCy9FpdNFXzmr1gtnP4LoQz3kUKh4kH)_

Thank you for this project: it put a Tesserae dashboard on my EM32DX in an evening. This pull request comes out of a review of 0.1.7 after that install. Each problem in the table was reproduced by running the app's own code (`cycle.js`, `tesserae-client.js`, `platform/tizen.js`) in Node against fakes, and the second half comes from reading how Tesserae (0.586) treats what a device sends. It is three commits on top of `6f0fd6c`: the main change, and two fixes that its first night on a real panel called for (see the end). I am glad to split it up or drop parts if you prefer.

## When Tesserae cannot be reached

| | 0.1.7 | this branch |
|---|---|---|
| Paired panel on battery, Tesserae down for 24 h | 46 cold boots | 10 |
| Unregistered panel on battery for 24 h | 184 cold boots | 10 |
| One 403 page from a reverse proxy | pairing dropped | an ordinary failed wake |
| Heartbeat fails after the frame was downloaded | nothing painted | frame painted, wake retried |
| Headers arrive, the body never does | no sleep planned, no alarm armed | times out, sleep planned |
| A second wake while the panel settles | could sleep 30 s after the new paint | sleeps 60 s after it |
| On battery, Tesserae's sleep interval under 5 min | polls awake until the idle timer switches the panel off, with no alarm armed | after 5 min awake, arms an alarm and sleeps an hour |

- **Retry waits keep growing**: 1 and 2 min awake, then 5, 15, 30 min, 1, 3 and 6 h, and 6 h from then on (`backoffS`). On external power they stop at 30 min (`backoffMainsMaxS`). `Retry-After` is honoured.
- **The last frame is kept on the panel** (`app/js/framecache.js`, IndexedDB). From the second failed wake in a row, a blank glass shows it with a line along the bottom edge: "No contact with Tesserae since 1 Jan 14:05. This is the last dashboard." Without a kept frame the error page appears at the fourth failure, as before. If IndexedDB does not work, the app says so once in Tesserae's device log and carries on as 0.1.7 did (`"keepFrame": false` turns it off).
- **The pairing is only dropped when Tesserae itself rejects the token** (a JSON error body) on three wakes in a row (`authRejectsToUnpair`). A proxy's 401/403 page never counts.
- **An unregistered panel on battery** spaces its tries like the retries (`pairSleepS` may now be a list; a number still works). A press of the power button starts the 10 minutes of awake polling again, and the pairing page says so.
- **A wake has a time limit** (`wakeBudgetS`, 6 min), every request's limit covers its body, and a failing `platform.sleep` is retried, so a wake always ends with a sleep planned.
- **A wake that starts while the panel settles** cancels the pending timer, and the sleep re-checks the settle time after a later paint.
- **On battery the panel no longer goes down unarmed.** A wait under 5 minutes is polled awake, and the spare wake-up is only armed on external power, so with a short sleep interval set in Tesserae the idle timer switched the panel off about 10 minutes after the start with nothing armed. Now, once a run on battery has been up `batteryAwakeS` (300 s) and Tesserae's own schedule still asks for a short wait, the panel arms a wake-up and sleeps `batteryMinSleepS` (an hour), and says so in the device log. External power, retries, pairing and always-on are unchanged.

## Working with Tesserae

- The heartbeat carries `wake_reason` (`timer`, `button`, `launch`: the battery chart labels wakes with it), `power_plugged` (the name the battery tile reads; `charging` stays for `tools/batterylog.py`) and `panel_firmware` (Samsung's firmware, which shows as a row on the device card).
- **Keeping the appointment.** Tesserae predicts the next check-in as the last one plus the `next_poll_s` it issued, replaces a `sleep_until` a device reports unless the two agree within 30 s, and trusts a device for smart sync after three check-ins within a minute of its prediction. 0.1.7 sets the alarm one sleep plus 30 s after the paint, so with the boot on top it arrives well after that moment every time. This branch aims at the moment itself: it measures at every alarm wake how long its check-in trails the alarm, and rings the alarm that much earlier, to check in about 30 s after the moment (`checkinAfterS`, `wakeLagS`). The lag counts from when the alarm really rang (the armed time less what the panel clock had gained at start), so an error in the drift estimate is not taken for boot time. Late is the safe side, so of the average and the latest reading the smaller is used. The drift compensation is unchanged. The device log gets one line per alarm wake with the numbers.
- **Power button.** A start the alarm did not cause, after a sleep the app asked for, is taken as a press and sent on the frame request as button `power` with a counter (`powerButton`; `"refresh"` renders afresh, `""` sends none). Tesserae's default for `power` is the next page of a lineup, and it acts on it although the catalog entry says `buttons: false`.
- **Unchanged frame after a cold boot.** The ETag is sent whenever the frame it names is kept, and a 304 is repainted from the copy with no download.

## Also

- `app/config.json` no longer carries `installUrl`, following your own note that the launcher installs while the panel sleeps. The key still works.
- The version is set to 0.1.9 (0.1.8 was the first commit, 0.1.9 the fixes) so that each build could be installed over the last. Say if you would rather number it yourself and I will take that out.
- README configuration reference and `docs/TECH-DETAILS.md` (§6 and §7) describe all of the above.

## How it was checked

- `npm test`: 75 of 75 pass (31 before; new are `test/resilience.test.js`, `test/framecache.test.js` and additions to the cycle and Tizen platform tests, one of which replays the numbers of the alarm wake below).
- The simulations behind the table, on `main` and on this branch.
- The real app in headless Chromium (simulator platform, real IndexedDB) against `tools/dev-server.js`: the frame is kept on first start; a reload sends `If-None-Match`, gets a 304 and repaints with no download; with the server stopped the kept frame appears with the line at the second failure, upright in portrait; when the server returns the line goes.

## On a real panel so far

One EM32DX on firmware S-RSEDWWC-1130.7, updated from 0.1.7 through the Custom app URL with the pairing kept. The first commit (0.1.8) has run there for one night:

- **Starts.** One after an sdb install (`woke=launch`) and one after a press of the power button on the sleeping panel (`woke=power button`; the press reached Tesserae as a button). Each checked in and was asleep again about three minutes later.
- **Alarm wake.** After 3 h 16 min asleep the panel woke by its alarm (`woke=alarm`) and checked in 95 s after the moment Tesserae expected, about where 0.1.7 would have landed, since nothing had been measured yet. The start line gave `panelAhead=86s earlyBy=64s` and a learned drift of 0.73 % (on USB power for that sleep; the alarm had been aimed with 1.1 %).
- **Kept frame.** That wake fell in the device's quiet hours, so Tesserae had nothing new. Tesserae's device page shows no frame fetched after the one before that sleep, and the glass still shows that frame after the cold boot, which is what a 304 repainted from the copy looks like. No frame cache failure in the device log on any start.
- **Two faults, both fixed in the later commits.** The lag was recorded as 65 s where the boot took 22 s, because it was counted from the alarm's aim and the alarm had rung 43 s late (the drift error above). And with the sleep interval in Tesserae set to 1 minute, on battery, the panel polled every minute until the idle timer switched it off with no alarm armed, which 0.1.7 does as well.

Not seen on the panel yet, which is why this is a draft:

- the two fixes themselves (the 0.1.9 build is not on the panel yet), and with them where the check-in lands once a lag has been measured;
- an outage.

I will add those results here as the panel produces them.

One observation for your notes, seen once: after an sdb install of 0.1.8 over a launcher-installed 0.1.7, the next cold boot ran 0.1.7 again. The newer build only stayed once the Custom app URL offered it.

🤖 Generated with [Claude Code](https://claude.com/claude-code)

https://claude.ai/code/session_016X1brmU2YH54FGwVMdJMwn
