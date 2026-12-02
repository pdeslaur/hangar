# jellyfin-sso

Puts [Jellyfin](https://jellyfin.org) behind single sign-on, apps included. It runs in Jellyfin's pod, between the reverse proxy doing the sign-on and Jellyfin: it signs browsers in as the user the sign-on names, signs apps in without Jellyfin's passwords, and hands every client a token of its own, which it swaps for a Jellyfin token on each request. Jellyfin's tokens never leave the pod, never expire on their own, and stop working the moment anything reaches Jellyfin around jellyfin-sso.

## Setting it up

```mermaid
flowchart LR
    client["Browsers and apps"] -->|HTTPS| proxy["Reverse proxy<br>(signs in on /sso/*)"]
    proxy <-.->|OIDC| idp["Identity provider"]
    subgraph pod["Jellyfin's pod"]
        sso["jellyfin-sso<br>127.0.0.1:8097"] -->|"Jellyfin token"| jellyfin["Jellyfin<br>127.0.0.1:8096"]
        sso --- state[("sessions")]
    end
    proxy -->|"/sso/*: X-SSO-User<br>else: jellyfin-sso token"| sso
```

jellyfin-sso does no OIDC itself: the reverse proxy signs users in and tells jellyfin-sso who they are in a header, on `/sso/*` alone. Every other path, `/sso-static/*` included, goes to jellyfin-sso without a sign-on, since apps can't do one: their requests carry a jellyfin-sso token instead. `/sso-static/` holds the pages' scripts and styles, and `sso.js`, which jellyfin-web loads before anyone has signed in: it's what sends them to `/sso/login`, and, once they sign out, to `/sso/logout`.

1. **The identity provider.** Register an OIDC client for the reverse proxy, its redirect URI under `/sso/` (`/sso/callback` below), and limit it to the users allowed Jellyfin, like a group: without `USERS`, whoever signs in gets the Jellyfin user of the same name.
2. **Jellyfin.** Make the users, with the identity provider's usernames, or map them with `USERS`, or set `CREATE_USERS` for jellyfin-sso to make them. Enable Quick Connect in the dashboard's general settings. Have it listen on loopback alone, under Networking, so only jellyfin-sso, in the same pod or network namespace, reaches it, and publish no port of its own. Under Networking too, add `127.0.0.1` to its known proxies: otherwise Jellyfin ignores the client's address in `X-Forwarded-For`, which jellyfin-sso passes on from the reverse proxy, and takes every client for jellyfin-sso, on its local network, where it lifts its remote-access restrictions and bitrate limits.
3. **jellyfin-sso.** Run it beside Jellyfin, with Jellyfin's `/config` mounted read-write for `JELLYFIN_DB`. It keeps its sessions beside Jellyfin's database, so they're backed up and restored with it.
4. **The reverse proxy.** Send everything to jellyfin-sso. On `/sso/*`, sign users in and set `USER_HEADER` to their username, and sign them out on `/sso/logout`, of the identity provider too. Everywhere, remove a client's own `USER_HEADER`, and set `X-Forwarded-For` to the client's address, replacing a client's own, as Caddy does unless told to trust it. With Caddy and [caddy-pocketid](https://github.com/pdeslaur/caddy-pocketid) 0.4.0 or later, whose client in PocketID has `https://jellyfin.example.com/` among its logout callback URLs:

   ```caddyfile
   jellyfin.example.com {
       request_header -X-SSO-User

       route /sso/* {
           pocketid_auth {
               issuer        https://id.example.com
               client_id     {$POCKETID_CLIENT_ID}
               client_secret {$POCKETID_CLIENT_SECRET}
               callback_path /sso/callback
               logout_path   /sso/logout
               forward_claim preferred_username X-SSO-User
           }
           reverse_proxy 127.0.0.1:8097
       }

       reverse_proxy 127.0.0.1:8097
   }
   ```

   Any proxy doing the same works, like oauth2-proxy behind Caddy's `forward_auth` or nginx's `auth_request`. A proxy that can't sign out leaves `/sso/logout` to jellyfin-sso, which sends the browser back to jellyfin-web, signed in again.
5. **Signing in.** A browser opening Jellyfin without a session never sees its login page: jellyfin-sso sends it to `/sso/login`, through the sign-on. Apps sign in from the account page, `/sso/`, "My devices" in jellyfin-web's menu: by approving their Quick Connect code, there or in jellyfin-web, or, for those asking for a password, with a one-time code as the password.

## How it works

- **Tokens.** Jellyfin's access tokens are opaque strings it looks up, in its devices and then its API keys; nothing outside it can mint one. jellyfin-sso gets them from Jellyfin's own API with an API key, logging a device in as any user through Quick Connect, and keeps them in sessions, one per user's device, in a SQLite file of its own. A client gets a jellyfin-sso token, kept only as its hash.
- **The proxy.** On every request, jellyfin-sso removes every token, wherever Jellyfin would read one (the `Authorization` header's `Token`, `X-Emby-Authorization`, `X-Emby-Token`, `X-MediaBrowser-Token`, and `ApiKey` or `api_key` in the query in any case), in Jellyfin's order and with its parsing. If it found a live jellyfin-sso token, it sends Jellyfin that session's Jellyfin token in an `Authorization` header; otherwise none. A Jellyfin token sent to jellyfin-sso reaches Jellyfin as no token at all. jellyfin-sso logs each request whose token it refused, and why: a jellyfin-sso token past its expiry, kept a day after it to tell, one of an idle session, or one it doesn't know.
- **Browsers.** `GET /sso/login` names the browser by a device ID it keeps in a cookie, `jellyfin-sso-device`, makes its session if it has none, and answers a page storing a token for it where jellyfin-web reads its credentials. jellyfin-web's page, `/web/`, goes only to a browser whose cookie names a live session; others are sent to `/sso/login`. That spares them Jellyfin's login page, and guards nothing: the page is public, and the cookie the browser's to set. jellyfin-sso adds a script to jellyfin-web's page, `/sso-static/sso.js`, which refreshes the token before it expires, `REFRESH_BEFORE` ahead, from `POST /sso/session`, and sends jellyfin-web's own login page to `/sso/login`, for a session ending while the page is open. It also keeps jellyfin-web on the token jellyfin-sso last gave: jellyfin-web writes back the credentials it holds in memory, and a page open since before a refresh, in any tab, would put back an expired token. A browser's tokens last `BROWSER_TTL`; its session, and the Jellyfin token in it, stay across refreshes, and across sign-ins while the cookie lasts.
- **Signing out.** jellyfin-web's sign-out ends the browser's session, and jellyfin-sso marks it with a cookie, `jellyfin-sso-signed-out`: then `sso.js`, or jellyfin-sso when the page is opened again, sends the browser to `/sso/logout` rather than `/sso/login`, for the reverse proxy to sign out of the identity provider too. A browser landing on the login page for another reason, its session ended from another device, say, signs in again.
- **jellyfin-web's menus.** jellyfin-sso adds "My devices", a link to the account page, to the `menuLinks` of jellyfin-web's `config.json`, shown in its side menu, and sends it uncached: Jellyfin's web files have no `Cache-Control`, which lets browsers keep them days without asking. `sso.js` adds it to the user menu too, after Quick Connect, as a copy of its item: the avatar's menu in the new layout, the user's page in the classic one. jellyfin-web has no setting for that menu, so a release changing it may drop the item, and the side menu's link stays.
- **Apps.** Their tokens last until revoked. An app with Quick Connect uses Jellyfin's own, its code approved on the account page or in jellyfin-web; jellyfin-sso replaces the Jellyfin token in the result with its own. An app asking for a password, like Infuse, takes a one-time code from the account page as the password: jellyfin-sso answers `POST /Users/AuthenticateByName` itself, so Jellyfin's passwords never work through it. A code lasts 10 minutes, works once, and is voided after 5 wrong guesses. The obsolete `POST /Users/{id}/Authenticate` and the password resets are refused.
- **Services signing their users in.** A service that signs Jellyfin users in with Quick Connect, like Seerr with [seerr-sso](../seerr-sso), reaches jellyfin-sso on `INTERNAL_ADDR`, which only it should reach, like through an mTLS tunnel. There, `POST /internal/quickconnect`, `{"Code": "123456", "User": "phil"}` as `application/json`, approves the service's code for the sign-on's user, mapped by `USERS` as on `/sso/`; nothing else is there. The service then logs in with the code like an app, getting a jellyfin-sso token. Whatever reaches `INTERNAL_ADDR` signs in as any user jellyfin-sso maps.
- **Services acting as one user.** A service with no user behind its requests, like Seerr's library sync, reaches Jellyfin through `SERVICE_ADDR`, which only it should reach, like through an mTLS tunnel to a socket. There, a `GET` or `HEAD` with a token that is no live jellyfin-sso token's, whatever the token, acts as `SERVICE_USER`: the service holds no secret, and its API key setting can be any placeholder. It only reads that way: any other request with such a token reaches Jellyfin with none, so a logout never logs `SERVICE_USER` out. Its users still sign in through it, sending no token, and act as themselves with the jellyfin-sso tokens they get. jellyfin-sso logs `SERVICE_USER` in on a device of its own, `jellyfin-sso-service`, when first needed, keeps that Jellyfin token in memory, and logs in again when Jellyfin stops taking it, an administrator having deleted the device, say: that one request fails. It is no session, so no one ends it on `/sso/`, and logging in again at each start ends the last start's token. At start, jellyfin-sso creates `SERVICE_USER` as an administrator if Jellyfin has no user of that name, with a password nobody knows, whatever `CREATE_USERS` says, and refuses to start if it has one that isn't an administrator: someone else may use it, and jellyfin-sso doesn't make it one.
- **The account page.** `/sso/`, "My devices", approves Quick Connect codes, gives one-time codes, and lists the user's sessions, each with a button ending it.
- **Ending sessions.** A session unused for `IDLE` ends: every `SWEEP_EVERY`, jellyfin-sso logs its Jellyfin token out and deletes it. Logging out with the token ends it alone, where deleting its device would end every user's tokens on the same device ID, as on a shared browser.
- **Its API key.** At start, it waits for Jellyfin, then writes a random token into Jellyfin's database as the API key `API_KEY_NAME`, replacing the one it wrote before, which Jellyfin reads on each request. The token never leaves jellyfin-sso, and its sessions don't depend on it: their Jellyfin tokens are devices'. It refuses to if the `ApiKeys` table's columns aren't the ones it knows. It writes nothing else there: Jellyfin keeps its devices in memory.

## Trust

The reverse proxy in front of it has to sign users in on every path under `/sso/`, and none under `/sso-static/`, and set `USER_HEADER` there, removing a client's own; on other paths, jellyfin-sso never reads it. Jellyfin has to listen where only jellyfin-sso reaches it, on loopback: anything else in the pod can use jellyfin-sso's API key, and anything reaching Jellyfin directly bypasses jellyfin-sso. jellyfin-sso refuses a `POST` from another site, by its `Sec-Fetch-Site` or `Origin`, with Go's `http.CrossOriginProtection`.

Jellyfin trusts the `X-Forwarded-For` that jellyfin-sso passes on from the reverse proxy, once `127.0.0.1` is among its known proxies, so the reverse proxy has to replace a client's own.

Whatever reaches `INTERNAL_ADDR` signs in as any user jellyfin-sso maps, like the reverse proxy: only the services trusted to sign their users in should. `/internal/` takes JSON alone, which a browser sends another site only after a CORS preflight it never answers, so a page can't have a browser reaching `INTERNAL_ADDR` approve a code.

Whatever reaches `SERVICE_ADDR` reads as `SERVICE_USER`, an administrator: Seerr passes its own administrator's Jellyfin user ID, which only an administrator may ask about. An administrator reads everything, Jellyfin's API keys included, so only the service should reach it: a socket only its tunnel shares.

With `USERS`, only the users it maps sign in, as the Jellyfin users it names. Without it, every user the sign-on lets through signs in as the Jellyfin user of the same name, compared without case, so the identity provider decides who gets in. With `CREATE_USERS`, jellyfin-sso creates a Jellyfin user it doesn't find, on its first sign-in or first approved code, with Jellyfin's defaults for a new user and a password nobody knows; otherwise it creates none.

## Configuration

| Variable | Default | |
|---|---|---|
| `JELLYFIN_DB` | | Jellyfin's database, like `/config/data/data/jellyfin.db`. Required. |
| `STATE` | `jellyfin-sso.db` beside `JELLYFIN_DB` | Its own database, of sessions. It has to last across restarts: losing it signs every client out. Best out of Jellyfin's reach: beside `JELLYFIN_DB`, Jellyfin, or a plugin of its, could add tokens of its own. |
| `ADDR` | `127.0.0.1:8097` | Where it listens: the reverse proxy's upstream. |
| `INTERNAL_ADDR` | | Where the services signing their users in reach it, and only they: a host:port, or `unix:PATH` for a socket, which only what shares its directory reaches. Without it, none do. |
| `SERVICE_ADDR` | | Where a service reaches Jellyfin as `SERVICE_USER`, and only it: a host:port, or `unix:PATH` for a socket. Without it, none does. |
| `SERVICE_USER` | | The Jellyfin administrator `SERVICE_ADDR` reads as, created at start if missing; an existing user that isn't an administrator stops it from starting. Required with `SERVICE_ADDR`. |
| `JELLYFIN_URL` | `http://127.0.0.1:8096` | Jellyfin. |
| `API_KEY_NAME` | `jellyfin-sso` | Its API key's name in Jellyfin. |
| `USER_HEADER` | `X-SSO-User` | The header naming the signed-in user on requests to `/sso/`. |
| `USERS` | | The users allowed in and their Jellyfin usernames, like `phil:Phil,anna:Anna`. Without it, everyone the sign-on lets through, as the Jellyfin user of the same name. |
| `CREATE_USERS` | `false` | Create the Jellyfin user of a signed-in user Jellyfin doesn't have, with Jellyfin's defaults for a new user. |
| `BROWSER_TTL` | `8h` | How long a browser's token lasts. |
| `REFRESH_BEFORE` | `1h` | How long before its token expires a browser refreshes it, at most half of `BROWSER_TTL`. |
| `IDLE` | `1080h` | How long a session lasts unused: 45 days. |
| `SWEEP_EVERY` | `1h` | How often it ends idle sessions. |

jellyfin-sso tells systemd it's ready, through `NOTIFY_SOCKET`, once it listens.

## Pages

The pages under `/sso/` are Go `html/template` templates in [`internal/jellyfinsso/web/templates`](../../internal/jellyfinsso/web/templates), rendered by jellyfin-sso, and their files under `/sso-static/` are in [`static`](../../internal/jellyfinsso/web/static), both embedded as they are: nothing is built. The account page's forms work without JavaScript, and [Unpoly](https://unpoly.com) swaps in the part of the page each one changes, and refreshes the sessions every 10 seconds. `sso.js`, the script the proxy adds to jellyfin-web, is plain JavaScript: it runs in jellyfin-web's page, beside its own code.

`unpoly.min.js` and `unpoly.min.css` are Unpoly's, from its npm package, with a line naming its version, the package's hash and its license added at the top. Renovate doesn't update them. To update them, download the package's tarball from the npm registry, check its `sha512` against the registry's `dist.integrity`, and copy the two files in the same way.

## Image

`ghcr.io/pdeslaur/jellyfin-sso`, for `linux/amd64` and `linux/arm64`, tagged `latest` and with the short commit SHA. See [Images](../../README.md#images) for how it's built and how to verify its signature.
