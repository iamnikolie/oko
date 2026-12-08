# Security Policy

## Supported versions

The latest release is the supported one. Fixes land on `main` and go out in the
next tag.

## Reporting a vulnerability

Please do **not** open a public issue for a security problem.

Use GitHub's private vulnerability reporting instead:
[Security → Report a vulnerability](https://github.com/iamnikolie/oko/security/advisories/new).
That opens a private advisory visible only to the maintainers.

Include what you did, what happened, and the impact you think it has. Expect a
first response within a week — this is a spare-time project, not a product with
an on-call rotation.

## Scope notes

Some things are known and by design rather than vulnerabilities:

- **The debugging port is open to local processes.** Each profile's Chrome
  listens on a random port bound to 127.0.0.1. Anything running as you (or any
  local process that can reach loopback) can drive that browser and read its
  cookies. Keep banking and primary accounts out of oko profiles.
- **Proxy credentials are stored in plain text** in
  `~/.oko/profiles/<name>/state.json` at mode 0600, like `.netrc`. The local
  proxy relay listens on 127.0.0.1 without authentication of its own.
- **A handed-over tab is that site's page.** On your own Chrome (the
  extension), oko can do on a handed-over tab what the page's own script can:
  read its DOM, script-readable cookies and storage, and send requests as you
  to that site. The tab is bound to the site it was handed over on, Cookie and
  Authorization headers are removed from the network events oko receives, and
  no cookie, storage or browser-level CDP method reaches the tab. Frames of
  other sites inside the tab (ones the page embeds or a command injects) are
  not driven: commands on their own sessions are refused. Such a tab takes no
  raw `Input.*` from oko at all (a raw event names only a point, and Chrome
  sends it into whatever frame is there). oko's `click`, `hover`, `type`,
  `fill` and `press` name an element instead; the extension finds it in the
  tab's top document from an isolated world of its own, refuses one inside
  any frame (of the same site too), and sends the input itself: a click only
  at a point where both that world and Chrome's own hit test (in document
  coordinates, the scroll read from Chrome) find the element and no frame,
  keys and text only while the element (or, for `press` and `type` without
  `--into`, the page and no frame) holds focus. No oko command can reach that
  world: its name, context ids, unique ids, object ids and object group are
  refused, and its events are not relayed. Open limits: screenshots show
  those frames' pixels; script on the page's own session reaches a frame of
  another host on the same site (`b.example.com` in a tab bound to
  `a.example.com`, same renderer process), though no input goes into it; the
  click point is checked again right before every press, after the page has
  seen the mouse move and any earlier press, but a page script that moves a
  frame or focus in the moment between the last check and the event (on a
  timer, not in answer to oko's own events) could still steer one press or
  key; a pinch-zoomed page is
  not clicked, and emulation that scales or shifts the view is refused; an
  editor inside an iframe of the tab's own site cannot be typed into. "Let oko open its own tabs" lets oko open any site in that Chrome
  profile.
- **Page content is third-party input.** `read`, `snap`, `console` and `net`
  print what websites put there, unsanitized. An agent reading it should treat
  it as untrusted (prompt injection).
