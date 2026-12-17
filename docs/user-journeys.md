# User journeys: what user testing found

This is a record of one user-testing run, not a guide. It says what testers could and could not do, what we fixed, and what is still open.

**Landing status:** This stacked PR series lands the fixes originally developed on local branches off `main` at `8553cf74` (`tau/fix-desktop-action-feedback`, `-collector-messages`, `-cpbackup-cli`, `-crashloop-status`, `-docs`, `-docs-app-agree`, `-inspection-minors`, `-phone-topbar`, `-preflight-verdict`, `-proxy-test-result`, `-reminder-translations`, `-selection-and-grades`, and `-status-summary`, combined and re-walked on `tau/rewalk-merged` at `d13b386a`). Part 1 (`#595`) lands the docs, collector-message (unsupported-reader and Earn.fm), and translation updates; Part 2 (`#593`) lands the Go backend/runtime fixes; Part 3 (`#594`) lands the frontend, script, and changelog updates. `tau/fix-desktop-orphan-entry` had no commits, and items listed under "Needs a decision from the owner" remain open.

## What was tested, and how

- **When:** walks on 2026-12-15 and 2026-12-16 (UTC). Fix reviews ran into 2026-12-16.
- **What:** the desktop app at `main` `8553cf74`, and its public README, docs and v2.3.0 release page.
- **Who walked:** blinded agent walkers. Each one had a persona, a goal and a done condition per journey, and a budget of 20 or 40 actions per journey. They saw only the product and its public docs, never the source.
- **Where:** a throwaway Linux container on a test machine. Docker ran inside it (Docker-in-Docker). The app's window was served to headless Chromium, at desktop width and at phone width. There were no real provider accounts and no OS keyring.
- **Scoring:** a separate scorer graded each walk from its transcript and screenshots. It capped a journey when the walker broke a method rule. An independent verifier reproduced each finding on a clean install. After the fixes, independent reviewers checked every fix branch. The re-walks used the original briefs byte for byte. An independent judge compared each re-walk with its original and gave each fix PROVEN, NOT PROVEN or NOT EXERCISED.

**How to read the outcomes.** "Done with help" mostly means the walker broke a rule, for example it clicked something that was not in its last screenshot. It does not mean the product blocked it. The findings below say where the product itself got in the way.

### Builds

| Label | What it contains |
|---|---|
| main | `8553cf74` |
| re-walk build | main + the 12 code fix branches, at `01ffc1ee`. It includes `2809f93b` and `543922c3`. |
| final merge | `tau/rewalk-merged` `d13b386a` = re-walk build + `b8636a8a`, `caa83502`, `540b5f72`, `24e27430`, `daf368e3`, `807225dc`, `206c28b4`, `c8b31b75`, `32548a9c`, the merge fix `498b28b9` and the test-only `fe1f800c` |
| docs re-walk | `tau/fix-desktop-docs` at `95638181`. The eight later docs commits were not walked. |

## Surfaces and personas

- **W1, new user A:** knows only the README, has no accounts and no wallet, gives it one evening. Desktop width, budget 20.
- **W2, new user B:** the same persona, walked by another walker. Desktop width, budget 20.
- **W3, new user on a small touch screen:** the same persona, tapping only. Phone width (390 px in the original walk, 412 px in the re-walk), budget 20.
- **W4, advanced user:** reads every doc and tries every promise. Uses a public test image, test proxy lines and a made-up friend's server. Desktop width, budget 40.
- **W5, advanced reader, docs only:** owns a Windows 11 Home laptop and an Intel Mac, and moves from money4band with a Mysterium backup file. Budget 40.

## Journeys

D = done. M = done with a minor issue. H = done with help. F = failed. Actions are the walker's own count unless the scorer re-counted. Time is from the start of the journey to the first useful result, with the time to the done condition in brackets. All W1 to W4 originals ran on 2026-12-15 on main, and their re-walks on 2026-12-16 on the re-walk build. Both W5 walks ran on 2026-12-15.

