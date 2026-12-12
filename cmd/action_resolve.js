(st) => {
  const name = el => (el.getAttribute("aria-label") || el.labels?.[0]?.innerText ||
    (st.action === "click" ? el.innerText : "") || "").trim().slice(0,100);
  const match = el => {
    if (el.localName !== st.tag || (st.label && name(el) !== st.label) || el.closest("[data-oko-ignore]")) return false;
    if (st.action === "click")
      return el.matches('button,a[href],input[type=button],input[type=submit],[role=button],[role=link],[role=tab],[role=menuitem]');
    if (/password|passcode|secret|credit.card|card.number|token|cc-|one-time-code|otp|cvc|cvv/i.test([el.id,el.name,el.autocomplete,el.placeholder,el.getAttribute("aria-label")].join(" "))) return false;
    if (st.action === "select") return el.matches("select:not([multiple])");
    if (st.action === "check" || st.action === "uncheck") return el.matches("input[type=checkbox],input[type=radio]");
    return el.matches("textarea,input") && !/^(password|hidden|file|radio|checkbox|submit|button|reset|image)$/.test(el.type);
  };
  let resolved;
  for (const [index,css] of st.selectors.entries()) {
    let matches;
    try { matches = document.querySelectorAll(css); } catch { continue; }
    if (matches.length !== 1 || !match(matches[0])) continue;
    if (resolved && resolved.el !== matches[0]) return null;
    resolved ||= {css,index,el:matches[0]};
  }
  if (resolved) return {css:resolved.css,index:resolved.index};
  if (!st.label) return null;
  const matches = Array.from(document.getElementsByTagName(st.tag)).filter(match);
  if (matches.length !== 1) return null;
  const el = matches[0];
  for (const attr of ["data-testid","id","name","aria-label"]) {
    if (!el.getAttribute(attr)) continue;
    const css = el.localName + "["+attr+'="'+CSS.escape(el.getAttribute(attr))+'"]';
    if (document.querySelectorAll(css).length === 1) return {css,index:-1};
  }
  return null;
}
