// oko extension service worker: the bridge between the oko CLI and the tabs
// the user hands over. It holds one chrome.debugger attachment per handed-over
// tab and relays CDP for it to the local oko bridge (ws://127.0.0.1:<port>/ext).
// The bridge must prove it holds the pairing key before the worker sends it
// anything or runs any of its commands, every frame after that is
// authenticated both ways (protocol.js), and only the CDP methods in
// cdp-policy.json reach a tab.
import { restricted } from './restricted.js';
import { scrubEvent } from './scrub.js';
import { BUILD } from './build.js';
import policy from './cdp-policy.json' with { type: 'json' };
import {
  hex, unhex, randomHex, validNonce, hmac, hmacHex, same, codeKey,
  pairTranscript, helloBridgeMsg, helloExtMsg, ecdhKeys, ecdhShared, channel,
} from './protocol.js';

const CLIENT_METHODS = new Set(policy.client);
const BRIDGE_METHODS = new Set(policy.bridge);

const DEFAULT_PORT = 47222;
const PROTOCOL = '1.3';

// tabId -> { own: bool, pin: host }. Mirrored to storage.session so a
// restarted worker knows which attachments are its own; cleared when Chrome
// restarts. pin is the site a handed-over tab is bound to (see leftPin).
const controlled = new Map();
const lastRelease = new Map(); // tabId -> reason, shown in the popup
// tabId -> Map of child session id (out-of-process frames, workers) ->
// { targetId, url }: url is the page the child shows, as Chrome last said.
const children = new Map();
let loaded = null;

let ws = null; // the socket being set up or in use
let trustedSock = null; // set once the bridge proved itself on it
let trustedCh = null; // its frame channel
let sendChain = Promise.resolve(); // frames go out in counter order
let link = 'off'; // off | connecting | on | refused | unpaired | untrusted
let linkError = '';
let linkCause = ''; // why the link is untrusted: 'key' (the bridge holds another pairing) or ''
let bridgeBuild = ''; // the build the bridge carries (see build.js)
let okoProfile = ''; // the oko profile this Chrome profile is paired for (oko -p <name>)
let buildNote = ''; // why this extension runs another build and cannot fix it itself
let pingTimer = null;
let pairWaiter = null;
let retryMs = 1000;

const info = () => ({
  version: chrome.runtime.getManifest().version,
  build: BUILD,
  product: 'Chrome/' + ((navigator.userAgent.match(/Chrome\/([\d.]+)/) || [])[1] || '?'),
  userAgent: navigator.userAgent,
});

// installId tells this Chrome profile's copy of the extension from copies in
// other profiles: an unpacked extension has the same id everywhere, and the
// bridge keeps one pairing and one link per install.
async function installId() {
  const { install } = await chrome.storage.local.get('install');
  if (install) return install;
  const id = randomHex(16);
  await chrome.storage.local.set({ install: id });
  return id;
}

async function settings() {
  return chrome.storage.local.get({ key: '', port: DEFAULT_PORT, allowNew: false });
}

async function load() {
  if (!loaded) {
    loaded = (async () => {
      const { tabs = {} } = await chrome.storage.session.get('tabs');
      const targets = await chrome.debugger.getTargets();
      for (const [id, v] of Object.entries(tabs)) {
        const tabId = Number(id);
        const t = targets.find((x) => x.tabId === tabId);
        // Keep only attachments that survived; never re-attach silently.
        if (t && t.attached) controlled.set(tabId, v);
      }
      await save();
      for (const tabId of controlled.keys()) paintTab(tabId);
    })();
  }
  return loaded;
}

async function save() {
  await chrome.storage.session.set({ tabs: Object.fromEntries(controlled) });
}

// The toolbar eye is the link state: open = connected; half-lidded with a red
// "!" = bridge not trusted or pairing refused; closed = off or not paired. A tab
// oko holds shows the filled eye while the link is on. A tab-specific icon
// cannot be unset, so every tab that ever got one is repainted with the link.
const EYE = { on: 'on', refused: 'half', untrusted: 'half' }; // else 'off'
const TITLE = {
  on: 'oko', connecting: 'oko: connecting', off: 'oko: bridge not running',
  unpaired: 'oko: not paired', refused: 'oko: pairing refused', untrusted: 'oko: link closed',
};
const DANGER = '#c8322f';
const eyeIcon = (eye) => ({ 16: `icons/${eye}-16.png`, 32: `icons/${eye}-32.png`, 48: `icons/${eye}-48.png` });
const painted = new Set(); // tabs with a tab-specific icon and title
let paintedLink = '';