| Journey | Persona | Original | Re-walk | Actions (orig / re) | First useful result (orig / re) |
|---|---|---|---|---|---|
| J1 Install and first run | W1 | D | D | not counted / 10 | 21 s / 22 s |
| J2 Start one earner | W1 | H | M | not counted / 10 | 95 s (128 s) / 75 s (130 s) |
| J3 Money and earners in plain words | W1 | H | M | not counted / 7 | 16 s (39 s) / ~0 s |
| J4 Wrong login and clean-up | W1 | H, budget hit | H, budget hit | 20 / 20 | 153 s / 64 s (172 s) |
| J1 Install and first run | W2 | H | H | not counted / 8 | 41 s / 26 s |
| J2 Start one earner | W2 | H | M | not counted / 3 | 100 s (124 s) / 9 s (13 s) |
| J3 Money and earners in plain words | W2 | H | H | not counted / 3 | ~1 s / ~0 s |
| J4 Wrong login and clean-up | W2 | H, budget hit | D | ~20 / 18 | 41 s (49 s) / 23 s |
| J1 First run | W3 | M | M | ~7 / ~7 | 24 s / 27 s (36 s) |
| J2 Start one earner | W3 | F | H | ~7 / ~6 | not reached / 32 s (54 s) |
| J3 Money and earners | W3 | M | D | ~5 / ~7 | 3 s / 5 s |
| J1 Settings and CSV export | W4 | F | F | under 40 | 41 s / 43 s |
| J2 Run your own image | W4 | H | H | under 40 | 44 s (56 s) / 38 s |
| J3 Keep earners off the home network | W4 | H | H | under 40 | 42 s / 6 s |
| J4 Extra copies through proxies | W4 | H | H | under 40 | 44 s (154 s) / 29 s (101 s) |
| J5 Join a server with bad details | W4 | H | H | under 40 | 71 s / 70 s |
| J6 A mistake, a removal and the way back | W4 | F | H | under 40 | 24 s (118 s) / 52 s |
| J1 The right download | W5 | H | H | ~27 / 33 | 14 s / ~4 s (13 s) |
| J2 Secure VM on Windows 11 Home | W5 | H | M | ~12 / 12 | ~0 s / ~1 s |
| J3 Restore a backup on a new computer | W5 | H | M | ~11 / 10 | 8 s / ~6 s |
| J4 Moving from money4band | W5 | H | M | ~6 / 8 | 10 s / ~5 s |

Read the changes with care. W4 J1 failed both times for the same reasons: there is no retention setting in the app, and CSV export opens a native save dialog that this test could not see. W3 J2 failed in the original walk because the browser tool could not tap at phone width. Our verifier showed a real tap works there. The faster re-walk times partly come from walkers who reused earlier answers. Times include agent think time.

## Findings

Severity is the verifier's. IDs are from the run: letters and DI-* are app findings, phone CF* come from W3, S-* from code sweeps, and C* from the W5 docs walk.

### Fixed

"Tests only" marks the fixes made after the re-walks. The walk budget was spent, so their proof is the tests named here, each red on the old code and green on the fix. An independent reviewer on another model approved each of them, and the final merge, on 2026-12-16.

