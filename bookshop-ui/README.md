# bookshop-ui

The BookShop web client: one Angular 22 application, standalone components and
signals throughout, talking only to the frozen HTTP surface described in
`../api-structure.md` (§13.1 documents the screens and the four rules they all
follow).

In production the built bundle is embedded in the Go binary
(`bookshop-api/internal/web`) and served from the same origin, so there is one
container to run and no CORS to configure.

## Developing

The dev server proxies `/api` to a backend on `localhost:8080`
(`proxy.conf.json`); start the API first, then:

```sh
npm install
npm start            # http://localhost:4200
```

If the API is listening somewhere else, change the target in
`proxy.conf.json` — nothing else in the client knows a host name. `API_BASE` in
`src/app/core/api/api.ts` is the one place the API's base path is written down.

## Tests

```sh
npm test             # vitest, jsdom, no database and no running API needed
```

The suite covers the parts where a mistake is silent rather than loud: query
parameter encoding, the token refresh (one refresh for concurrent failures, and
a cleared session when the refresh itself fails), `Content-Disposition` parsing,
and the URL-to-query mapping that backs every filtered book view.

## Building

```sh
npm run build        # dist/bookshop-ui/browser
```

The production build enforces the bundle budgets in `angular.json`. To serve the
result from the API binary the way the image does:

```sh
cp -r dist/bookshop-ui/browser/* ../bookshop-api/internal/web/dist/
cd ../bookshop-api && go build ./cmd/bookshop
```

`internal/web/dist` is tracked empty on purpose: a binary built without this step
still compiles and serves the API alone, and says so in its startup log.

## Shape of the code

```
core/api        the HTTP client, the wire types, the error unwrapping
core/auth       tokens, the current user, the interceptor, the route guards
core/services   one service per resource, each mapping 1:1 onto the API
features/       one folder per screen, lazily loaded
shared/         cover, paginator, empty state, error banner, bytes pipe
styles.scss     design tokens; components carry only their own layout
```
