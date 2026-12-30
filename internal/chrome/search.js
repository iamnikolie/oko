// Reads the organic results of a search engine's results page. Returns
// {results: [{title, url, shown, snippet, ref, opaque}], ads, consent, empty,
// seq}. Every result link is registered in window.__okoRefs (see snapshot.js),
// so 'oko click <ref>' opens it. Reads only: nothing on the page is clicked.
function (opts) {
  const top = window;
  if (!top.__okoRefs) {
    top.__okoRefs = new Map();
    top.__okoIds = new WeakMap();
    top.__okoSeq = opts.seqBase || 0;
  }
  top.__okoSeq = Math.max(top.__okoSeq, opts.seqBase || 0);
  const refOf = (el) => {
    let id = top.__okoIds.get(el);
    if (!id) {
      id = 'e' + (++top.__okoSeq);
      top.__okoIds.set(el, id);
    }
    top.__okoRefs.set(id, el);
    return id;
  };
  const clean = (s) => (s || '').replace(/\s+/g, ' ').trim();
  const text = (el) => clean(el && el.innerText);
  const visible = (el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; };

  // target returns the site address behind a result link, '' when the engine
  // hides it (Google /goto, Brave /go) and only a click reveals it.
  function target(a) {
    let u;
    try { u = new URL(a.href, location.href); } catch (e) { return ''; }
    if (!/^https?:$/.test(u.protocol)) return '';
    try {
      if (/(^|\.)bing\.com$/.test(u.hostname) && u.pathname.startsWith('/ck/')) {
        const v = u.searchParams.get('u') || '';
        if (!v.startsWith('a1')) return '';
        const bin = atob(v.slice(2).replace(/-/g, '+').replace(/_/g, '/'));
        const s = new TextDecoder().decode(Uint8Array.from(bin, (c) => c.charCodeAt(0)));
        return /^https?:\/\//.test(s) ? s : '';
      }
      if (/(^|\.)google\.[a-z.]+$/.test(u.hostname) && u.pathname === '/url') {
        const q = u.searchParams.get('q') || u.searchParams.get('url') || '';
        return /^https?:\/\//.test(q) ? q : '';
      }
      if (/(^|\.)duckduckgo\.com$/.test(u.hostname) && u.pathname === '/l/') return u.searchParams.get('uddg') || '';
    } catch (e) { return ''; }
    if (u.pathname === '/goto' || u.pathname.startsWith('/go/')) return '';
    return u.href;
  }

  const found = [];
  let ads = 0;
  const add = (a, title, shown, snippet) => found.push({ a, title, shown, snippet });

  if (opts.engine === 'google') {
    ads = document.querySelectorAll('#tads [data-text-ad], #tadsb [data-text-ad], #bottomads [data-text-ad]').length;
    const links = [...document.querySelectorAll('a[href]')].filter((a) => a.querySelector('h3') && visible(a) && !a.closest('#tads, #tadsb, #bottomads, [data-text-ad]'));
    for (const a of links) {
      // The result's block: the largest ancestor holding no other result.
      let box = a;
      while (box.parentElement && box.parentElement !== document.body && !links.some((o) => o !== a && box.parentElement.contains(o))) box = box.parentElement;
      const title = text(a.querySelector('h3'));
      let rest = text(box);
      const own = text(a);
      const at = rest.indexOf(own);
      if (at >= 0) rest = rest.slice(at + own.length);
      const cite = [...box.querySelectorAll('cite')].map(text).find(Boolean) || '';
      // "Translate this page" sits between the title and the snippet.
      rest = rest.replace(/^[\s·]+/, '');
      if (cite && rest.startsWith(cite)) rest = rest.slice(cite.length).replace(/^[\s·]+/, '');
      for (const o of box.querySelectorAll('a[href], [role=button]')) {
        const t = text(o);
        if (o !== a && t && t.length < 40 && rest.startsWith(t)) rest = rest.slice(t.length).replace(/^[\s·]+/, '');
      }
      add(a, title, cite, rest);
    }
  } else if (opts.engine === 'bing') {
    ads = document.querySelectorAll('#b_results > .b_ad').length;
    for (const li of document.querySelectorAll('#b_results > li.b_algo')) {
      const a = li.querySelector('h2 a[href]');
      if (a) add(a, text(a), text(li.querySelector('cite')), text(li.querySelector('.b_caption p, p')));
    }
  } else if (opts.engine === 'ddg') {
    ads = document.querySelectorAll('article[data-testid=ad]').length;
    for (const el of document.querySelectorAll('article[data-testid=result]')) {
      const a = el.querySelector('h2 a[href]');
      if (a) add(a, text(a), '', text(el.querySelector('[data-result=snippet]')));
    }
  } else if (opts.engine === 'brave') {
    for (const el of document.querySelectorAll('.snippet[data-type=web]')) {
      const a = el.querySelector('a[href]');
      const t = el.querySelector('.title, .search-snippet-title');
      if (a && t) add(a, text(t), text(el.querySelector('cite')), text(el.querySelector('.generic-snippet, .snippet-description, .snippet-content')));
    }
  }

  const seen = new Set();
  const results = [];
  for (const f of found) {
    if (results.length >= opts.max) break;
    const url = target(f.a);
    const key = url || f.a.href;
    if (!f.title || seen.has(key)) continue;
    seen.add(key);
    results.push({
      title: f.title, url: url, href: f.a.href, shown: f.shown, opaque: !url, ref: refOf(f.a),
      snippet: f.snippet.length > opts.snippet ? f.snippet.slice(0, opts.snippet - 1) + '…' : f.snippet,
    });
  }
  // A consent dialog over the page: the results under it read fine, but a
  // mouse click is caught by it.
  const consent = /^consent\./.test(location.hostname) || [...document.querySelectorAll('#CXQnmb, #bnp_container, [role=dialog][aria-modal=true]')].some(visible);
  return { results, ads, consent, seq: top.__okoSeq };
}