| Id | Sev | What the user saw | Root cause | Fix (branch, SHAs) | Test proof | Re-walk |
|---|---|---|---|---|---|---|
| A, B | blocker, major | A wrong login showed "Deployed." and "running · 100". The earner tried to sign in about 10 times a minute and hit the provider's rate limit, while the tooltip said "0 restarts". | Health came from a count the app kept, not from what the runtime said. | crashloop-status `3f849127`, `1885baf2`, `d671a8c4`, `6d2da662`, `dff53540`, `f4504ffc` | `internal/health/crash_loop_test.go`, `crash_loop_dom_check.mjs` | NOT PROVEN. The dashboard now warns that the provider turns away its sign-ins. The card still says "Deployed." and the retries go on. |
| Restart tag | minor, made by `1885baf2` | The restart label ran across both service names. | A long label in a 92 px column that does not wrap. | `24e27430` | `crash_loop_dom_check.mjs` | Tests only |
| D, S-11 | major | ProxyBase Markets deployed with no warning, then "Collector for proxybase-xyz is not ported yet". Collect was offered for 42 services that have no reader. | The screen did not know which services have a balance reader, and showed raw errors. | collector-messages `1d8ecc9c`, `148524d4`, `d1d8f61f`, `ade77028`, `ff0e9926` | `collect_no_reader_test.go`, `balance_reader_check.mjs` | PROVEN |
| E | major | Earn.fm Collect said "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be configured". | A developer setting error went to the screen as is. | `1d8ecc9c`, `d1d8f61f` | `reader_messages_test.go` | PROVEN for the message. The login is still not tried. |
| Join | — | Found in review: after a join the setup card kept stale actions, and old reads overwrote new state. | Reads sent before a join landed after it. | `f2b547e3`, `092a03f7`, `1782299a`, `38f2b066`, `2809f93b`, `543922c3`, test `fe1f800c` | `joined_dom_check.mjs` | NOT EXERCISED. In the re-walk build, but no walk joined a server. |
| H | major | "Before you deploy: looks fine" sat next to "Risk: Real", a D grade and a datacentre line. | Local checks said "fine" whatever the provider evidence said. | preflight-verdict `67663889`, `59467f6b` | `preflight_render_check.mjs` | PROVEN |
| I | minor | The typo `busyboxx:1.36` saved as "looks fine", then failed with a raw pull error. | The image name is never checked. | `67663889`, `59467f6b` | `preflight_render_check.mjs` | NOT PROVEN. The card no longer says "fine", but the name is still not checked. |
| J, K | major | A custom service said both "no host folders" and "keeps data in a host directory". A compose export was offered that the docs say does not exist. | Wrong sentence for a named volume. Export controls not filtered. | docs-app-agree `beae92ae`, `caff1497` | `custom_test.go`, `details_check.mjs` | PROVEN |
| L | major | The docs disagreed on which network earners join. | `docs/custom-services.md` still named Docker's default bridge. | `5c1add05`, `471b77be`, `77d707ec` | — (docs) | PROVEN |
| M | major | Three different ways to delete kept data. | The dialog, the banner and the docs each had their own rule. | `8d16c4e5`, `fb227772`, `fe3bc202`, `56f2b4e6`, `8b07efba`, `b08f1f07`, `466ee63e`, `6f2edc13`, `fddcd410` | `removal_check.mjs`, `removal_cli_dom_check.mjs`, `app_removal_consent_e2e_test.go` | PROVEN |
| Removal text | blocker, made by M | After removal: "Nothing else was stored for it", while the login stayed saved. | `fb227772` and `56f2b4e6` checked volumes only. | `b8636a8a`, `caa83502`, `540b5f72` | `removal_check.mjs` | Tests only. Every removal text now says only that a saved login stays, and a command stays alone on its line. |
| N | major | A proxy test result showed only after a reload. | The card was not redrawn when the result came. | proxy-test-result `43ca4017`, `81e2a522`, `108cd223`, `d0cb8e5b`, `21f58a4f`, `dafa74a4` | `proxy_test_dom_check.mjs`, `internal/services/proxies_test.go` | PROVEN |
| Q, phone CF5 | minor | "Nothing needs you" beside "Alerts 1" or beside a wallet with no backup. | The summary ignored alerts and backups. | status-summary `513678ba` | `console_render_check.mjs` | PROVEN |
| S, phone CF6 | minor | Grades A to F had no key. Their reasons showed only on hover. | The reason lived only in a title attribute. | selection-and-grades `fd7a4c1d`, `3f989665` | `rating_check.mjs`, `providers_check.mjs` | Phone CF6 PROVEN. S NOT PROVEN: no key, and the fix showed "C, 13 of 20" beside "4/20". |
| Grade key | minor | The two score forms above, and no key. | `3f989665` used two formats. | `32548a9c`, and `498b28b9` for the pre-deploy card | `rating_check.mjs`, `providers_check.mjs`, `preflight_render_check.mjs` | Tests only |
| T | minor | A selected tile had only a faint border. | No tick, no selected state. | `fd7a4c1d` | `wizard_render_check.mjs` | PROVEN. Phone CF7 NOT EXERCISED. |
| AA, AB, AC, phone CF10 | minor | "Count one or the other", Delete and Refresh gave no feedback. A redeploy did not say it reattached the kept data. | No confirmation messages. | action-feedback `89cfc967`, `4e406e78`, `dd2e4cec` | `custom_check.mjs`, `income_export_check.mjs`, `wizard_deploy_dom_check.mjs` | AC and CF10 PROVEN. AB NOT PROVEN (the 8 s notice was not captured). AA NOT EXERCISED. |
| AE (DI-2) | minor | The LAN fence line kept counting a removed earner. | The count refreshed only on deploy and every 5 minutes. | inspection-minors `59f49ed2`, `e88bf65f`, `2982bafa` | `internal/runtime/fence_recount_test.go` | PROVEN |
| DI-24, DI-31 | minor | The proxy picker cut off the digit that tells proxies apart. Deployed services had no mark in the picker. | Narrow select. No deployed state. | `f975b424`, `cac6baf9`, `fb5108c7`, `9480767d`, `769785e9` | `proxy_run_dom_check.mjs`, `wizard_render_check.mjs` | PROVEN |
| DI-11 | minor | Fleet showed UTC, Logs showed local time. | Fleet printed raw UTC stamps. | `3bfabded`, then `807225dc`, `206c28b4`, `c8b31b75` | `fleet_render_check.mjs`, `proxies_check.mjs` | NOT PROVEN: local and UTC on one proxy error line. The later three convert only whole, real timestamps, also before punctuation. Tests only. |
| Phone layout (CF3, CF13, DI-22) | minor | At phone width the tab bar overflowed, labels overlapped and steppers were cut. | The desktop bar forced a 635 px layout. | phone-topbar `69a8580e`, `a8a8825e`, then `daf368e3` | `onboarding_scroll_dom_check.mjs` | NOT PROVEN: steps fit, but Alerts covered the tabs and Settings was off screen. `daf368e3` tests only. |
| S-1 | minor | 18 reminder controls in English in all 19 translations. | Missing strings. | reminder-translations `aacf6102`, `071a5db3`, `2918bd43` | `reminders_render_check.mjs` | NOT EXERCISED |
| S-7, S-8, S-9 | minor | `cpbackup --help` exited 2. A bad command gave only the usage line. The source example fetched an old release. | CLI argument handling. | cpbackup-cli `2c2e6b95`, `605ca019`, `73165e60`, `54e1f979`, `d4fe2514` | `cmd/cpbackup/help_test.go` | NOT EXERCISED |

