import { restricted } from './restricted.js';

const $ = (id) => document.getElementById(id);
let current = null;
let forcePair = false;
let shownEye = '';
const favicons = new Map(); // tabId -> favIconUrl

// Chrome's words for "the extension's background part is not there": its
// service worker did not start or was stopped mid-call.
const WORKER_DOWN = /Receiving end does not exist|Could not establish connection|Extension context invalidated|message port closed|no answer from the extension/i;

class WorkerDown extends Error {}

async function call(msg) {
  let r;
  for (let i = 0; ; i++) {
    try {
      r = await chrome.runtime.sendMessage(msg);
      if (r !== undefined) break;
      throw new Error('no answer from the extension');
    } catch (e) {
      if (!WORKER_DOWN.test(String(e && e.message || e))) throw e;
      // A worker that is just starting answers a moment later.
      if (i >= 2) throw new WorkerDown();
      await new Promise((ok) => setTimeout(ok, 400));
    }
  }
  if (!r.ok) throw new Error(r.error);
  return r.state;
}

// notice shows what is wrong and the one thing to do; button is [label, action].
function notice(what, todo, button) {
  $('notice').hidden = !what;
  $('notice-what').textContent = what || '';
  $('notice-do').textContent = todo || '';
  $('notice-btn').hidden = !button;
  if (button) {
    $('notice-btn').textContent = button[0];
    $('notice-btn').onclick = button[1];
  }
}

function workerDown() {
  notice('oko’s background part is not running, so this window cannot reach it.',
    'Restart oko here; your pairing stays.', ['Restart oko', () => chrome.runtime.reload()]);
  for (const id of ['cur-sec', 'held-sec', 'new-sec', 'pairing', 'untrusted', 'replaced', 'repair']) $(id).hidden = true;
  $('link-label').textContent = 'not running';
  $('link').className = 'state bad';
  setEye('half');
}

// plain turns Chrome's own error texts into what they mean.
function plain(m) {
  if (/No tab with id/i.test(m)) return 'That tab is gone.';
  if (/Cannot access a chrome|chrome:\/\/ URL|cannot be scripted/i.test(m)) return 'Chrome does not let extensions drive this page.';
  if (/Failed to fetch|NetworkError|ERR_CONNECTION_REFUSED/i.test(m)) return 'oko’s bridge is not running: run any oko -p mine command in a terminal.';
  return m;
}

function showError(e) {
  if (e instanceof WorkerDown) return workerDown();
  $('error').textContent = e ? plain(String(e.message || e)) : '';
  $('error').hidden = !e;
}

// link -> [label, class, eye]
const LINK = {
  on: ['connected', 'ok', 'on'], connecting: ['connecting…', '', 'off'], off: ['bridge not running', 'bad', 'off'],
  refused: ['pairing refused', 'bad', 'half'], unpaired: ['not paired', 'bad', 'off'], untrusted: ['link closed', 'bad', 'half'],
};

function setEye(name) {
  const eye = $('eye');
  eye.firstElementChild.setAttribute('href', '#eye-' + name);
  if (shownEye && shownEye !== name) {
    eye.classList.remove('blink');
    void eye.getBoundingClientRect(); // restart the animation
    eye.classList.add('blink');
  }
  shownEye = name;
}

function host(url) {
  try {
    const u = new URL(url);
    return u.protocol === 'file:' ? u.pathname : u.host + (u.pathname === '/' ? '' : u.pathname);
  } catch {
    return url || '';
  }
}

// A 16 px favicon, or the title's first letter on a grey tile.
function fav(el, url, title) {
  const letter = () => {
    const s = document.createElement('span');
    s.className = 'fav';
    s.textContent = (title || '?').trim().charAt(0);
    return s;
  };
  let node = letter();
  if (url && /^(https?|data):/.test(url)) {
    const img = document.createElement('img');
    img.className = 'fav';
    img.alt = '';
    img.src = url;
    img.onerror = () => img.replaceWith(letter());
    node = img;
  }
  if (el) el.replaceWith(node);
  return node;
}

