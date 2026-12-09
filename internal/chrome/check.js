function () {
  const vw = document.documentElement.clientWidth || window.innerWidth;
  const vh = document.documentElement.clientHeight || window.innerHeight;
  const sw = document.documentElement.scrollWidth;
  const overflowPx = Math.max(0, Math.round(sw - vw));

  const tagDesc = (el) => {
    if (!el || el.nodeType !== 1) return '';
    let s = el.tagName.toLowerCase();
    if (el.id) s += '#' + el.id;
    else if (typeof el.className === 'string' && el.className.trim()) {
      const cls = el.className.trim().split(/\s+/).slice(0, 2).join('.');
      if (cls) s += '.' + cls;
    }
    return s;
  };

  // A diagnostic label never reads a form control's current value: an
  // occluded password field would put the password into the report.
  const isField = (el) => el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT';
  const labelOf = (el) => {
    let t = el.getAttribute('aria-label') || '';
    if (!t) {
      const ids = (el.getAttribute('aria-labelledby') || '').split(/\s+/).filter(Boolean);
      t = ids.map((id) => { const n = document.getElementById(id); return n ? n.innerText || '' : ''; }).join(' ');
    }
    if (!t && el.labels && el.labels.length) {
      t = Array.from(el.labels).map((lb) => lb.innerText || '').join(' ');
    }
    if (!t && !isField(el)) t = el.innerText || '';
    if (!t) t = el.getAttribute('alt') || el.getAttribute('placeholder') || el.getAttribute('title') || '';
    t = t.replace(/\s+/g, ' ').trim();
    return t.length > 60 ? t.slice(0, 59) + '…' : t;
  };

  const boxOf = (r) => ({
    x: Math.round(r.left),
    y: Math.round(r.top),
    w: Math.round(r.width),
    h: Math.round(r.height),
  });

  const isVisible = (el, cs, r) => {
    if (!cs || cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity) === 0) return false;
    return r.width > 0 && r.height > 0;
  };

  const isInside = (node, container) => {
    let cur = node;
    while (cur) {
      if (cur === container) return true;
      cur = cur.parentNode || cur.host || null;
    }
    return false;
  };

  const deepElementFromPoint = (x, y) => {
    let root = document;
    let hit = root.elementFromPoint(x, y);
    let guard = 0;
    while (hit && hit.shadowRoot && guard++ < 10) {
      const inner = hit.shadowRoot.elementFromPoint(x, y);
      if (!inner || inner === hit) break;
      hit = inner;
    }
    return hit;
  };

  const hasClipAncestorX = (el) => {
    let cur = el.parentElement;
    while (cur && cur !== document.documentElement && cur !== document.body) {
      const ox = getComputedStyle(cur).overflowX;
      if (ox === 'hidden' || ox === 'clip' || ox === 'auto' || ox === 'scroll') return true;
      cur = cur.parentElement;
    }
    return false;
  };

  const walk = (root, fn) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT);
    let n;
    while ((n = walker.nextNode())) {
      fn(n);
      if (n.shadowRoot) walk(n.shadowRoot, fn);
    }
  };

  const overflowEls = [];
  const brokenImages = [];
  const occluded = [];
  const clippedDialogs = [];

  const interSel = 'a[href],button:not(:disabled),input:not([type=hidden]):not(:disabled),select:not(:disabled),textarea:not(:disabled),[role=button],[role=link],[role=tab]';

  walk(document.body || document.documentElement, (el) => {
    const cs = getComputedStyle(el);
    const r = el.getBoundingClientRect();

    // 1. Broken images (may have 0x0 box if alt is empty and failed to load).
    if (el.tagName === 'IMG') {
      const src = el.currentSrc || el.getAttribute('src') || '';
      if (src && cs.display !== 'none' && cs.visibility !== 'hidden' && el.complete && el.naturalWidth === 0) {
        brokenImages.push({
          selector: tagDesc(el),
          alt: (el.getAttribute('alt') || '').slice(0, 60),
          src: src.slice(0, 200),
          box: boxOf(r),
        });
      }
    }

    if (!isVisible(el, cs, r)) return;

    // 2. Horizontal overflow offenders.
    if (overflowPx > 0 && el !== document.body && el !== document.documentElement) {
      if ((r.right > vw + 1 || r.left < -1) && !hasClipAncestorX(el)) {
        const rightOver = Math.max(0, Math.round(r.right - vw));
        const leftOver = Math.max(0, Math.round(-r.left));
        if (rightOver > 1 || leftOver > 1) {
          overflowEls.push({
            el,
            selector: tagDesc(el),
            box: boxOf(r),
            right_over: rightOver,
            left_over: leftOver,
          });
        }
      }
    }

    // 3. Occluded interactive elements in viewport.
    if (el.matches && el.matches(interSel) && cs.pointerEvents !== 'none' && r.width >= 4 && r.height >= 4) {
      const cx = r.left + r.width / 2;
      const cy = r.top + r.height / 2;
      if (cx > 1 && cx < vw - 1 && cy > 1 && cy < vh - 1) {
        const hit = deepElementFromPoint(cx, cy);
        if (hit && !isInside(hit, el)) {
          let isOwnLabel = false;
          if (el.labels) {
            for (const lb of el.labels) {
              if (isInside(hit, lb)) { isOwnLabel = true; break; }
            }
          }
          if (!isOwnLabel) {
            const hr = hit.getBoundingClientRect();
            occluded.push({
              selector: tagDesc(el),
              label: labelOf(el),
              box: boxOf(r),
              covered_by: tagDesc(hit),
              cover_box: boxOf(hr),
            });
          }
        }
      }
    }

    // 4. Clipped open dialogs / modals.
    if ((el.tagName === 'DIALOG' && el.hasAttribute('open')) || el.getAttribute('role') === 'dialog' || el.getAttribute('aria-modal') === 'true') {
      const edges = [];
      if (r.left < -2) edges.push('left ' + Math.round(r.left) + 'px');
      if (r.top < -2) edges.push('top ' + Math.round(r.top) + 'px');
      if (r.right > vw + 2) edges.push('right +' + Math.round(r.right - vw) + 'px');
      if (r.bottom > vh + 2) edges.push('bottom +' + Math.round(r.bottom - vh) + 'px');
      if (edges.length > 0) {
        clippedDialogs.push({
          selector: tagDesc(el),
          label: labelOf(el),
          box: boxOf(r),
          edges,
        });
      }
    }
  });

  // Keep leaf-most overflow elements (drop ancestors when a descendant also overflows).
  const leafOverflow = overflowEls.filter((item) =>
    !overflowEls.some((other) => other !== item && isInside(other.el, item.el))
  ).map(({ el, ...rest }) => rest);

  return {
    viewport: { w: vw, h: vh },
    scroll_width: sw,
    overflow_px: overflowPx,
    overflow_elements: leafOverflow.slice(0, 8),
    total_overflow_elements: leafOverflow.length,
    broken_images: brokenImages.slice(0, 10),
    total_broken_images: brokenImages.length,
    occluded: occluded.slice(0, 10),
    total_occluded: occluded.length,
    clipped_dialogs: clippedDialogs.slice(0, 5),
    total_clipped_dialogs: clippedDialogs.length,
  };
}