**Docs (W5),** branch `tau/fix-desktop-docs`. The cause in every row is a page that was out of date or disagreed with another page.

| Id | Sev | What the reader saw | Fix SHAs | Re-walk at `95638181` |
|---|---|---|---|---|
| C2, C3 | minor | No hash check for macOS or Linux. `gh attestation verify` needs a sign-in nobody mentions. | `69fd708b`, `7b3c6790`, `51c74b87`; layout `bdcb247f` (not walked) | PROVEN. The release generator change is NOT EXERCISED. |
| C4 | minor | Two different ways to open the Mac app. | `83bfbac0` | PROVEN |
| C5 | major | Smart App Control can block the unsigned app, and no remedy was given. | `47b8ff42` | PROVEN (read only, no Windows test) |
| C10, C13 | minor | Unclear how to fill in settings before a restore, and which release opens a backup. | `baa14a06`, `540e56a4`, `84cbff71`, `ff260fc8` | PROVEN |
| C15, C16 | minor | The money4band stop step ignored other machines and linked a config file. | `b610d631`, `c0705191` | PROVEN |
| C8 | minor | The tour of every screen left out Security. | `6ed643d9` | NOT EXERCISED |
| C1 | minor | Intel Mac build "from the next release on", with no date. | `98a48bf1`; `594df04b` (not walked) | NOT PROVEN. `594df04b` now says there is no date yet. |
| C6 | minor | No price for the Home to Pro upgrade or the VM licence. | `f80d8232`; `85e8019b` (not walked) | NOT PROVEN |
| C7 | minor | Pages disagreed on where the Secure VM runs. `4d622ccf` added a disk-size mismatch. | `9e48c891`, `4d622ccf`; `3238f6e4` (not walked) | NOT PROVEN |
| C12, C14 | minor | Restore on Windows was unclear. Keeping the old Mysterium identity on a move was implied, not stated. | `cac62858`, `db301477`, `11e43400`, `939d69c6`, `a84fbce9`, `95638181`; `1315a518`, `431ebfac`, `f4f6ef02`, `d6ee78fe` (not walked) | NOT PROVEN |

