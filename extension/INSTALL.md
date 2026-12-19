# oko extension — install, use, build, remove

Lets oko drive tabs of your everyday Chrome. Local only: the extension is not
in the Chrome Web Store, it ships inside the oko binary, and it talks only to
`127.0.0.1`.

## Install and pair (once)

1. Install oko (Homebrew, a release binary or `make install`; see the
   [README](../README.md#install)). Chrome 125 or newer.
2. Run `oko ext pair`. It writes the extension to
   `~/.oko/extension/unpacked`, starts the bridge, prints a code (valid 10
   minutes, works once) and waits.
3. Chrome → `chrome://extensions` → turn on **Developer mode** → **Load unpacked**
   → pick `~/.oko/extension/unpacked` (in the macOS file dialog press
   Cmd+Shift+. to see the hidden `.oko` folder, or Cmd+Shift+G and paste the
   path). Pin the oko eye from the puzzle-piece menu.
4. Click the oko eye, type the code, press **Pair**. `oko ext pair` prints
   `paired:` and exits; the eye opens.

Keep **Developer mode** on: with it off Chrome disables an unpacked extension
(and one that reloads itself to update never comes back).

## Several Chrome profiles

Chrome gives an unpacked extension the same id in every profile it is loaded
into; oko tells the copies apart by an install id each one makes for itself,
and keeps one pairing and one link per Chrome profile, all at the same time.
Name each Chrome profile with an oko profile when you pair it:

```sh
oko ext pair              # in Chrome profile 1: becomes oko -p mine
oko ext pair -p lg        # in Chrome profile 2 (Load unpacked the same folder there too)
oko -p mine snap          # tabs given in profile 1
oko -p lg snap            # tabs given in profile 2
oko ext status            # every paired Chrome profile, * = the one -p names
```

Pairing a profile name again from another Chrome profile moves that name
there; the Chrome profile that had it says so in its popup ("This Chrome
profile's pairing with oko no longer works") and stops retrying until you pair
it again. With only one Chrome profile paired, every extension profile name
reaches it, so the single-profile flow (`-p mine`) is unchanged. The popup
shows which oko profile a Chrome profile is ("This Chrome profile is oko -p
lg"). `oko -p lg down` gives back lg's tabs and keeps the bridge for the
others; `oko ext stop` stops it for all.

## Use

- On a tab oko may drive: oko icon → **Give this tab to oko**. On that tab the
  oko eye turns solid orange, and Chrome shows its yellow "oko started debugging
  this browser" bar — Chrome always shows it for extension debuggers and it
  cannot be hidden.
- The toolbar eye is the link state: open with an orange pupil = connected;
  closed = the bridge is not running or the extension is not paired;
  half-lidded red with a `!` = the link closed because the bridge failed a
  security check, or pairing was refused. A closed link lets go of every tab;
  the extension reconnects by itself, then give the tabs again. If it keeps
  happening, pair again with a fresh code.
- The popup says in plain words what is wrong and the one thing to do: the
  bridge is not running (run any `oko -p mine` command), this Chrome profile's
  pairing no longer works (pair it again), the extension is out of date, or
  its background part is not running (**Restart oko** right there; the pairing
  stays).
- Then any command with `-p mine`: `oko -p mine snap`, `oko -p mine click e12`, …
- oko sees only the tabs you gave it. To let it open tabs of its own, turn on
  **Let oko open its own tabs** in the popup; those tabs open in a background
  window of oko's own and are marked "opened by oko" in the popup.
- Not possible: Chrome's own pages (`chrome://…`), the Web Store, other
  extensions' pages. `file://` pages need **Allow access to file URLs** on the
  extension's details page.
- If a tab refuses because DevTools is open on it, close DevTools and give it again.

## Take tabs back

- One tab: popup → **Take back** next to it (or **Take it back** on the tab
  itself), or **Cancel** on Chrome's yellow bar.
- Every tab of one Chrome profile: that profile's popup → **Take all back**, or
  `oko ext release` (`-p lg` for that Chrome profile; default `mine`).
- `oko -p mine down` gives back that Chrome profile's tabs too; it stops the
  bridge only when no other Chrome profile is connected.
- Every tab in every Chrome profile, and the bridge: `oko ext stop`.

## Roll back

1. `oko ext unpair` (or `-p lg`: the bridge forgets that Chrome profile's key).
2. `chrome://extensions` → oko → **Remove**.
3. Optional: `rm -rf ~/.oko/extension ~/.oko/profiles/mine`.

## Updating

Update oko (`brew upgrade oko`, a new release binary, or `make install`).
That is all from 0.3 on:

1. The next oko command on an extension profile replaces a bridge from another
   oko build, and the new bridge writes its extension files into
   `~/.oko/extension/unpacked` — only the files that changed, each in one
   rename, never half-written under a running extension, one oko at a time.
   The old bridge itself decides it is idle (no command attached, no pairing
   code open) and from then on refuses new commands, so a replacement never
   cuts off a command; a busy bridge is kept until a later command finds it
   idle. A bridge from an oko before this check is never stopped
   automatically: oko prints a note, and `oko ext stop` (when nothing uses it)
   lets the next command start the new one.
2. Every extension file set has a build hash (`build.js`, written by oko). After
   the handshake the bridge names its build; an extension that runs another
   one and finds that build in its folder reloads itself
   (`chrome.runtime.reload()`), in every Chrome profile, once. If the folder
   is not the one oko writes, or the reload did not take within ten minutes,
   the popup says so instead and names the one thing to do.
3. `oko ext status` shows a connected extension of another build until it has
   reloaded.

Once, from 0.2 (an extension from before builds cannot reload itself):
`chrome://extensions` → the oko card → the circular reload arrow, in each
Chrome profile that has oko. Chrome keeps the old service worker until then.

## Why it used to drop off (fixed in 0.3)

- Large answers closed the link: Chrome splits a big websocket message
  (a screenshot, a large DOM or `eval` result) into fragments, and the bridge
  read each fragment as a message, so the frame check failed ("a frame failed
  authentication") and the link closed. The bridge now reads whole messages.
- Two Chrome profiles took turns: the same extension in two profiles has one
  id, and the bridge kept one pairing, so pairing one profile broke the other
  ("handshake: no answer" every 30 s). Now each Chrome profile has its own
  pairing and link.
- `oko ext pair` rewrote the loaded folder in place; Chrome reads
  `background.js` from it whenever it restarts the worker, and a half-written
  file left the popup with "Receiving end does not exist". Files are now
  replaced whole, and the popup can restart oko itself.

## Build and develop

The extension is plain JavaScript with no build step (MV3, ES modules):
`manifest.json`, `background.js` (service worker: pairing, the authenticated
link to the bridge, `chrome.debugger` per handed-over tab, toolbar icon),
`protocol.js` (HMAC/ECDH/channel), `cdp-policy.json` (the CDP allow-list, also
read by the bridge), `build.js` (`'source'` in the checkout; oko writes the
build hash there, so an extension loaded from the checkout never reloads
itself), `popup.*`, `restricted.js`, `scrub.js` (credentials out of relayed
Network events), `icons/`. `embed.go` embeds
these files in the oko binary; the bridge side is `internal/bridge`, the CLI
side `cmd/ext.go`.

```sh
make build                    # go build: the binary carries the extension
./oko ext path                # write it to ~/.oko/extension/unpacked
# chrome://extensions → reload the oko card (or Load unpacked the first time)
make lint test                # go vet + unit tests
go test ./e2e -run '^TestExtension' -count=1 -v   # real Chrome, see below
```

A new file under `extension/` must also be listed in the `go:embed` line of
`embed.go`. A new CDP method a command needs goes into `cdp-policy.json`
(`client` for oko commands, `bridge` for the bridge's own calls), never as a
wildcard. Bump `version` in `manifest.json` when the extension's behaviour
changes; `chrome://extensions` and `oko ext status` show it. The build hash
changes by itself with any file.

The e2e tests load the unpacked extension into a throwaway headless Chrome
with a temporary profile (`--use-mock-keychain --password-store=basic`, so
the macOS keychain is never touched), pair it with a bridge on a free port and
drive it: real commands on handed-over tabs, the CDP boundary, impersonation
and relayed-frame attacks, release paths, large answers, two Chrome profiles
at once, self-update, a dead worker. The harness turns Developer mode on in
the throwaway profile (as a user who loads unpacked has it), so a
self-reloading extension comes back. `$OKO_EXT_CHROME` picks another Chrome
binary.

To look at the popup without Chrome APIs, open `popup.html` over a local HTTP
server with a stub `chrome` object (`chrome.runtime.sendMessage` resolving to
`{ ok: true, state }` and `chrome.tabs.query`); the shape of `state` is
`state()` in `background.js`.

## How it is guarded

- Both sides prove themselves on every connection, the bridge first: an HMAC
  challenge-response with a key both derived during pairing (ECDH + the
  one-time code), one key per Chrome profile. The key never crosses the socket. Something else listening
  on the port gets only random nonces, and the popup shows "link
  closed".
- After that every message, both ways, carries a counter and an HMAC under a
  key for that connection and direction. A program that relays a genuine
  handshake cannot add, change, replay or reorder a message: the first one
  that does not check out ends the connection.
- When the connection ends on a failed check, the extension also detaches from
  every tab it held: oko holds nothing until you give a tab again.
- Pairing: the code (10 minutes, one use, 5 attempts) is never sent either;
  each side proves it with an HMAC keyed by PBKDF2(code).
- The bridge listens on `127.0.0.1` only (`$OKO_EXT_PORT`, default 47222) and
  answers only requests addressed to `127.0.0.1`/`localhost`; requests with a
  browser `Origin` are refused on the oko-command side.
- oko commands prove they hold `~/.oko/extension/client.secret` (0600) the same
  way, after the bridge proved it first, and get a short-lived ticket; the
  secret itself is never sent.
- Only the CDP methods page commands need reach a tab (`cdp-policy.json`,
  checked by the bridge and again by the extension): no cookie or storage
  methods, no other tabs, no browser-level calls, no downloads; navigation
  only to http(s) and about:blank, and only on the site the tab was handed
  over on (the extension lets go of a tab whose page goes to another site).
  Commands on a frame of the tab (a child session) run only while that frame
  shows the tab's site; a frame of another site is refused. A handed-over tab
  takes no raw `Input.*`: oko's click, hover, type, fill and press come as
  `Oko.*` methods naming an element (a backend node id). The extension
  resolves it in an isolated world of random name in the tab's top document,
  refuses an element in any frame, and sends the input itself: a click at a
  point the world (`elementFromPoint`) and Chrome's own hit test
  (`DOM.getNodeForLocation` in document coordinates, scroll from
  `Page.getLayoutMetrics`, passing through `pointer-events: none` as real
  input does) both place on the element and on no frame, checked again right
  before every press, keys and
  text only while that element, or the page and no frame, holds focus (closed
  shadow roots searched through `DOM.describeNode`). oko commands cannot reach
  the world: its name prefix (`worldName`, `objectGroup`), its context ids,
  any `uniqueContextId` and object ids of its contexts are refused, and its
  `Runtime` events are dropped. Emulation that scales or shifts the view is
  refused on such a tab, and a pinch-zoomed page is not clicked. Tabs oko
  opened itself take raw input as before.
- Network events reach oko without Cookie, Set-Cookie and Authorization
  headers, and without the *ExtraInfo events that carry raw cookies
  (`scrub.js`, again in the bridge). Script in the page (`eval`) still reads
  what the page itself can.