function paint() {
  if (link === paintedLink) return;
  paintedLink = link;
  const eye = EYE[link] || 'off';
  chrome.action.setIcon({ path: eyeIcon(eye) }).catch(() => {});
  chrome.action.setBadgeText({ text: eye === 'half' ? '!' : '' }).catch(() => {});
  chrome.action.setBadgeBackgroundColor({ color: DANGER }).catch(() => {});
  chrome.action.setTitle({ title: TITLE[link] || 'oko' }).catch(() => {});
  for (const tabId of painted) paintTab(tabId);
}

function paintTab(tabId) {
  painted.add(tabId);
  const t = controlled.get(tabId);
  if (t && link === 'on') {
    chrome.action.setIcon({ tabId, path: eyeIcon('held') }).catch(() => {});
    const title = t.own ? 'oko opened and controls this tab' : 'oko controls this tab' + (t.pin ? ' while it shows ' + t.pin : '');
    chrome.action.setTitle({ tabId, title }).catch(() => {});
  } else {
    chrome.action.setIcon({ tabId, path: eyeIcon(EYE[link] || 'off') }).catch(() => {});
    chrome.action.setTitle({ tabId, title: TITLE[link] || 'oko' }).catch(() => {});
  }
}

function attachError(e) {
  const m = String(e && e.message || e);
  if (/already attached/i.test(m)) {
    return new Error('DevTools or another debugger is open on this tab. Close DevTools and try again.');
  }
  if (/file/i.test(m) && /access/i.test(m)) {
    return new Error('file:// pages need "Allow access to file URLs" on the oko extension (chrome://extensions).');
  }
  if (/cannot (access|attach)/i.test(m)) {
    return new Error('Chrome does not let extensions drive this page.');
  }
  return new Error(m);
}

// hostOf is the host (with a non-default port) of an http(s) URL, else ''.
// http and https of one host count as the same site.
export function hostOf(url) {
  try {
    const u = new URL(url);
    if (u.protocol === 'http:' || u.protocol === 'https:') return u.host.toLowerCase();
  } catch { /* not a URL */ }
  return '';
}

// leftPin explains why a handed-over tab whose page is now at url is no
// longer oko's to drive, or returns ''. Handing over a tab gives oko that
// site, not every site the browser is logged into: a tab is pinned to the
// host it showed when handed over (a blank tab: to the first site it opens),
// and oko lets go of it once it shows another. A tab oko opened itself (only
// with the popup's opt-in) is not pinned: that opt-in already lets oko open
// any site.
function leftPin(v, url) {
  if (!v || v.own) return '';
  const host = hostOf(url);
  if (!host) return '';
  if (!v.pin) {
    v.pin = host;
    save().catch(() => {});
    return '';
  }
  return host === v.pin ? '' : 'it left ' + v.pin + ' for ' + host;
}

// frameOffPin explains why a frame of a handed-over tab that shows url may
// not be driven, or returns ''. The tab's site binds its frames too: a frame
// of another site (one the page embeds, or one a command put there) would
// give oko that site with the user's cookies for it. A frame whose page is
// not known is refused as well.
function frameOffPin(v, url) {
  if (!v || v.own || !v.pin) return '';
  const host = hostOf(url);
  if (host === v.pin) return '';
  return 'this frame shows ' + (host || 'a page oko cannot place') + '; the tab was handed to oko on ' + v.pin +
    ' and is bound to it, so oko drives only frames of ' + v.pin;
}

// Input sent to a tab's own page lands where Chrome routes it: a click in
// whatever frame is under the point, keys and text in the frame that holds
// focus. A frame of another site there would be driven with the user's
// session for that site, so inputDenied looks first.
const INPUT_METHODS = new Set(['Input.dispatchMouseEvent', 'Input.dispatchKeyEvent', 'Input.insertText']);
// Worlds the focus check makes carry this prefix and a random rest; a
// client may neither make one of that name nor address one by its context
// id (ownWorldDenied): the check must see the DOM as Chrome has it, not as an
// oko command rewrote it.
const PIN_WORLD = 'oko-pin-';
const pinWorlds = new Map(); // tabId -> { loaderId, ctx }: the world the focus check looks from
const ownCtx = new Map(); // tabId -> Set of execution context ids of those worlds

// FOCUS_JS runs in such a world (neither the page's script nor an oko
// command can change what it sees): the element that holds focus, followed
// through open shadow roots and same-origin frames, or null for the page.
const FOCUS_JS = `function () {
  const owner = /^(IFRAME|FRAME|OBJECT|EMBED|FENCEDFRAME)$/;
  let root = document, e = root.activeElement;
  for (;;) {
    if (!e || e === root.body || e === root.documentElement) return null;
    if (e.shadowRoot && e.shadowRoot.activeElement) { e = e.shadowRoot.activeElement; continue; }
    if (!owner.test(e.nodeName)) return e;
    let doc = null;
    try { doc = e.contentDocument; } catch (_) {}
    if (!doc) return e;
    root = doc;
    e = root.activeElement;
  }
}`;