### Open, and NEEDS-FIX with an owner

| Item | Sev | What the user sees | Status |
|---|---|---|---|
| Retries on a refused login (A, B) | blocker | After a wrong login the card says "Deployed." and the earner keeps signing in. Docker's back-off still allows about 60 sign-ins an hour. | NEEDS-FIX, owner decides: a retry limit, an automatic stop on a refused login, or a clear Stop action only. |
| No way to forget a saved login (F) | major | Removing a service keeps its saved login by design. Neither Fix credentials nor Settings can clear it. | NEEDS-FIX, owner decides how a login is forgotten. |
| Collect saves silently | major | Collect stores what was typed, even after a refused deploy. Settings can then call that account "Not configured". | Open (`frontend/src/screens/wizard.ts:685`). |
| Earn.fm card (G) | major | The card says to use email and password, but a required API key blocks Deploy. | Open. |
| Removed service shown as "Elsewhere" | major | An old reading from a removed earner reads as if another machine runs it. | Open (`frontend/src/render/services.ts:107`). |
| Fence count includes a crash-looping earner | major | The LAN fence line counts a restarting earner as running behind it. | Open. No sign that isolation failed. |
| Failed proxy copy counted as a crash | major | A failed copy deploy costs the original earner 20 health points. | Open (`internal/services/proxies.go:541`). |
| Retention (Z) | major | Earnings history length is a `config.json` key only, not on the Settings screen. | Open. |
| Backup form can vanish | major | A dashboard redraw can drop the backup form while a save is pending. | Open (`frontend/src/screens/dashboard.ts:428`). |
| DI-37 | minor | "$0.00 · No change vs yesterday" when nothing was read. | NEEDS-FIX, owner decides: the credential cutoff or the account-ID rule. Our attempt broke account-switch tests, so we dropped it. |
| Removal safety | major | Removal acts on names it looks up again after the owner agreed. It can drift from what the owner approved. | NEEDS-FIX, owner: pin removal to the approved container IDs. Also: named volumes Docker refuses to delete, and `docs/proxies.md:372`. |
| Native Mysterium restore | major | Desktop runs Mysterium natively where a binary exists (`app.go:332`, `internal/services/manager.go:173`). Restore refuses it (`internal/services/restore.go:37`), and the CLI only fills a Docker volume. | NEEDS-FIX, owner: there is no documented restore path for a native node. |
| Docs gaps | minor | No date for the Intel Mac build or for Secure VM on Windows and Linux. No prices. CHANGELOG has no v2.1.0 to v2.3.0 headings. The Windows restore and its PowerShell command were never run. | Owner. |
| Fleet copy skips the login notice | minor | A removal started from a proxied copy on Fleet does not say that the saved login stays. | Owner (`frontend/src/screens/fleet.ts:410`). |
| German and Russian Settings tabs | minor | At 900 px the Settings tab labels overlap. | Owner (`frontend/src/style.css:263`). |
| Consent races | minor | A consent answer can land after a newer read and be drawn over (`frontend/src/screens/wizard.ts:158`, `frontend/src/main.ts:238`). | Owner. |
| Command lines in removal texts | minor | The removal texts put a sentence before the `docker volume rm` command on the same line, so a copy of the line takes the words too (`frontend/src/locales/en.json:2286`). | Owner. |
| I, AB, DI-11, S, phone layout | minor | See the Fixed table. | NOT PROVEN or tests only. |
| Smaller pre-existing items found in review | minor | An old success notice after a newer failure. Test disabled when the fleet read fails. Focus lost on Fleet redraw. An edit lost while Leave is pending. A stale install line after consent and leave in one read. Manual Refresh ordering (`frontend/src/app/refresh.ts:9`). A restart count that never resets. Unhandled `loadAppState` rejections (`frontend/src/screens/dashboard.ts:215`). A routed deploy mark that waits up to 60 s. | Owner. |

The re-walks also repeated minors that no fix caused: install commands under "Runtime ready", unexplained terms ("LAN fence", "earning not checked"), "100 · 0% up", unlabelled row icons, no "no account needed" filter, a currency typed as free text, a proxy line silently set to SOCKS5, a failed proxy offered again, the Alerts popover that Escape does not close, and a phone error message drawn off screen.

### Cosmetic or reported only

