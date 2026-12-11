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

// tabId -> { own: bool, pin: host, used: ms }. Mirrored to storage.session so
// a restarted worker knows which attachments are its own; cleared when Chrome
// restarts. pin is the site a handed-over tab is bound to (see leftPin); used
// is when oko last drove the tab (see closeIdle).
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
        if (t && t.attached) controlled.set(tabId, { ...v, used: v.used || Date.now() });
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

// Input sent to a tab's page lands where Chrome routes it: a click in
// whatever frame is under the point, keys and text in the frame that holds
// focus. A frame of another site there would be driven with the user's
// session for that site, and a raw event names only a point, so whatever
// checked the point beforehand could be led astray (a scrolled page, a
// rewritten DOM getter). So a tab the user handed over takes no raw Input.*
// from oko at all. oko's own click, hover, type, fill and press come as Oko.*
// methods instead (okoInput): they name an element, the extension finds it in
// the tab's top document from an isolated world of its own, refuses one
// inside any frame, and sends the input itself, a click only at a point that
// Chrome's hit test and the world both place on that element.
// Tabs oko opened itself (the popup's opt-in) are not bound and take raw
// input as before.
const OKO_METHODS = new Set(['Oko.bound', 'Oko.click', 'Oko.hover', 'Oko.insertText', 'Oko.key']);
// Worlds the check makes carry this prefix and a random rest. Nothing an oko
// command sends may reach one (ownWorldDenied), and their events never
// reach oko (ownWorldEvent): the check must see the DOM as Chrome has it, not
// as an oko command rewrote it.
const PIN_WORLD = 'oko-pin-';
const pinWorlds = new Map(); // tabId -> { loaderId, ctx }: the world the check looks from
const ownCtx = new Map(); // tabId -> Set of execution context ids of those worlds
const ownUnique = new Map(); // tabId -> Set of their unique context ids
const OWNER = /^(IFRAME|FRAME|OBJECT|EMBED|FENCEDFRAME|PORTAL)$/i; // nodeName is lower case in XHTML

function ownSet(map, tabId) {
  if (!map.has(tabId)) map.set(tabId, new Set());
  return map.get(tabId);
}

// PIN_LIB is shared by the functions that run in the check's world: owner
// (an element whose content is a frame), up (the shadow-including parent),
// within (n is t or inside it, shadow trees included), placed (why t is not
// an element of the top document itself, or '') and verdict (why a click at
// x, y would not reach t, or ''; open shadow roots under the point are
// followed down, closed ones are left to Chrome's own hit test).
const PIN_LIB = `
  const owner = ${OWNER};
  const up = (n) => n.parentNode || n.host || null;
  const within = (t, n) => { for (; n; n = up(n)) if (n === t) return true; return false; };
  const placed = (t) => {
    if (!t || t.nodeType !== 1 || !t.isConnected) return 'gone';
    for (let r = t.getRootNode(); r !== document; r = r.host.getRootNode()) if (!r || !r.host) return 'frame';
    return owner.test(t.nodeName) ? 'owner' : '';
  };
  const verdict = (t, x, y) => {
    let hit = t.getRootNode().elementFromPoint(x, y);
    if (!hit) return 'outside';
    for (let i = 0; i < 64 && hit.shadowRoot; i++) {
      const h = hit.shadowRoot.elementFromPoint(x, y);
      if (!h || h === hit) break;
      hit = h;
    }
    return owner.test(hit.nodeName) ? 'over-frame' : within(t, hit) ? '' : 'covered';
  };`;

