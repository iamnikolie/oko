(() => {
  if (self !== top || location.origin !== __ORIGIN__ || self.__okoActionsInstalled) return;
  self.__okoActionsInstalled = true;
  const abort = new AbortController();
  self.__okoActionsStop = () => {
    abort.abort();
    delete self.__okoRecordEdit;
    delete self.__okoActionsInstalled;
  };
  const secret = el => /password|hidden|file/i.test(el.type) ||
    /password|passcode|secret|credit.card|card.number|token|cc-|one-time-code|otp|cvc|cvv/i.test(
      [el.id, el.name, el.autocomplete, el.placeholder, el.getAttribute("aria-label")].join(" "));
  const unique = css => document.querySelectorAll(css).length === 1;
  function selectors(el) {
    const tag = el.localName, out = [];
    for (const attr of ["data-testid", "id", "name", "aria-label"]) {
      const v = el.getAttribute(attr);
      if (!v || v.length > 120) continue;
      const css = tag + "[" + attr + '="' + CSS.escape(v) + '"]';
      if (unique(css)) out.push(css);
    }
    const p = [];
    for (let e = el; e && e.parentElement; e = e.parentElement) {
      p.unshift(e.localName + ":nth-child(" + (Array.from(e.parentElement.children).indexOf(e)+1) + ")");
      if (unique(p.join(" > "))) break;
    }
    if (!out.length && p.length) out.push(p.join(" > "));
    return out;
  }
  function record(event) {
    if (!event.isTrusted || !(event.target instanceof Element)) return;
    describe(event.target, event.type);
  }
  function describe(el, type) {
    let action, param;
    if (type === "click") {
      el = el.closest('button,a[href],input[type=button],input[type=submit],[role=button],[role=link],[role=tab],[role=menuitem]');
      if (!el || el.closest("[data-oko-ignore]")) return;
      action = "click";
    } else {
      if (el.matches("select[multiple]") || !el.matches("input,textarea,select") || secret(el) || el.closest("[data-oko-ignore]")) return;
      if (el.matches('input[type=checkbox],input[type=radio]')) {
        if (type !== "change") return;
        action = el.checked ? "check" : "uncheck";
      } else {
        action = el.localName === "select" ? "select" : "fill";
        param = (el.name || el.id || el.dataset.testid || "field").replace(/[^a-zA-Z0-9_]/g,"_").slice(0,48);
      }
    }
    const label = (el.getAttribute("aria-label") || el.labels?.[0]?.innerText ||
      (action === "click" ? el.innerText : "") || "").trim().slice(0,100);
    const step = {action, selectors:selectors(el), tag:el.localName, label, param, path:location.pathname};
    if(step.selectors.length) self.__okoAction(JSON.stringify(step));
  }
  // The CLI calls this in the recorder's isolated world for native edits
  // that have no trusted browser event. Page events still require isTrusted.
  self.__okoRecordEdit = el => describe(el, "change");
  for(const name of ["input","change","click"]) addEventListener(name,record,{capture:true,signal:abort.signal});
})();