- The Refresh notice covers part of a heading for 8 s (`89cfc967`).
- The Alerts popover cuts long messages and shows internal labels (E3).
- Provider counts differ between screens (X, DI-15).
- "1 crashes" and "1 days old" (S-4). The missing-file message repeats "open" (S-10).
- DI-13, DI-19, DI-23, DI-25, DI-27, DI-32 to DI-36, DI-38, DI-39: wording drift, broken lines, notices over buttons, mixed button case, grey placeholders that look like values.
- **Not product defects:** phone CF1, CF2, CF4 (the browser tool's hit-testing at phone width), console errors from the dev bridge, container-ID host names (DI-21), and the unstamped dev version in the footer.
- **Not reproduced:** AF, phone CF14, W5-C11. AG (blank window on reload) was sub-second.

## What held up

- First run reached "Runtime ready — Connected to a Docker-compatible runtime." in every walk, in under 30 s.
- ProxyBase Markets deployed with no account and showed "running", also after a reload.
- A bad join said "Not connected … Nothing was saved." Local settings and the custom service stayed as they were, in both walks.
- The custom image deployed, its logs opened in the app, and the kept volume came back after remove and redeploy.
- All three proxy line formats were accepted. A failing proxy stopped the copy with a plain reason.
- The LAN isolation setting, currency and collect interval survived a reload.
- Honeygain's Test login said "Honeygain refused this login. Check what you typed."
- The docs named the right Windows file, the SmartScreen steps and the money4band file. The downloaded installer matched `SHA256SUMS`.

## Not verified, and why

- **Native file dialogs:** backup "Encrypt and save" and "Download CSV" open a save dialog on the host. This browser could not see it, so we do not know if either works.
- **OS keyring:** the sandbox had none. A blocked keyring may leave the app "checking" forever. We did not confirm this on a real Linux desktop.
- **Real provider accounts:** no real login, earnings or payout, and no real count of retries against a provider.
- **Joining a real server:** only a refused join was tested. Every join fix is NOT EXERCISED.
- **Windows and macOS packages:** installers, SmartScreen, Smart App Control and Gatekeeper were read, never run.
- **Real phone width:** only headless Chromium with touch emulation. The original 390 px width was not re-walked.
- **Translated screens, Podman and other runtimes:** English and Docker only.
- **CLI and reminder fixes:** no walk used them.
- **Fixes after the re-walks:** `b8636a8a`, `caa83502`, `540b5f72`, `24e27430`, `daf368e3`, `807225dc`, `206c28b4`, `c8b31b75`, `32548a9c`, `498b28b9` and `fe1f800c` are proven by tests only, not re-walked (walk budget spent). `2809f93b` and `543922c3` were in the re-walk build, but no walk reached their path.
- **Eight later docs commits:** proven by reading only, not re-walked.

## What an agent cannot judge here

- Whether people understand "earning not checked", "LAN fence" and the grade key without the docs.
- Whether a person reads "Deployed." and then a warning on the dashboard as "this failed".
- Trust: whether a person types real logins after seeing a saved login they cannot clear.
- How the narrow window feels in the hand.
- The times: they include agent think time, not human reading speed.

## Prompt for a person's walk

Use a real Windows 11 PC and a real Mac, plus a Linux desktop with a keyring if you can. Use test or throwaway provider accounts only. Write down what you expected, what you saw (exact words) and how long each step took.

1. Download the release for each computer from the README. Check the file the way the docs say. Write down every warning the system shows and whether the docs prepared you.
2. Finish first run. Add one earner with a real test account, then one with a wrong password. Where does the app tell you the login is wrong? Does the earner stop trying?
3. Remove the earner with the wrong login. Can you make the app forget that login?
4. Make a backup with "Encrypt and save" and export a CSV. Did a save dialog open? Where did the files go? Open the CSV in a spreadsheet.
5. Restore the backup on a second computer. Note every step the docs did not give you.
6. Join a real CashPilotClub server with its address and key. Then leave it. Do the setup cards and balances follow at once?
7. Make the window as narrow as a phone. Can you reach every tab, Alerts and Settings?
8. Switch the app to another language. Note every English string you see.

Send the notes and screenshots to the owner privately. Do not include logins, keys or addresses.