// POINT_JS (on the target element, in the check's world): the integer
// viewport point a click goes to (the middle of its visible part, or the
// given fractions of its box), or why there is none.
const POINT_JS = `function (fx, fy) {${PIN_LIB}
  const why = placed(this);
  if (why) return why;
  const vw = document.documentElement.clientWidth || innerWidth, vh = document.documentElement.clientHeight || innerHeight;
  let x = -1, y = -1;
  if (typeof fx === 'number' && typeof fy === 'number') {
    const b = this.getBoundingClientRect();
    x = Math.floor(b.left + b.width * fx);
    y = Math.floor(b.top + b.height * fy);
  } else {
    for (const r of this.getClientRects()) {
      const l = Math.max(r.left, 0), t = Math.max(r.top, 0), rr = Math.min(r.right, vw), b = Math.min(r.bottom, vh);
      if (rr - l >= 1 && b - t >= 1) { x = Math.floor((l + rr) / 2); y = Math.floor((t + b) / 2); break; }
    }
  }
  if (!(x >= 0 && y >= 0 && x < vw && y < vh)) return 'outside';
  return [x, y];
}`;

// AT_JS (on the target element, in the check's world): why a click at x, y
// would not reach it, or ''.
const AT_JS = `function (x, y) {${PIN_LIB}
  return placed(this) || verdict(this, x, y);
}`;

// HIT_JS (on the node Chrome's hit test found, in the check's world): why a
// click there does not reach target t, or ''.
const HIT_JS = `function (t) {${PIN_LIB}
  if (owner.test(this.nodeName)) return 'over-frame';
  return within(t, this) ? '' : 'covered';
}`;

// FOCUS_JS (in the check's world): the element holding keyboard focus,
// followed through shadow roots (closed ones on the way to t too), or null
// for the page itself; a string says why keys may not be sent. With t, focus
// must be on t or inside it.
const FOCUS_JS = `function (t) {${PIN_LIB}
  if (t) {
    const why = placed(t);
    if (why) return why;
  }
  const rootOf = (host) => {
    for (let r = t ? t.getRootNode() : document; r !== document; r = r.host.getRootNode()) if (r.host === host) return r;
    return null;
  };
  let e = document.activeElement;
  for (;;) {
    if (!e || e === document.body || e === document.documentElement) { e = null; break; }
    if (owner.test(e.nodeName)) return 'focus-frame';
    const sr = e.shadowRoot || rootOf(e);
    if (sr && sr.activeElement) { e = sr.activeElement; continue; }
    break;
  }
  if (t && !(e && within(t, e))) return 'not-focused';
  return e;
}`;

const WHY = {
  gone: 'the element is no longer on the page',
  frame: 'the element is inside a frame',
  owner: 'the element is a frame',
  outside: 'no part of the element is in the viewport',
  'over-frame': 'the element\'s click point is over a frame',
  covered: 'the element is covered at its click point',
  'focus-frame': 'keyboard focus is in a frame',
  'not-focused': 'the element does not hold keyboard focus',
};

// ownWorldDenied explains why a client command would reach a world the
// check made, or returns ''.
function ownWorldDenied(tabId, params, v) {
  const mine = 'that is oko\'s own world (it checks input there); oko commands may not reach it';
  for (const k of ['worldName', 'objectGroup']) {
    if (String(params[k] || '').startsWith(PIN_WORLD)) return mine;
  }
  if (params.uniqueContextId !== undefined && ((v && !v.own) || ownUnique.get(tabId)?.has(String(params.uniqueContextId)))) {
    return 'uniqueContextId is not relayed to a tab handed over to oko; use contextId';
  }
  const ids = ownCtx.get(tabId);
  for (const k of ['contextId', 'executionContextId']) {
    if (params[k] !== undefined && ids?.has(Number(params[k]))) return mine;
  }
  // A remote object id names the context it lives in: <isolate>.<context>.<n>.
  let bad = '';
  const scan = (o, depth) => {
    if (bad || !o || typeof o !== 'object' || depth > 4) return;
    for (const [k, x] of Object.entries(o)) {
      if (/objectId$/i.test(k) && x !== undefined) {
        const m = /^-?\d+\.(-?\d+)\.-?\d+$/.exec(String(x));
        if (!m) bad = 'oko cannot tell which world object id ' + JSON.stringify(String(x).slice(0, 40)) + ' belongs to';
        else if (ids?.has(Number(m[1]))) bad = mine;
      } else scan(x, depth + 1);
    }
  };
  scan(params, 0);
  return bad;
}