function render(s) {
  const [label, cls, eye] = LINK[s.link] || [s.link, '', 'off'];
  const mine = new Set(s.tabs.map((t) => t.tabId));
  const curHeld = !!current && mine.has(current.id);
  $('link-label').textContent = label;
  $('link').className = 'state ' + cls;
  setEye(s.link === 'on' && curHeld ? 'held' : eye);

  const untrusted = s.link === 'untrusted';
  const replaced = untrusted && s.linkCause === 'key';
  $('untrusted').hidden = !untrusted || replaced;
  $('replaced').hidden = !replaced;
  $('replaced-held').hidden = !(replaced && s.dropped);
  $('replaced-name').textContent = s.profile ? 'oko -p ' + s.profile : 'this profile';
  $('replaced-cmd').textContent = s.profile ? 'oko ext pair -p ' + s.profile : 'oko ext pair';
  // Which oko profile drives this Chrome profile: with several paired, the
  // commands for this one take -p <name>.
  $('who').textContent = s.profile ? 'This Chrome profile is oko -p ' + s.profile + '.' : '';
  $('who').hidden = !s.profile || s.link !== 'on';
  if (s.link === 'refused' && s.linkError) showError(s.linkError);
  $('untrusted-held').hidden = !(untrusted && s.dropped);
  if (s.buildNote) notice('This oko extension is out of date.', s.buildNote);
  else if (s.link === 'off') notice('oko’s bridge is not running.', 'Run any oko -p mine command in a terminal; this extension connects by itself.');
  else notice('');
  const dropped = untrusted ? (s.linkError || '').replace(/^bridge not trusted:\s*/, '') : '';
  $('untrusted-why').textContent = dropped;
  $('untrusted-why').hidden = !dropped;
  const pairing = forcePair || !s.paired || s.link === 'refused' || untrusted;
  $('pairing').hidden = !pairing;
  $('pair-lead').hidden = untrusted;
  // While pairing, only tabs oko still holds stay listed, so they can be taken back.
  $('cur-sec').hidden = pairing;
  $('held-sec').hidden = pairing && s.tabs.length === 0;
  $('new-sec').hidden = pairing;
  $('repair').hidden = pairing;
  if (document.activeElement !== $('port')) $('port').value = s.port;
  $('allow-new').checked = !!s.allowNew;

  if (current) {
    const title = current.title || current.url || '(untitled)';
    $('cur-title').textContent = title;
    $('cur-host').textContent = host(current.url || current.pendingUrl);
    fav($('cur-fav'), current.favIconUrl, title).id = 'cur-fav';
    const why = restricted(current.url || current.pendingUrl || '');
    $('cur').classList.toggle('held', curHeld);
    $('cur-held').hidden = !curHeld;
    $('give').hidden = curHeld || !!why;
    $('release-cur').hidden = !curHeld;
    const note = why || (curHeld ? '' : s.released[current.id] ? 'oko no longer holds this tab: ' + s.released[current.id] + '.' : '');
    $('cur-note').textContent = note;
    $('cur-note').hidden = !note;
  }

  const ul = $('tabs');
  ul.textContent = '';
  for (const t of s.tabs) {
    const li = document.createElement('li');
    li.append(fav(null, favicons.get(t.tabId), t.title || t.url));
    const name = document.createElement('span');
    name.className = 't';
    name.textContent = t.title || t.url;
    name.title = t.url;
    li.append(name);
    if (t.own) {
      const own = document.createElement('span');
      own.className = 'own';
      own.textContent = 'opened by oko';
      li.append(own);
    }
    const b = document.createElement('button');
    b.className = 'text';
    b.textContent = 'Take back';
    b.onclick = () => act({ cmd: 'release', tabId: t.tabId });
    li.append(b);
    ul.append(li);
  }
  $('count').textContent = s.tabs.length ? String(s.tabs.length) : '';
  $('none').hidden = s.tabs.length > 0;
  $('release-all').hidden = s.tabs.length === 0;
  $('foot').textContent = s.tabs.length && !pairing
    ? 'While oko holds a tab, Chrome shows a “started debugging this browser” bar. Cancel there takes the tab back.'
    : 'oko only reaches the tabs you give it here.';
}

async function act(msg) {
  showError(null);
  try {
    render(await call(msg));
  } catch (e) {
    showError(e);
    try { render(await call({ cmd: 'state' })); } catch { /* */ }
  }
}

$('give').onclick = () => act({ cmd: 'give', tabId: current.id });
$('release-cur').onclick = () => act({ cmd: 'release', tabId: current.id });
$('release-all').onclick = () => act({ cmd: 'releaseAll' });
$('allow-new').onchange = (e) => act({ cmd: 'allowNew', on: e.target.checked });
$('repair').onclick = () => { forcePair = true; act({ cmd: 'state' }); };
$('pair').onclick = async () => {
  forcePair = false;
  await act({ cmd: 'pair', code: $('code').value.trim(), port: $('port').value });
  $('code').value = '';
};
$('code').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('pair').click(); });

(async () => {
  for (const t of await chrome.tabs.query({})) if (t.favIconUrl) favicons.set(t.id, t.favIconUrl);
  [current] = await chrome.tabs.query({ active: true, currentWindow: true });
  // Show this tab while the background part answers, so the card is not empty.
  if (current) {
    const title = current.title || current.url || '(untitled)';
    $('cur-title').textContent = title;
    $('cur-host').textContent = host(current.url || current.pendingUrl);
    fav($('cur-fav'), current.favIconUrl, title).id = 'cur-fav';
  }
  await act({ cmd: 'connect' });
})();
