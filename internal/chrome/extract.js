// Collects repeated items (cards, rows, search hits) as records. Returns
// {list, items: [{key, fields: [[name, value], ...]}], found}. With no target the
// main list of the page is found by its repeated children. Reads only.
function (opts) {
  const clean = (s) => (s || '').replace(/\s+/g, ' ').trim();
  const text = (el) => clean(el && (el.innerText || el.textContent));
  const clip = (s, n) => (s.length > n ? s.slice(0, n - 1) + '…' : s);
  const visible = (el) => {
    const r = el.getBoundingClientRect();
    return (r.width > 0 && r.height > 0) || (getComputedStyle(el).display === 'contents' && text(el) !== '');
  };
  const CHROME = 'nav, header, footer, aside, [role=navigation], [role=banner], [role=contentinfo], [role=complementary]';
  const name = (el) => {
    if (el.id && /^[A-Za-z][\w-]*$/.test(el.id)) return '#' + el.id;
    const c = [...el.classList].find((x) => /^[A-Za-z][\w-]*$/.test(x));
    return el.tagName.toLowerCase() + (c ? '.' + c : '');
  };

  // ---- which elements are the items --------------------------------------
  let items = [], list = '';
  if (opts.target) {
    items = [...document.querySelectorAll(opts.target)];
    // One container was named: its repeated children are the items.
    if (items.length === 1 && !opts.fields.length) {
      const inner = best(items[0]);
      if (inner) items = inner.items;
    }
    list = opts.target;
  } else {
    const b = best(document.body);
    if (b) { items = b.items; list = b.name; }
  }
  items = items.filter(visible);

  function best(root) {
    let top = null, topScore = 0;
    for (const el of [root, ...root.querySelectorAll('*')]) {
      if (el.childElementCount < 3 || el.closest('svg, select') || (root === document.body && el.closest(CHROME))) continue;
      if (el.tagName === 'TR' || el.matches('.references, [role=doc-endnotes], [role=doc-bibliography]')) continue;
      const groups = new Map();
      for (const c of el.children) {
        if (/^(SCRIPT|STYLE|TEMPLATE|BR|HR|P|H[1-6]|OPTION)$/.test(c.tagName)) continue;
        const k = c.tagName + (c.getAttribute('role') || '');
        if (!groups.has(k)) groups.set(k, []);
        groups.get(k).push(c);
      }
      for (const g of groups.values()) {
        if (g.length < 3) continue;
        let len = 0, n = 0, links = 0;
        for (const c of g) {
          const t = visible(c) ? text(c).length : 0;
          if (t < 2) continue;
          n++;
          len += Math.min(t, 300);
          if (c.matches('a[href]') || c.querySelector('a[href]')) links++;
        }
        // Many items of similar weight beat a few page sections.
        if (n < 3) continue;
        // A table with column names is data by design.
        const data = g[0].tagName === 'TR' && headers(g[0]).length > 1 ? 3 : 1;
        const score = len * data * Math.min(1, n / 5) * (1 + links / n / 2);
        if (score > topScore) { topScore = score; top = { items: g, name: name(el) + ' > ' + g[0].tagName.toLowerCase() }; }
      }
    }
    return top;
  }

  // ---- one item to fields -------------------------------------------------
  const abs = (h) => { try { return new URL(h, document.baseURI).href; } catch (e) { return h; } };
  const PRICE = /(?:[$€£¥₴₽]|\b(?:USD|EUR|GBP|PLN|UAH)\b)\s?\d[\d.,\u00a0 ]*\d|(?:[$€£¥₴₽])\s?\d|\d(?:[\d.,\u00a0 ]*\d)?\s?(?:[$€£₴₽]|zł|грн|(?:USD|EUR|GBP|PLN|UAH)\b)/;

  function headers(row) {
    const t = row.closest('table');
    const hr = t && [...t.rows].find((r) => r.querySelectorAll('th').length > 1);
    return hr ? [...hr.cells].map((c, i) => text(c) || 'col' + (i + 1)) : [];
  }

  function auto(it) {
    if (it.tagName === 'TR') {
      const hs = headers(it), cells = [...it.cells];
      if (cells.length > 1 && cells.every((c) => c.tagName === 'TH')) return [];
      const out = cells.map((c, i) => [hs[i] || 'col' + (i + 1), clip(text(c), 200)]);
      const a = [...it.querySelectorAll('a[href]')].filter((x) => text(x)).sort((x, y) => text(y).length - text(x).length)[0];
      if (a) out.push(['url', abs(a.getAttribute('href'))]);
      return out;
    }
    const links = it.matches('a[href]') ? [it] : [...it.querySelectorAll('a[href]')];
    const head = it.querySelector('h1, h2, h3, h4, h5, h6, [role=heading]');
    let main = head && (head.closest('a[href]') || head.querySelector('a[href]'));
    if (!main || !links.includes(main)) main = links.filter((a) => text(a)).sort((a, b) => text(b).length - text(a).length)[0] || links[0];
    const all = text(it);
    let title = text(head);
    if (!title && main && main !== it) title = text(main);
    if (!title) title = clean((it.innerText || '').split('\n').find((l) => l.trim()) || '');
    const out = [['title', clip(title, 200)]];
    if (main) out.push(['url', abs(main.getAttribute('href'))]);
    // Adjacent inline elements run together in the text ("$19.901 Dec"), so
    // look for an element that holds the price alone first.
    const leaf = [...it.querySelectorAll('*')].find((e) => !e.childElementCount && visible(e) && text(e).length < 40 && PRICE.test(text(e)));
    const price = (leaf ? text(leaf) : all).match(PRICE);
    if (price) out.push(['price', clean(price[0])]);
    const time = it.querySelector('time');
    if (time) out.push(['date', time.getAttribute('datetime') || text(time)]);
    const rest = clean(all.replace(title, ''));
    if (rest) out.push(['text', clip(rest, opts.clip)]);
    return out;
  }

  function named(it) {
    return opts.fields.map((f) => {
      const el = f.sel ? it.querySelector(f.sel) : it;
      if (!el) return [f.name, ''];
      if (!f.attr) return [f.name, clean(el.value !== undefined && /^(INPUT|SELECT|TEXTAREA)$/.test(el.tagName) && el.type !== 'password' ? el.value : text(el))];
      const v = el.getAttribute(f.attr) || '';
      return [f.name, v && /^(href|src)$/.test(f.attr) ? abs(v) : v];
    });
  }

  const out = [];
  for (const it of items) {
    const fields = opts.fields.length ? named(it) : auto(it);
    if (!fields.some(([, v]) => v)) continue;
    out.push({ key: JSON.stringify(fields), fields });
  }

  // ---- move on through a lazy or virtualized list --------------------------
  let moved = false;
  if (opts.scroll) {
    let sc = items.length ? items[0].parentElement : null;
    while (sc && sc !== document.body && !(sc.scrollHeight > sc.clientHeight + 4 && /auto|scroll/.test(getComputedStyle(sc).overflowY))) sc = sc.parentElement;
    if (!sc || sc === document.body) sc = document.scrollingElement;
    const was = sc.scrollTop;
    sc.scrollBy({ top: Math.round(Math.min(sc.clientHeight, innerHeight) * 0.85), behavior: 'instant' });
    moved = Math.abs(sc.scrollTop - was) > 1;
  }
  return { list, items: out, moved };
}