// ownWorldEvent reports whether a tab event is about a world the check made:
// such events never reach oko (they would name the world and its ids).
function ownWorldEvent(tabId, method, params) {
  if (!method.startsWith('Runtime.') || !params) return false;
  if (method === 'Runtime.executionContextCreated') {
    const c = params.context || {};
    if (String(c.name || '').startsWith(PIN_WORLD) || ownCtx.get(tabId)?.has(c.id)) {
      ownSet(ownCtx, tabId).add(c.id);
      if (c.uniqueId) ownSet(ownUnique, tabId).add(String(c.uniqueId));
      return true;
    }
    return false;
  }
  const id = params.executionContextId ?? params.exceptionDetails?.executionContextId;
  return id !== undefined && !!ownCtx.get(tabId)?.has(id);
}

// pinWorld is the check's world in the tab's top document, made anew for each
// document (and when fresh is set), under a random name.
async function pinWorld(tabId, top, fresh) {
  let w = pinWorlds.get(tabId);
  if (fresh || !w || w.loaderId !== top.loaderId) {
    const { executionContextId } = await chrome.debugger.sendCommand({ tabId }, 'Page.createIsolatedWorld',
      { frameId: top.id, worldName: PIN_WORLD + randomHex(8), grantUniveralAccess: false });
    ownSet(ownCtx, tabId).add(executionContextId);
    w = { loaderId: top.loaderId, ctx: executionContextId };
    pinWorlds.set(tabId, w);
  }
  return w.ctx;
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

const KEY_PARAMS = ['type', 'modifiers', 'timestamp', 'text', 'unmodifiedText', 'keyIdentifier', 'code', 'key',
  'windowsVirtualKeyCode', 'nativeVirtualKeyCode', 'autoRepeat', 'isKeypad', 'isSystemKey', 'location', 'commands'];
const BUTTONS = { left: 1, right: 2, middle: 4 };

// okoInput runs one of the Oko.* methods on tabId's page (see OKO_METHODS).
// Oko.click and Oko.hover take {backendNodeId, button, clickCount, at: [fx,
// fy]}; Oko.insertText {text, backendNodeId?}; Oko.key the parameters of
// Input.dispatchKeyEvent and backendNodeId?. With a backendNodeId, keys and
// text go only while that element holds focus; without, only while no frame
// does.
async function okoInput(tabId, method, params, v) {
  if (method === 'Oko.bound') return { bound: !v.own, pin: v.pin || '' };
  const send = (meth, p) => chrome.debugger.sendCommand({ tabId }, meth, p);
  const site = v.own ? 'oko' : v.pin ? 'the tab was handed to oko on ' + v.pin + ' and is bound to it' : 'the tab was handed to oko';
  const refusal = (why) => new Error(why + '; ' + site + ', so oko clicks and types only into the page itself, not into any frame');
  const group = PIN_WORLD + randomHex(6);
  try {
    return await okoSend(tabId, method, params, v, send, refusal, group);
  } finally {
    send('Runtime.releaseObjectGroup', { objectGroup: group }).catch(() => {});
  }
}

async function okoSend(tabId, method, params, v, send, refusal, group) {
  let point = null, recheck = null;
  try {
    const { frameTree } = await send('Page.getFrameTree', {});
    const top = frameTree.frame;
    const node = params.backendNodeId !== undefined ? Number(params.backendNodeId) : null;
    const mouse = method === 'Oko.click' || method === 'Oko.hover';
    if (mouse && node === null) throw refused(refusal, 'no element named');
    for (let i = 0; ; i++) {
      try {
        const ctx = await pinWorld(tabId, top, i > 0);
        let el = null;
        if (node !== null) {
          const { object } = await send('DOM.resolveNode', { backendNodeId: node, executionContextId: ctx, objectGroup: group });
          el = object.objectId;
        }
        if (mouse) {
          point = await clickPoint(send, el, params.at, refusal);
          recheck = () => hitCheck(send, top, ctx, el, point, group, refusal);
          await recheck();
        } else await focusCheck(send, ctx, el, group, refusal);
        break;
      } catch (e) {
        if (e.refused || i) throw e;
        // The world went with its document: make a new one, once.
      }
    }
  } catch (e) {
    if (e.refused) throw e;
    throw refusal('oko could not check where this input goes (' + String(e && e.message || e) + ')');
  }
  if (controlled.get(tabId) !== v) throw new Error('tab is not handed to oko (any more)');
  if (method === 'Oko.insertText') {
    await send('Input.insertText', { text: String(params.text ?? '') });
    return {};
  }
  if (method === 'Oko.key') {
    const ev = {};
    for (const k of KEY_PARAMS) if (params[k] !== undefined) ev[k] = params[k];
    await send('Input.dispatchKeyEvent', ev);
    return {};
  }
  const [x, y] = point;
  await send('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y });
  if (method === 'Oko.hover') return { x, y };
  const button = BUTTONS[params.button] ? params.button : 'left';
  const count = Math.min(3, Math.max(1, Math.floor(Number(params.clickCount) || 1)));
  for (let i = 1; i <= count; i++) {
    // The page saw the move (and any press before): it may have put a frame
    // under the point since. Check again right before each press.
    try {
      await recheck();
    } catch (e) {
      if (e.refused) throw e;
      throw refusal('oko could not check where this input goes (' + String(e && e.message || e) + ')');
    }
    if (controlled.get(tabId) !== v) throw new Error('tab is not handed to oko (any more)');
    await send('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button, buttons: BUTTONS[button], clickCount: i });
    await send('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button, buttons: 0, clickCount: i });
  }
  return { x, y };
}

function refused(make, why) {
  const e = make(WHY[why] || why);
  e.refused = true;
  return e;
}

// clickPoint scrolls the element into view and returns the viewport point to
// click, from the check's world.
async function clickPoint(send, el, at, refusal) {
  await send('DOM.scrollIntoViewIfNeeded', { objectId: el });
  const fr = Array.isArray(at) && at.length === 2 && at.every((n) => Number.isFinite(n)) ? at : [null, null];
  const r = await send('Runtime.callFunctionOn', { objectId: el, functionDeclaration: POINT_JS, arguments: [{ value: fr[0] }, { value: fr[1] }], returnByValue: true });
  if (r.exceptionDetails) throw new Error('the check failed');
  const p = r.result.value;
  if (!Array.isArray(p)) throw refused(refusal, String(p));
  return p;
}

// hitCheck throws unless a click at point reaches el: Chrome's own hit test
// and the check's world must both find el (or something inside it) there,
// and no frame.
async function hitCheck(send, top, ctx, el, [x, y], group, refusal) {
  const make = (why) => refused(refusal, why);
  // Chrome's hit test, in document coordinates: the scroll comes from the
  // layout viewport, which no page script can fake. It passes through
  // pointer-events:none as real input does, and sees into closed shadow
  // roots. A pinch-zoomed page maps points differently: refused.
  const { cssLayoutViewport: lv, cssVisualViewport: vv } = await send('Page.getLayoutMetrics', {});
  if (!lv || !vv || Math.abs((vv.scale ?? 1) - 1) > 1e-3) throw make('the page is pinch-zoomed (zoom it back to 100%)');
  let loc = null;
  try {
    loc = await send('DOM.getNodeForLocation', { x: x + Math.round(lv.pageX), y: y + Math.round(lv.pageY), includeUserAgentShadowDOM: false, ignorePointerEventsNone: false });
  } catch (e) {
    if (!/no node/i.test(String(e && e.message || e))) throw e;
    throw make('outside');
  }
  if (loc.frameId && loc.frameId !== top.id) throw make('over-frame');
  const { object } = await send('DOM.resolveNode', { backendNodeId: loc.backendNodeId, executionContextId: ctx, objectGroup: group });
  const h = await send('Runtime.callFunctionOn', { objectId: object.objectId, functionDeclaration: HIT_JS, arguments: [{ objectId: el }], returnByValue: true });
  if (h.exceptionDetails) throw new Error('the hit check failed');
  if (h.result.value !== '') throw make(String(h.result.value));
  // The world's own view must agree.
  const w = await send('Runtime.callFunctionOn', { objectId: el, functionDeclaration: AT_JS, arguments: [{ value: x }, { value: y }], returnByValue: true });
  if (w.exceptionDetails) throw new Error('the check failed');
  if (w.result.value !== '') throw make(String(w.result.value));
}

// focusCheck throws unless keys and text would reach the page itself: no
// frame holds focus (one in a closed shadow tree counts when the focused
// element hosts it), and with el, el holds it.
async function focusCheck(send, ctx, el, group, refusal) {
  const make = (why) => refused(refusal, why);
  const r = el
    ? await send('Runtime.callFunctionOn', { objectId: el, functionDeclaration: FOCUS_JS, arguments: [{ objectId: el }], objectGroup: group })
    : await send('Runtime.evaluate', { expression: '(' + FOCUS_JS + ')(null)', contextId: ctx, objectGroup: group });
  if (r.exceptionDetails) throw new Error('the focus check failed');
  if (r.result.type === 'string') throw make(r.result.value);
  if (!r.result.objectId) return;
  const { node } = await send('DOM.describeNode', { objectId: r.result.objectId, depth: 1, pierce: true });
  if (node.frameId && OWNER.test(node.nodeName)) throw make('focus-frame');
  // A closed shadow tree hides where in it focus is: a frame anywhere in
  // it counts.
  for (const s of node.shadowRoots || []) {
    if (s.shadowRootType !== 'closed') continue;
    const inner = await send('DOM.describeNode', { backendNodeId: s.backendNodeId, depth: -1, pierce: true });
    if (framesIn(inner.node).length) throw make('focus-frame');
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
  controlled.set(tabId, { own, pin: own ? '' : hostOf(tab.url || tab.pendingUrl || ''), used: Date.now() });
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
  ownUnique.delete(tabId);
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

// seen: tabId -> the tab as last listed. Chrome can briefly have no target,
// or no tab, for a tab whose page is being swapped in a navigation; a held
// tab is then listed as it last was, and the list is sent again shortly
// (gaps counts those retries). Leaving it out would tell oko the tab is gone.
const seen = new Map();
let gaps = 0;
const GAP_RETRY_MS = 250;
const GAP_RETRIES = 40;

async function tabList() {
  await load();
  const ids = await targetIds();
  const out = [];
  let gap = false;
  for (const [tabId, v] of controlled) {
    const last = seen.get(tabId);
    let t = null;
    try { t = await chrome.tabs.get(tabId); } catch { /* closing, or being swapped */ }
    const targetId = ids.get(tabId) || '';
    if (!t || !targetId) gap = true;
    if (!t && !last) continue;
    const e = {
      tabId, targetId: targetId || (last ? last.targetId : ''),
      url: t ? t.url || t.pendingUrl || '' : last.url, title: t ? t.title || '' : last.title,
      own: !!v.own, pin: v.own ? '' : v.pin || '',
    };
    if (e.targetId) seen.set(tabId, e);
    out.push(e);
  }
  for (const tabId of seen.keys()) if (!controlled.has(tabId)) seen.delete(tabId);
  gaps = gap ? gaps + 1 : 0;
  return { tabs: out, gap };
}

let pushTimer = null;
function pushTabs(ms = 50) {
  clearTimeout(pushTimer);
  pushTimer = setTimeout(async () => {
    if (link !== 'on') return;
    const { allowNew } = await settings();
    const { tabs, gap } = await tabList();
    send({ ev: 'tabs', tabs, allowNew, released: Object.fromEntries(lastRelease) });
    if (gap && gaps <= GAP_RETRIES) pushTabs(GAP_RETRY_MS);
  }, ms);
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

// starting is set while a connect() reads its settings, before open() sets
// ws: the worker calls connect() from several places at once on start (load,
// onStartup, onInstalled, the alarm), and two sockets then raced, the bridge
// waiting 10 s on the one the extension dropped ("handshake: no answer").
let starting = false;

async function connect(force = false) {
  if (starting) return;
  if (ws && (ws.readyState === WebSocket.CONNECTING || ws.readyState === WebSocket.OPEN)) return;
  starting = true;
  try {
    await connectNow(force);
  } finally {
    starting = false;
  }
}

async function connectNow(force) {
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
// sourceText is what this worker's own files held when it started (only for
// an extension loaded from a checkout, BUILD 'source').
const SOURCE_FILES = ['background.js', 'protocol.js', 'restricted.js', 'scrub.js'];
async function sourceText() {
  try {
    const parts = await Promise.all(SOURCE_FILES.map(async (f) =>
      (await fetch(chrome.runtime.getURL(f), { cache: 'no-store' })).text()));
    return parts.join('\n');
  } catch {
    return '';
  }
}
const startedSource = BUILD === 'source' ? sourceText() : Promise.resolve('');

// reloadIfSourceChanged: an extension loaded from a checkout carries no build
// to compare, so it compares its files on disk with the ones it started from
// and reloads once they differ. Chrome never re-reads them by itself.
async function reloadIfSourceChanged() {
  const was = await startedSource;
  const now = await sourceText();
  if (!was || !now || was === now) return;
  const { reloadedFor } = await chrome.storage.local.get('reloadedFor');
  const mark = 'source:' + now.length;
  if (reloadedFor && reloadedFor.build === mark && Date.now() - reloadedFor.at < RELOAD_GUARD_MS) return;
  await chrome.storage.local.set({ reloadedFor: { build: mark, at: Date.now() } });
  chrome.runtime.reload();
}

async function checkBuild(want, dir) {
  bridgeBuild = want || '';
  buildNote = '';
  if (BUILD === 'source') return reloadIfSourceChanged(); // loaded from a checkout
  if (!want || want === BUILD) return;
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
    const own = ownWorldDenied(tabId, params, v);
    if (own) return own;
  }
  if (method.startsWith('Input.') && v && !v.own) {
    return method + ': a tab handed over to oko takes no raw input' + (v.pin ? ' (it is bound to ' + v.pin + ')' : '') +
      '; oko\'s own click, hover, type, fill and press send it through the extension, which checks that it reaches the page itself and no frame';
  }
  if (sessionId) {
    if (OKO_METHODS.has(method)) return method + ': only on the tab\'s own page';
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
  if (method === 'Emulation.setDeviceMetricsOverride' && v && !v.own) {
    // A scaled or shifted view maps input points differently from what the
    // input check sees.
    const extra = Object.keys(params).filter((k) => !['width', 'height', 'deviceScaleFactor', 'mobile'].includes(k) && !(k === 'scale' && params.scale === 1));
    if (extra.length) return 'Emulation.setDeviceMetricsOverride: ' + extra.join(', ') + ' is not relayed to a tab handed over to oko (width, height, deviceScaleFactor and mobile are)';
  }
  if (method === 'Page.navigate') {
    const url = String(params.url || '');
    if (restricted(url)) return restricted(url);
    if (url !== 'about:blank' && !/^https?:\/\//i.test(url)) return 'only http(s) and about:blank can be opened through the extension';
    const off = navigateDenied(v, url);
    if (off) return off;
  }
  return '';
}

// The window and group oko opens its own tabs in (see openOwnTab). Kept in
// storage.session: the worker stops when idle and forgets.
async function ownPlace() {
  const { okoWindow } = await chrome.storage.session.get('okoWindow');
  if (typeof okoWindow !== 'number') return null;
  try {
    const w = await chrome.windows.get(okoWindow);
    return w && w.type === 'normal' ? okoWindow : null;
  } catch { return null; }
}

async function openOwnTab(url) {
  let prev = null;
  try { prev = await chrome.windows.getLastFocused(); } catch { /* none */ }
  let windowId = await ownPlace();
  let tab;
  if (windowId !== null) {
    tab = await chrome.tabs.create({ windowId, url, active: false });
  } else {
    const win = await chrome.windows.create({ url, focused: false, type: 'normal' });
    windowId = win.id;
    tab = win.tabs[0];
    await chrome.storage.session.set({ okoWindow: windowId });
  }
  // Chrome was the app in front and the user was in another window: keep
  // them there (macOS may order the new window in front despite focused:false).
  if (prev && prev.focused && prev.id !== windowId) {
    try {
      const now = await chrome.windows.getLastFocused();
      if (now.id !== prev.id) await chrome.windows.update(prev.id, { focused: true });
    } catch { /* window gone */ }
  }
  return tab;
}

// oko puts its tabs in no tab group: Chrome keeps every group whose window
// closes as a saved group on the bookmarks bar, and one "oko" group per
// window piled up there. closeOwnTab still ungroups before closing, so a
// group left by an older version is deleted, not saved.
async function closeOwnTab(tabId) {
  if (controlled.get(tabId)?.own) {
    try { await chrome.tabs.ungroup(tabId); } catch { /* not grouped */ }
  }
  await chrome.tabs.remove(tabId);
}

// IDLE_MS is how long a tab oko opened itself stays open without oko driving
// it: the CLI forgets a session after the same time (chrome.SessionTTL), and
// nothing would ever close the tab after that.
const IDLE_MS = 6 * 60 * 60 * 1000;

// touch marks the tab as driven now; the stored copy is refreshed at most
// once a minute.
function touch(tabId) {
  const v = controlled.get(tabId);
  if (!v) return;
  const now = Date.now();
  const stale = now - (v.used || 0) > 60 * 1000;
  v.used = now;
  if (stale) save().catch(() => {});
}

// closeIdle closes the tabs oko opened itself that it has not driven for
// IDLE_MS. Tabs the user handed over are never closed, only kept.
async function closeIdle(now = Date.now()) {
  await load();
  const idle = [...controlled].filter(([, v]) => v.own && now - (v.used || 0) > IDLE_MS).map(([tabId]) => tabId);
  await Promise.allSettled(idle.map(async (tabId) => {
    try { await chrome.tabs.ungroup(tabId); } catch { /* not grouped */ }
    await letGo(tabId, 'closed after ' + IDLE_MS / 3600000 + ' h without use');
    await chrome.tabs.remove(tabId);
  }));
  return idle.length;
}

// tabNow is the tab as Chrome has it now. Chrome can briefly have no tab for
// a tab whose page is being swapped in a navigation, so it asks a few times.
async function tabNow(tabId) {
  for (let i = 0; ; i++) {
    try {
      return await chrome.tabs.get(tabId);
    } catch {
      if (i >= 20 || !controlled.has(tabId)) throw new Error('Chrome has no such tab any more (it was closed or replaced)');
      await new Promise((ok) => setTimeout(ok, 100));
    }
  }
}

async function op(m) {
  await load();
  const mine = (tabId) => {
    if (!controlled.has(tabId)) throw new Error('tab is not handed to oko (any more)');
    touch(tabId);
  };
  switch (m.op) {
    case 'cdp': {
      mine(m.tabId);
      // The page may have moved on since the last command (a link, a
      // redirect, script): check the site it shows now, not the one it was
      // handed over on.
      const v = controlled.get(m.tabId);
      const now = await tabNow(m.tabId);
      const left = leftPin(v, now.url || '');
      if (left) {
        await releaseTab(m.tabId, left);
        throw new Error('oko let go of this tab: ' + left + '. Hand it over again to drive that site');
      }
      // Let go of while the page was looked up (see letGo).
      if (controlled.get(m.tabId) !== v) throw new Error('tab is not handed to oko (any more)');
      const why = denied(m.tabId, m.sessionId, m.method, m.params || {}, v);
      if (why) throw new Error(why);
      if (OKO_METHODS.has(m.method)) return okoInput(m.tabId, m.method, m.params || {}, v);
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
      // Every tab oko opens goes into one background window of its own, never
      // into the window the user works in, never a new window per tab, in no
      // tab group (see closeOwnTab). The window is created unfocused, and if
      // Chrome raised it anyway (macOS does), the window the user was in gets
      // its focus back.
      const tab = await openOwnTab(url);
      await giveTab(tab.id, true);
      if (drops !== gen) {
        // The link closed while the tab was opening: oko holds nothing now.
        await releaseTab(tab.id, DROP_REASON);
        throw new Error('the link closed while the tab was opening');
      }
      const t = (await tabList()).tabs.find((x) => x.tabId === tab.id);
      return t;
    }
    case 'closeTab':
      mine(m.tabId);
      await closeOwnTab(m.tabId);
      return {};
    case 'activateTab': {
      mine(m.tabId);
      // Shows the tab in its window, nothing more: this is the user's own
      // Chrome, and raising or focusing a window would pull them out of their
      // work. oko's tabs live in a window of their own, so the visible tab
      // there paints without being in front.
      await chrome.tabs.update(m.tabId, { active: true });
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
    tabs: (await tabList()).tabs,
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
  if (!source.sessionId && ownWorldEvent(tabId, method, params)) return;
  const clean = scrubEvent(method, params || {});
  if (!clean) return;
  send({ ev: 'cdp', tabId, sessionId: source.sessionId || '', method, params: clean });
});

chrome.debugger.onDetach.addListener((source, reason) => {
  const tabId = source.tabId;
  if (tabId === undefined || !controlled.has(tabId)) return;
  controlled.delete(tabId);
  children.delete(tabId);
  lastRelease.set(tabId, detachReason(reason));
  save();
  paintTab(tabId);
  pushTabs();
});

// detachReason puts why Chrome detached oko from a tab in plain words.
function detachReason(reason) {
  if (reason === 'canceled_by_user') return 'debugging cancelled in Chrome’s bar';
  if (reason === 'target_closed') return 'Chrome closed the page oko was attached to (the tab was closed, crashed or replaced); hand it over again';
  return 'Chrome detached oko from it (' + reason + '); hand it over again';
}

// A tab Chrome swaps for another (a prerendered or discarded page) gets a new
// tab id that was never handed over: oko lets go of the old one and says so.
chrome.tabs.onReplaced.addListener((added, removed) => {
  if (!controlled.has(removed)) return;
  letGo(removed, 'Chrome replaced the tab with another one (tab ' + added + '); hand that one over to go on');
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
chrome.alarms.create('oko-idle', { periodInMinutes: 10 });
chrome.alarms.onAlarm.addListener((a) => {
  if (a.name === 'oko-connect') connect();
  if (a.name === 'oko-idle') closeIdle().catch(() => {});
});
chrome.runtime.onStartup.addListener(() => connect());
chrome.runtime.onInstalled.addListener(() => connect());

// For the e2e harness (a throwaway Chrome evaluates in this worker).
globalThis.oko = { giveTab, releaseTab, releaseAll, setAllowNew, setPort, pair, state, connect, _op: op, _channel: channel, _dropAll: dropAll, _closeIdle: closeIdle, _build: BUILD };

load().then(connect);