// ownWorldDenied explains why a client command would reach a world the
// focus check made, or returns ''.
function ownWorldDenied(tabId, method, params) {
  if (method === 'Page.createIsolatedWorld' && String(params.worldName || '').startsWith(PIN_WORLD)) {
    return 'that world name is oko\'s own';
  }
  const ids = ownCtx.get(tabId);
  if (!ids) return '';
  for (const k of ['contextId', 'executionContextId']) {
    if (params[k] !== undefined && ids.has(Number(params[k]))) return 'that execution context is oko\'s own';
  }
  return '';
}

function findFrame(tree, id) {
  if (!tree) return null;
  if (tree.frame.id === id) return tree.frame;
  for (const c of tree.childFrames || []) {
    const f = findFrame(c, id);
    if (f) return f;
  }
  return null;
}

// framesIn lists the ids of the frames whose owner elements are in node's
// subtree, closed shadow trees included (DOM.describeNode pierces them).
function framesIn(node, out = []) {
  if (!node) return out;
  if (node.frameId && node.nodeName && OWNER.test(node.nodeName)) out.push(node.frameId);
  for (const c of node.children || []) framesIn(c, out);
  for (const c of node.shadowRoots || []) framesIn(c, out);
  if (node.contentDocument) framesIn(node.contentDocument, out);
  return out;
}

async function inputDenied(tabId, method, params, v) {
  if (!v || v.own || !v.pin) return '';
  const mouse = method === 'Input.dispatchMouseEvent';
  if (mouse && params.type === 'mouseMoved') return '';
  const send = (meth, p) => chrome.debugger.sendCommand({ tabId }, meth, p);
  const what = mouse ? 'this point is over' : 'keyboard focus is in';
  const bound = ' the tab was handed to oko on ' + v.pin + ' and is bound to it, so oko does not click or type into frames of other sites';
  try {
    const { frameTree } = await send('Page.getFrameTree', {});
    let frames = [];
    if (mouse) {
      // Chrome's own hit test: no script is asked, and it sees through
      // shadow roots (closed ones too) into frames of the page's process.
      let loc = null;
      try {
        loc = await send('DOM.getNodeForLocation', { x: Math.round(Number(params.x) || 0), y: Math.round(Number(params.y) || 0), includeUserAgentShadowDOM: true });
      } catch (e) {
        if (!/no node/i.test(String(e && e.message || e))) throw e;
      }
      if (loc) {
        const { node } = await send('DOM.describeNode', { backendNodeId: loc.backendNodeId, depth: 0 });
        frames = [node.frameId && OWNER.test(node.nodeName) ? node.frameId : loc.frameId];
      }
    } else {
      frames = await focusFrames(tabId, frameTree);
    }
    for (const id of frames) {
      const f = findFrame(frameTree, id);
      if (f) {
        const host = hostOf(f.url || '');
        if (!host || host === v.pin) continue;
        return what + ' a frame of ' + host + ';' + bound;
      }
      // Not in this page's frame tree: an out-of-process frame, which is
      // always another site.
      let host = '';
      for (const c of children.get(tabId)?.values() || []) if (c.targetId === id) host = hostOf(c.url);
      return what + ' a frame of ' + (host || 'another site') + ';' + bound;
    }
    return '';
  } catch (e) {
    return 'oko could not tell which frame ' + (mouse ? 'this point is over' : 'holds keyboard focus') +
      ' (' + String(e && e.message || e) + '), so it does not send this input to a tab bound to ' + v.pin;
  }
}

const OWNER = /^(IFRAME|FRAME|OBJECT|EMBED|FENCEDFRAME|PORTAL)$/;

// focusFrames lists the frames keyboard input could go to: the frame whose
// owner holds focus, or every frame in a closed shadow tree that does.
async function focusFrames(tabId, frameTree) {
  const send = (meth, p) => chrome.debugger.sendCommand({ tabId }, meth, p);
  const top = frameTree.frame;
  let w = pinWorlds.get(tabId);
  let res;
  for (let i = 0; i < 2; i++) {
    if (!w || w.loaderId !== top.loaderId) {
      const { executionContextId } = await send('Page.createIsolatedWorld', { frameId: top.id, worldName: PIN_WORLD + randomHex(8) });
      if (!ownCtx.has(tabId)) ownCtx.set(tabId, new Set());
      ownCtx.get(tabId).add(executionContextId);
      w = { loaderId: top.loaderId, ctx: executionContextId };
      pinWorlds.set(tabId, w);
    }
    try {
      res = await send('Runtime.evaluate', { expression: '(' + FOCUS_JS + ')()', contextId: w.ctx, objectGroup: PIN_WORLD });
      break;
    } catch (e) {
      if (i) throw e;
      w = null; // the world went away with its document: make a new one
    }
  }
  try {
    if (res.exceptionDetails) throw new Error('focus check failed');
    const oid = res.result && res.result.objectId;
    const frames = [];
    if (oid) {
      const { node } = await send('DOM.describeNode', { objectId: oid, depth: 1, pierce: true });
      if (node.frameId && OWNER.test(node.nodeName)) {
        frames.push(node.frameId);
      } else {
        // A closed shadow tree hides where in it the click or focus goes:
        // every frame in it counts.
        for (const r of node.shadowRoots || []) {
          if (r.shadowRootType !== 'closed') continue;
          const inner = await send('DOM.describeNode', { backendNodeId: r.backendNodeId, depth: -1, pierce: true });
          framesIn(inner.node, frames);
        }
      }
    }
    return frames;
  } finally {
    try { await send('Runtime.releaseObjectGroup', { objectGroup: PIN_WORLD }); } catch { /* */ }
  }
}

