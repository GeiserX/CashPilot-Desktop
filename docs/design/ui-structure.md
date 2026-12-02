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
    shell.ts         page chrome: top bar, page head and foot, nav wiring
    toast.ts         error and info toasts
  screens/           one controller per screen
    dashboard.ts  catalog.ts  import.ts  wizard.ts  fleet.ts
    activity.ts   settings.ts runtime.ts security.ts onboarding.ts
  render/            pure functions, unchanged: state in, HTML out
```

The rules:

1. **A screen owns its state.** A variable that only one screen reads lives in that screen's module and is not exported.
2. **Shared state lives in `app/store.ts`.** Today that is the `AppState` from Go and the active view. A screen reads `store.state` and never keeps its own copy.
3. **Screens do not import each other.** One exception is `openWizard`: the dashboard, the catalog and settings all open the wizard, so `screens/wizard.ts` exports it.
4. **`app/` never imports a screen.** It reaches the router through hooks that `main.ts` sets at start-up (`setRender`, `setLoadAppState`), so the import graph has no cycles.
5. **`render/` stays pure.** No DOM, no globals and no Go calls. Screens call render functions; render functions never call screens.

## How we migrate

One screen per pull request. Each one is a move with no change in behaviour.

Each one is proved the same way:

- `npx tsc --noEmit`, `npm test` and `npm run test:dom` pass.
- `scripts/preview_screens.mjs` draws every screen with invented data in headless Chrome. It writes a screenshot and the `#app` markup of each screen. We take the markup before and after the move, and it must be the same, byte for byte, on every screen.

The order goes from the least connected screen to the most connected one: shared kernel, security and runtime, activity, fleet, settings, catalog and import, dashboard, wizard, onboarding. After the last one, `main.ts` keeps only boot, the router, backend events and language.

New features wait for nothing. A change to a screen that has not moved yet goes into `main.ts` as before, and moves with its screen.

## What the move does not fix

These came up in the review of the UI. Each one has its own bead, because none of them is a structural change.

- **Credential entry.** The deploy form saves credentials and hopes. No binding tests a login before deploying.
- **Window state.** The window opens at 1200 x 800 each time. Wails v2 does not remember size and position, so the app would have to.
- **Dark only.** `main.go` pins the dark appearance on macOS and the CSS sets `color-scheme: dark`. This is a choice, not a gap. Following the OS would be Go and CSS work, and a framework would not help.
- **Money.** A platform with no reading renders as an em dash, never `0.00`, and the render checks enforce it. The move keeps those checks as they are.
