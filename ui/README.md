# flowsvc UI

The flow UI, as an npm workspace of three packages:

| Package | What it is |
|---|---|
| `packages/ui-kit` (`@jp2195/ui-kit`) | Design tokens, layout, tables and controls every module builds on, and the module contract's types. |
| `packages/flows-ui` (`@jp2195/flows-ui`) | The flows module: its screens, routes and nav, and a client generated from `api/openapi.yaml`. |
| `shell` (`@jp2195/flows-shell`) | The standalone shell `flow-api` embeds: sign-in, chrome, and the flows module. |

`flow-api` serves the shell's build at `/` and every path outside `/v1`, so a
deep link loads the app. The build lands in `webui/dist`, which
`webui/webui.go` embeds; a `flow-api` built without it answers its pages with
a note to run `make ui`.

## The module contract

A module exports a `ModuleDefinition` (`ui-kit/src/module.ts`): its `id` (the
same one its API's `GET /v1/module` answers), `title`, `routes`, `nav` and
`settings`, and a `configure` function. A host calls `configure` once, before
any of the module's screens renders, with:

- `apiBase`: where the module's API is. `''` standalone, where the module's
  own service serves the page; the gateway's prefix (`/api/flows`) inside a
  console.
- `token`: a provider for the current credential. The host owns sign-in; a
  module never stores or shows a token.
- `onUnauthorized`: called when the API refuses the token, so the host can
  ask for another.

Every screen lives under the module's prefix (`/flows/...`), the prefix the
cross-module URL contract links to. A module imports from `@jp2195/ui-kit`,
never from another module. Modules are composed at build time:
`shell/src/modules.ts` lists the ones this shell mounts.

## Working on it

```
make ui-dev     # hot reload on :5173, /v1 proxied to the dev stack's flow-api on :9482
make ui-test    # vitest over every package
make ui-gen     # regenerate packages/flows-ui/src/api/generated from api/openapi.yaml
make ui         # typecheck and build into webui/dist; then `make build` embeds it
make e2e        # Playwright, end to end, against the dev stack's flow-api on :9482
```

`e2e/` drives Chromium through the UI as `flow-api` serves it, against the dev
compose stack (`docker compose -f docker-compose.dev.yml up -d --build`),
whose synthetic exporters give every screen real traffic. It waits for flows
to land before the first test, signs in with the stack's dev token, and
cleans up the saved query it makes. `npx playwright install chromium` fetches
the browser it pins, or `FLOWSVC_E2E_CHROMIUM` names one already installed;
`FLOWSVC_E2E_URL` and `FLOWSVC_E2E_TOKEN` point it at another `flow-api`. CI
runs it in the `e2e` job, keeping the report and traces of a failed run.

The generated client is committed. CI regenerates it and fails on any
difference, so a contract change that is not regenerated fails there, and one
that breaks a screen's use of it fails the typecheck.

Colors come only from `ui-kit/src/styles/tokens.css`; a test fails on a raw
color anywhere in the UI.

## Where ui-kit came from

`ui-kit` started as a copy of Vantage's UI components (`ui/src` in
[jp2195/vantage](https://github.com/jp2195/vantage)): its tokens, controls,
app shell, data table, window picker, screen header, stat tile, notice and
number and time formatters. Vantage is unchanged and adopts the kit later.
The copies were made generic where they named Vantage's own types: the table
takes a `partial` flag and a footer slot in place of Vantage's response
metadata, and the shell takes its brand and nav as props. Comments that
mention Vantage's screens describe where a rule was learned.