// navigateDenied explains why a tab may not be sent to url, or returns ''.
function navigateDenied(v, url) {
  const host = hostOf(url);
  if (!v || v.own || !v.pin || !host || host === v.pin) return '';
  return 'this tab was handed to oko on ' + v.pin + ' and is bound to it; hand over a tab on ' + host +
    ' (or let oko open its own tabs) to drive that site';
}

export async function giveTab(tabId, own = false) {
  await load();
  if (controlled.has(tabId)) return;
  const tab = await chrome.tabs.get(tabId);
  const why = restricted(tab.url || tab.pendingUrl || '');
  if (why) throw new Error(why);
  try {
    await chrome.debugger.attach({ tabId }, PROTOCOL);
  } catch (e) {
    throw attachError(e);
  }
  controlled.set(tabId, { own, pin: own ? '' : hostOf(tab.url || tab.pendingUrl || '') });
  lastRelease.delete(tabId);
  await save();
  paintTab(tabId);
  pushTabs();
}

export async function releaseTab(tabId, reason = 'taken back in the popup') {
  await load();
  await letGo(tabId, reason);
}

// letGo stops holding tabId before it returns (nothing awaits before the
// maps change, so no later event or command of the tab gets through), then
// detaches. Callers have load()ed.
function letGo(tabId, reason) {
  if (!controlled.has(tabId)) return Promise.resolve();
  controlled.delete(tabId);
  children.delete(tabId);
  pinWorlds.delete(tabId);
  ownCtx.delete(tabId);
  lastRelease.set(tabId, reason);
  return detachTab(tabId);
}

async function detachTab(tabId) {
  // Detach first: a failed storage write must not leave the debugger on a tab
  // oko no longer tracks. A stale stored entry is harmless, since load() keeps
  // only tabs that are still attached.
  try { await chrome.debugger.detach({ tabId }); } catch { /* already gone */ }
  paintTab(tabId);
  pushTabs();
  try { await save(); } catch { /* see above */ }
}

// releaseAll lets go of every tab, each on its own: one failure does not keep
// the rest held.
export async function releaseAll(reason = 'taken back with "Take all back"') {
  await load();
  await Promise.allSettled([...controlled.keys()].map((tabId) => releaseTab(tabId, reason)));
}

export async function setAllowNew(on) {
  await chrome.storage.local.set({ allowNew: !!on });
  pushTabs();
}

export async function setPort(port) {
  await chrome.storage.local.set({ port: Number(port) || DEFAULT_PORT });
}

async function targetIds() {
  const map = new Map();
  for (const t of await chrome.debugger.getTargets()) if (t.tabId !== undefined) map.set(t.tabId, t.id);
  return map;
}

async function tabList() {
  await load();
  const ids = await targetIds();
  const out = [];
  for (const [tabId, v] of controlled) {
    try {
      const t = await chrome.tabs.get(tabId);
      out.push({ tabId, targetId: ids.get(tabId) || '', url: t.url || t.pendingUrl || '', title: t.title || '', own: !!v.own, pin: v.own ? '' : v.pin || '' });
    } catch { /* closing */ }
  }
  return out;
}

let pushTimer = null;
function pushTabs() {
  clearTimeout(pushTimer);
  pushTimer = setTimeout(async () => {
    if (link !== 'on') return;
    const { allowNew } = await settings();
    send({ ev: 'tabs', tabs: await tabList(), allowNew });
  }, 50);
}

function send(msg) {
  const sock = trustedSock;
  if (!sock || sock.readyState !== WebSocket.OPEN) return;
  const frame = trustedCh.seal(JSON.stringify(msg));
  sendChain = sendChain.then(() => frame).then((f) => {
    if (sock.readyState === WebSocket.OPEN) sock.send(f);
  }).catch(() => { /* socket gone */ });
}

// KEY_RETRY_MS: after the bridge could not prove this profile's pairing, or
// refused it as not paired, the 30 s alarm tries again this rarely: neither
// goes away by retrying. Opening the popup or pairing again tries at once.
const KEY_RETRY_MS = 10 * 60 * 1000;

