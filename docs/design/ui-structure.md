# How the Desktop UI is built, and how it gets there

## The problem

The frontend has two layers.

- `frontend/src/render/` holds about 60 pure functions. Each one takes state and returns HTML. About 50 Node checks drive them with invented state and assert on the HTML (`npm test`).
- `frontend/src/main.ts` holds everything else, in one file of 4,130 lines. That covers the state of ten screens (about 100 module-level variables), every event listener, every call into Go, and the router that picks the screen.

The render layer is in good shape. The pain is `main.ts`. To change one screen you scroll past nine others. Its state is shared by accident, because any function can read or write any variable. And it cannot be imported by a test, because it grabs `#app` when it loads.

## What we decided

**No framework.** We keep vanilla TypeScript, Vite and zero runtime dependencies. We split `main.ts` into one module per screen.

Why not Svelte, Lit, React or Vue:

- The component layer already exists. The 60 render functions are components: pure, small and tested. A framework would make us rewrite them and their 50 checks. Svelte needs a new file format. Lit returns template objects, not strings, so every check would need a DOM shim or an SSR package.
- The Wails bindings do not need a framework. `wailsjs/go/main/App` and `wailsjs/runtime` are plain ES module functions. Any module can call them.
- Popular Wails apps mostly use Vue or React (tiny-rdm, go-stock, RWKV-Runner). None of them gives a reason that applies here. We found no write-up of a Wails app that regretted staying vanilla.
- Zero runtime dependencies means no supply chain and no framework upgrades to chase.

What a framework would buy is DOM diffing. Today a redraw replaces `innerHTML`, which drops focus, scroll and half-typed input. The app already handles this by hand in the places that matter (`restoreSettingDrafts`, `keepsLiveEditor`, `maybeResetScroll`). If one screen starts to fight this, use `lit-html` on that screen only. It is about 5 kB, needs no Vite plugin, and can go in one screen at a time.

## The structure

```
frontend/src/
  main.ts            boot, router, backend events, language, runtime surfaces
  app/               what every screen shares
    store.ts         the app state and the active view
    hooks.ts         the router's entry points: draw, read the state, open a view
    shell.ts         page chrome: top bar, page head and foot, nav wiring
    toast.ts         error and info toasts
    language.ts      the language from Go and the Settings picker
    consent.ts       session consent, behind its one shared queue
    join.ts          the Join my CashPilotClub form (first run and Settings)
    refresh.ts       read deployments and state again, then draw
    deploy_consent.ts the deploy consent question the wizard and Import both ask
    dom.ts           small form reads more than one screen needs
    wallet_copy.ts   the wallet copy buttons on the dashboard and in the wizard
  screens/           one controller per screen
    dashboard.ts  catalog.ts  import.ts  wizard.ts  fleet.ts
    activity.ts   settings.ts runtime.ts security.ts onboarding.ts
  render/            pure functions, unchanged: state in, HTML out
```

The rules:

1. **A screen owns its state.** A variable that only one screen reads lives in that screen's module and is not exported.
2. **Shared state lives in `app/store.ts`.** Today that is the `AppState` from Go and the active view. A screen reads `store.state` and never keeps its own copy.
3. **Screens do not import each other.** What one screen needs from another goes through the router. The dashboard, the catalog and Settings open the wizard with `openWizard` from `app/hooks.ts`. Code that two screens share, such as the Join form, lives in `app/`.
4. **`app/` never imports a screen.** It reaches the router through `app/hooks.ts`, which `main.ts` fills once at start-up (`setAppHooks`), so the import graph has no cycles.
5. **What crosses screens has one owner, and it stays one.** Some behaviour is shared today, and splitting it per screen would break it:
   - A click on any tab resets the wizard's drafts. The shell calls `navigate`, and the router asks the wizard to reset.
   - Leaving a view clears what must not outlive it: the wizard's typed credentials and new seed phrase, and a seed phrase revealed on the dashboard. The router runs each screen's leave step before it draws the next one.
   - Settings and the wizard write session consents through one queue (`queueSessionConsent`). Each answer replaces the whole consent map, so two queues would let a late Accept overwrite a newer Withdraw. The queue stays in one shared module, `app/consent.ts`.
   - The runtime page and onboarding share the Docker checklist and its `dispose`, and the `setup:resume` event. They move together, with the router.
6. **`render/` draws and does not decide.** Render functions take state and return HTML, and never call Go or a screen. Two known exceptions stay where they are: `render/i18n.ts` holds the current locale, and `render/session_wire.ts` wires the consent card's buttons.

## How we migrate

One screen per pull request. Each one is a move with no change in behaviour.

Each one is proved the same way:

- `npx tsc --noEmit`, `npm test` and `npm run test:dom` pass.
- `scripts/preview_screens.mjs` draws every screen with invented data in headless Chrome. For each screen it writes a screenshot, the `#app` markup, and the list of Go bindings and events the screen asked for. We take both before and after the move, and they must be the same, byte for byte, on every screen. The list records each call's name and how many arguments it got, not the values: `GetActivity(1)` and `GetActivity(7)` look the same in it. The capture fails, rather than saving the wrong page, when a view does not open or does not settle.
- The diff is a move. `git diff --color-moved` shows the code that left `main.ts` arriving unchanged in its module. Every line that is not a pure move is named in the pull request.

The preview proves what each screen draws and asks for. It does not click every button, so a listener lost in a move would not show in it. That is what the last check is for.

The order goes from the least connected screen to the most connected one: shared kernel, security and runtime, activity, fleet, settings, catalog and import, dashboard, wizard, onboarding. After the last one, `main.ts` keeps only boot, the router, backend events and language.

Where it stands: every screen up to the wizard has moved, and `main.ts` is down from 4,130 lines to about 560. The runtime page and onboarding are still in `main.ts`. They share the Docker checklist, `setupResume` and `hostCheck` with the router, and `hostCheck` shares its request counter with `loadAppState`, so a late reading cannot overwrite a newer one. Moving them means moving that runtime reading out of the router first, which is a change in its own right, not a move. It has its own bead.

New features wait for nothing. A change to a screen that has not moved yet goes into `main.ts` as before, and moves with its screen.

## What the move does not fix

These came up in the review of the UI. Each one has its own bead, because none of them is a structural change.

- **Credential entry.** Done for the services whose login is cheap and safe to test: the setup card's **Test login** button (`TestServiceCredentials`, `internal/collectors/check.go`) asks the provider once, saves nothing and answers in a sentence. The others still save and hope; `check.go` says why each one is left out.
- **Window state.** The window opens at its default size each time: 1200 x 800, or smaller on a small screen (`window_fit.go`). Wails v2 does not remember size and position, so the app would have to.
- **Dark only.** `main.go` pins the dark appearance on macOS and the CSS sets `color-scheme: dark`. This is a choice, not a gap. Following the OS would be Go and CSS work, and a framework would not help.
- **Money.** A platform with no reading renders as an em dash, never `0.00`, and the render checks enforce it. The move keeps those checks as they are.