async function connect(force = false) {
  if (ws && (ws.readyState === WebSocket.CONNECTING || ws.readyState === WebSocket.OPEN)) return;
  const { key, port } = await settings();
  if (!key) {
    link = 'unpaired';
    paint();
    return;
  }
  if (!force) {
    // Kept in storage.session: the worker stops when idle and forgets.
    const { hold } = await chrome.storage.session.get('hold');
    if (hold && hold.key === key && Date.now() - hold.at < KEY_RETRY_MS) {
      link = hold.link;
      linkCause = hold.cause;
      linkError = hold.why;
      paint();
      return;
    }
  }
  open(port, 'hello');
}

// settled waits until a connection being set up is on or refused, so the
// popup shows how it ended instead of "connecting…".
async function settled(ms) {
  for (const end = Date.now() + ms; link === 'connecting' && Date.now() < end;) {
    await new Promise((ok) => setTimeout(ok, 50));
  }
}

async function diskBuild() {
  try {
    const t = await (await fetch(chrome.runtime.getURL('build.js'), { cache: 'no-store' })).text();
    return (t.match(/BUILD = '([^']*)'/) || [])[1] || '';
  } catch {
    return '';
  }
}

// RELOAD_GUARD_MS: a reload for one build is tried once in this window, so a
// reload that does not take cannot loop.
const RELOAD_GUARD_MS = 10 * 60 * 1000;

// checkBuild runs when the bridge, after the handshake, names the build of
// the extension files oko carries. Chrome never re-reads an unpacked folder
// by itself: when the folder already holds that build and this worker runs
// another, the extension reloads itself from it.
async function checkBuild(want, dir) {
  bridgeBuild = want || '';
  buildNote = '';
  if (!want || want === BUILD || BUILD === 'source') return; // 'source': loaded from a checkout
  if (await diskBuild() !== want) {
    buildNote = 'This oko extension is older than oko and is loaded from a folder oko does not keep up to date. '
      + 'Remove it at chrome://extensions and load ' + (dir || "the folder 'oko ext path' prints") + ' instead.';
    return;
  }
  const { reloadedFor } = await chrome.storage.local.get('reloadedFor');
  if (reloadedFor && reloadedFor.build === want && Date.now() - reloadedFor.at < RELOAD_GUARD_MS) {
    buildNote = 'This oko extension is older than oko and did not update itself. Reload it once at chrome://extensions (the round arrow on oko).';
    return;
  }
  await chrome.storage.local.set({ reloadedFor: { build: want, at: Date.now() } });
  chrome.runtime.reload();
}

// A closed link lets go of every tab: after a failed security check oko holds
// nothing until the user gives a tab again.
const DROP_REASON = 'the link failed a security check';
let dropped = 0; // tabs the last closed link let go of
let drops = 0; // closed links so far; a tab op started before one must not hold a tab after it

async function dropAll() {
  drops++;
  await load();
  dropped = controlled.size;
  await releaseAll(DROP_REASON);
}

// distrust drops a socket whose peer failed to prove itself; nothing was sent
// to it but nonces and public keys.
function distrust(sock, reason, cause = '') {
  if (ws === sock) ws = null;
  link = 'untrusted';
  linkCause = cause;
  paint();
  linkError = reason;
  try { sock.close(); } catch { /* */ }
  pairWaiter?.reject(new Error(reason));
  pairWaiter = null;
  dropAll().catch(() => { /* tabs already gone */ });
}

function trust(sock, ch) {
  trustedSock = sock;
  trustedCh = ch;
  link = 'on';
  linkCause = '';
  paint();
  linkError = '';
  retryMs = 1000;
  chrome.storage.session.remove('hold').catch(() => {});
  clearInterval(pingTimer);
  // Websocket traffic keeps the service worker alive.
  pingTimer = setInterval(() => send({ type: 'ping' }), 20000);
  pushTabs();
  pairWaiter?.resolve();
  pairWaiter = null;
}

// handshake handles one message before the bridge is trusted.
async function handshake(sock, st, m) {
  const untrusted = (why) => distrust(sock, 'bridge not trusted: ' + why);
  switch (m.type) {
    case 'challenge': {
      if (st.mode !== 'hello' || st.proved || !validNonce(m.nonce)) return untrusted('unexpected challenge');
      const { key } = await settings();
      if (!same(await hmacHex(unhex(key), helloBridgeMsg(st.nonce, m.nonce)), m.proof)) {
        const why = 'bridge not trusted: it holds another pairing than this Chrome profile '
          + '(oko was paired again, perhaps from another Chrome profile; or another program answers on the port)';
        await chrome.storage.session.set({ hold: { key, at: Date.now(), why, link: 'untrusted', cause: 'key' } });
        return distrust(sock, why, 'key');
      }
      st.proved = true;
      st.ch = await channel(unhex(key), st.nonce, m.nonce);
      sock.send(JSON.stringify({ type: 'auth', proof: await hmacHex(unhex(key), helloExtMsg(st.nonce, m.nonce)) }));
      return;
    }
    case 'welcome':
      if (st.mode !== 'hello' || !st.proved) return untrusted('it skipped the proof');
      return trust(sock, st.ch);
    case 'pair-challenge': {
      if (st.mode !== 'pair' || st.proved || !validNonce(m.nonce) || !/^[0-9a-f]{130}$/.test(m.pub || '')) {
        return untrusted('unexpected pairing answer');
      }
      const tr = pairTranscript(st.pub, m.pub, st.nonce, m.nonce);
      const ck = await codeKey(st.code, m.nonce);
      if (!same(await hmacHex(ck, 'bridge|' + tr), m.proof)) {
        return untrusted('it did not prove the pairing code (check the code; is \'oko ext pair\' the one on this port?)');
      }
      const shared = await ecdhShared(st.kp, m.pub);
      st.key = hex(await hmac(shared, 'oko-key|' + tr));
      st.ch = await channel(unhex(st.key), st.nonce, m.nonce);
      st.proved = true;
      sock.send(JSON.stringify({ type: 'pair-confirm', proof: await hmacHex(ck, 'ext|' + tr) }));
      return;
    }
    case 'paired':
      if (st.mode !== 'pair' || !st.proved) return untrusted('it skipped the proof');
      await chrome.storage.local.set({ key: st.key });
      await chrome.storage.local.remove('token');
      return trust(sock, st.ch);
    case 'refused':
      if (ws === sock) ws = null;
      link = 'refused';
      linkCause = '';
      paint();
      linkError = m.reason || 'refused';
      if (st.mode === 'hello') {
        const { key } = await settings();
        await chrome.storage.session.set({ hold: { key, at: Date.now(), why: linkError, link: 'refused', cause: '' } });
      }
      try { sock.close(); } catch { /* */ }
      pairWaiter?.reject(new Error(linkError));
      pairWaiter = null;
      return;
  }
  return untrusted('unexpected message before authentication');
}

function open(port, mode, code = '') {
  link = 'connecting';
  paint();
  const sock = new WebSocket(`ws://127.0.0.1:${port}/ext`);
  ws = sock;
  const st = { mode, code, nonce: randomHex(16), proved: false };
  let queue = Promise.resolve();
  sock.onopen = async () => {
    const install = await installId();
    if (mode === 'pair') {
      const { kp, pub } = await ecdhKeys();
      st.kp = kp;
      st.pub = pub;
      sock.send(JSON.stringify({ type: 'pair', pub, nonce: st.nonce, install, ...info() }));
    } else {
      sock.send(JSON.stringify({ type: 'hello', nonce: st.nonce, install, ...info() }));
    }
  };
  sock.onmessage = (ev) => {
    // Handle messages one at a time, in order.
    queue = queue.then(async () => {
      if (ws !== sock && trustedSock !== sock) return;
      let m;
      if (trustedSock !== sock) {
        try { m = JSON.parse(ev.data); } catch { return; }
        try { await handshake(sock, st, m); } catch (e) { distrust(sock, 'bridge not trusted: ' + (e.message || e)); }
        return;
      }
      // A forged, altered, replayed or reordered frame ends the session.
      try {
        m = JSON.parse(await st.ch.open(ev.data));
      } catch (e) {
        trustedSock = null;
        clearInterval(pingTimer);
        return distrust(sock, 'bridge not trusted: ' + (e.message || e));
      }
      if (m.type === 'build') {
        okoProfile = m.profile || '';
        chrome.storage.local.set({ okoProfile }).catch(() => {});
        return checkBuild(m.build, m.dir);
      }
      if (m.type === 'refused') {
        link = 'refused';
        paint();
        linkError = m.reason || 'refused';
        try { sock.close(); } catch { /* */ }
        return;
      }
      if (m.op) reply(m);
    });
  };
  sock.onclose = () => {
    if (trustedSock === sock) {
      trustedSock = null;
      clearInterval(pingTimer);
    }
    // A socket replaced by a newer one (re-pairing) has nothing to say.
    if (ws !== sock) return;
    ws = null;
    clearInterval(pingTimer);
    if (link === 'refused' || link === 'untrusted') return;
    link = 'off';
    paint();
    if (pairWaiter) pairWaiter.reject(new Error(`no oko bridge on 127.0.0.1:${port}: run 'oko ext pair' first`));
    pairWaiter = null;
    // While a tab is held the worker stays alive: come back quickly when
    // the bridge restarts. Otherwise the 30 s alarm reconnects.
    if (controlled.size > 0) {
      setTimeout(connect, retryMs);
      retryMs = Math.min(retryMs * 2, 5000);
    }
  };
}

export async function pair(code, port) {
  if (port) await setPort(port);
  const s = await settings();
  if (ws) { try { ws.close(); } catch { /* */ } ws = null; }
  if (trustedSock) { try { trustedSock.close(); } catch { /* */ } trustedSock = null; }
  const done = new Promise((resolve, reject) => { pairWaiter = { resolve, reject }; });
  open(s.port, 'pair', code);
  return done;
}

function cdpError(e) {
  const m = String(e && e.message || e);
  try {
    const j = JSON.parse(m);
    if (j && j.message) return { code: j.code || -32000, message: j.message };
  } catch { /* plain text */ }
  return { code: -32000, message: m };
}

async function reply(m) {
  try {
    send({ id: m.id, result: await op(m) ?? {} });
  } catch (e) {
    send({ id: m.id, error: cdpError(e) });
  }
}

// denied explains why the bridge may not run method on a tab, or returns ''.
// The bridge applies the same policy; this is the extension's own check.
function denied(tabId, sessionId, method, params, v) {
  if (!sessionId) {
    const own = ownWorldDenied(tabId, method, params);
    if (own) return own;
  }
  if (sessionId) {
    const f = children.get(tabId)?.get(sessionId);
    if (!f) return 'not a frame of this tab';
    const off = frameOffPin(v, f.url);
    if (off) return off;
  }
  if (BRIDGE_METHODS.has(method)) {
    if (method === 'Target.setAutoAttach') {
      const keys = Object.keys(params).sort().join(',');
      if (keys !== 'autoAttach,flatten,waitForDebuggerOnStart' || params.autoAttach !== true || params.flatten !== true || params.waitForDebuggerOnStart !== false) {
        return 'Target.setAutoAttach: only plain frame auto-attach';
      }
    }
    return '';
  }
  if (!CLIENT_METHODS.has(method)) return method + ': not allowed through the oko extension';
  if (method === 'Page.navigate') {
    const url = String(params.url || '');
    if (restricted(url)) return restricted(url);
    if (url !== 'about:blank' && !/^https?:\/\//i.test(url)) return 'only http(s) and about:blank can be opened through the extension';
    const off = navigateDenied(v, url);
    if (off) return off;
  }
  return '';
}

async function op(m) {
  await load();
  const mine = (tabId) => {
    if (!controlled.has(tabId)) throw new Error('tab is not handed to oko (any more)');
  };
  switch (m.op) {
    case 'cdp': {
      mine(m.tabId);
      // The page may have moved on since the last command (a link, a
      // redirect, script): check the site it shows now, not the one it was
      // handed over on.
      const v = controlled.get(m.tabId);
      const now = await chrome.tabs.get(m.tabId);
      const left = leftPin(v, now.url || '');
      if (left) {
        await releaseTab(m.tabId, left);
        throw new Error('oko let go of this tab: ' + left + '. Hand it over again to drive that site');
      }
      // Let go of while the page was looked up (see letGo).
      if (controlled.get(m.tabId) !== v) throw new Error('tab is not handed to oko (any more)');
      const why = denied(m.tabId, m.sessionId, m.method, m.params || {}, v);
      if (why) throw new Error(why);
      if (!m.sessionId && INPUT_METHODS.has(m.method)) {
        const off = await inputDenied(m.tabId, m.method, m.params || {}, v);
        if (off) throw new Error(off);
        if (controlled.get(m.tabId) !== v) throw new Error('tab is not handed to oko (any more)');
      }
      const target = m.sessionId ? { tabId: m.tabId, sessionId: m.sessionId } : { tabId: m.tabId };
      return chrome.debugger.sendCommand(target, m.method, m.params || {});
    }
    case 'createTab': {
      const gen = drops;
      const { allowNew } = await settings();
      if (!allowNew) throw new Error('oko may not open tabs: enable it in the oko popup');
      const url = m.url || 'about:blank';
      const why = restricted(url);
      if (why) throw new Error(why);
      let tab;
      if (m.newWindow) {
        const win = await chrome.windows.create({ url, focused: false, type: 'normal' });
        tab = win.tabs[0];
      } else {
        tab = await chrome.tabs.create({ url, active: !m.background });
      }
      try {
        const group = await chrome.tabs.group({ tabIds: [tab.id], createProperties: { windowId: tab.windowId } });
        await chrome.tabGroups.update(group, { title: 'oko', color: 'orange' });
      } catch { /* groups are cosmetic */ }
      await giveTab(tab.id, true);
      if (drops !== gen) {
        // The link closed while the tab was opening: oko holds nothing now.
        await releaseTab(tab.id, DROP_REASON);
        throw new Error('the link closed while the tab was opening');
      }
      const t = (await tabList()).find((x) => x.tabId === tab.id);
      return t;
    }
    case 'closeTab':
      mine(m.tabId);
      await chrome.tabs.remove(m.tabId);
      return {};
    case 'activateTab': {
      mine(m.tabId);
      const t = await chrome.tabs.update(m.tabId, { active: true });
      await chrome.windows.update(t.windowId, { focused: true });
      return {};
    }
    case 'releaseAll':
      await releaseAll('released by oko');
      return {};
  }
  throw new Error('unknown op ' + m.op);
}

export async function state() {
  await load();
  const s = await settings();
  return {
    link, linkError, linkCause, paired: !!s.key, port: s.port, allowNew: s.allowNew,
    build: BUILD, bridgeBuild, buildNote,
    profile: okoProfile || (await chrome.storage.local.get('okoProfile')).okoProfile || '',
    tabs: await tabList(),
    released: Object.fromEntries(lastRelease), dropped,
  };
}

chrome.debugger.onEvent.addListener((source, method, params) => {
  if (source.tabId === undefined || !controlled.has(source.tabId)) return;
  const tabId = source.tabId;
  const top = method === 'Page.frameNavigated' && params?.frame && !params.frame.parentId;
  if (!source.sessionId) {
    if (method === 'Target.attachedToTarget' && params?.sessionId) {
      if (!children.has(tabId)) children.set(tabId, new Map());
      children.get(tabId).set(params.sessionId, { targetId: params.targetInfo?.targetId || '', url: params.targetInfo?.url || '' });
    } else if (method === 'Target.detachedFromTarget' && params?.sessionId) {
      children.get(tabId)?.delete(params.sessionId);
    } else if (method === 'Target.targetInfoChanged' && params?.targetInfo?.targetId) {
      for (const f of children.get(tabId)?.values() || []) {
        if (f.targetId === params.targetInfo.targetId) f.url = params.targetInfo.url || '';
      }
    } else if (top) {
      // The tab's page moved to another site: let go of it now, before this
      // event or any after it reaches oko (tabs.onUpdated comes later).
      const left = leftPin(controlled.get(tabId), params.frame.url || '');
      if (left) {
        letGo(tabId, left);
        return;
      }
    }
  } else if (top) {
    const f = children.get(tabId)?.get(source.sessionId);
    if (f) f.url = params.frame.url || '';
  }
  const clean = scrubEvent(method, params || {});
  if (!clean) return;
  send({ ev: 'cdp', tabId, sessionId: source.sessionId || '', method, params: clean });
});

chrome.debugger.onDetach.addListener((source, reason) => {
  const tabId = source.tabId;
  if (tabId === undefined || !controlled.has(tabId)) return;
  controlled.delete(tabId);
  children.delete(tabId);
  lastRelease.set(tabId, reason === 'canceled_by_user' ? 'debugging cancelled in Chrome’s bar' : reason);
  save();
  paintTab(tabId);
  pushTabs();
});

chrome.tabs.onRemoved.addListener((tabId) => {
  painted.delete(tabId);
  if (!controlled.has(tabId)) return;
  controlled.delete(tabId);
  children.delete(tabId);
  save();
  pushTabs();
});

chrome.tabs.onUpdated.addListener((tabId, change) => {
  if (!controlled.has(tabId)) return;
  if (change.url && restricted(change.url)) {
    releaseTab(tabId, 'navigated to a page oko may not drive');
    return;
  }
  const left = change.url ? leftPin(controlled.get(tabId), change.url) : '';
  if (left) {
    releaseTab(tabId, left);
    return;
  }
  if (change.url || change.title || change.status === 'complete') {
    paintTab(tabId);
    pushTabs();
  }
});

chrome.runtime.onMessage.addListener((msg, _sender, respond) => {
  (async () => {
    switch (msg.cmd) {
      case 'state': return state();
      case 'give': await giveTab(msg.tabId); return state();
      case 'release': await releaseTab(msg.tabId); return state();
      case 'releaseAll': await releaseAll(); return state();
      case 'allowNew': await setAllowNew(msg.on); return state();
      case 'pair': await pair(msg.code, msg.port); return state();
      case 'connect': await connect(true); await settled(3000); return state();
    }
    throw new Error('unknown command');
  })().then((v) => respond({ ok: true, state: v }), (e) => respond({ ok: false, error: String(e.message || e) }));
  return true;
});

paint();
chrome.alarms.create('oko-connect', { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener((a) => { if (a.name === 'oko-connect') connect(); });
chrome.runtime.onStartup.addListener(() => connect());
chrome.runtime.onInstalled.addListener(() => connect());

// For the e2e harness (a throwaway Chrome evaluates in this worker).
globalThis.oko = { giveTab, releaseTab, releaseAll, setAllowNew, setPort, pair, state, connect, _op: op, _channel: channel, _dropAll: dropAll, _build: BUILD };

load().then(connect);
