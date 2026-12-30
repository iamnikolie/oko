// Puts a downloaded page into the current blank document as inert markup: no
// scripts, no redirects, no embedded pages. Returns what the markup says about
// itself, for judging whether the text is all there without scripts.
function (b64, ctype, url) {
  const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
  const named = (s) => (s.match(/charset\s*=\s*["']?([\w-]+)/i) || [])[1];
  const cs = named(ctype) || named(new TextDecoder('latin1').decode(bytes.slice(0, 4096)).replace(/<!--[\s\S]*?-->/g, '')) || 'utf-8';
  let html;
  try { html = new TextDecoder(cs).decode(bytes); } catch (e) { html = new TextDecoder().decode(bytes); }
  if (!/html|^$/i.test(ctype.split(';')[0])) {
    return { text: html };
  }
  const d = new DOMParser().parseFromString(html, 'text/html');
  const out = { scripts: 0, noscript: '', refresh: false, shell: false, busy: 0 };
  for (const n of d.querySelectorAll('noscript')) out.noscript += ' ' + n.textContent.replace(/<style[\s\S]*?<\/style>|<[^>]+>/g, ' ');
  out.noscript = out.noscript.replace(/\s+/g, ' ').trim().slice(0, 500);
  out.scripts = d.querySelectorAll('script').length;
  out.refresh = !!d.querySelector('meta[http-equiv=refresh i]');
  d.querySelectorAll('script, noscript, template, iframe, frame, object, embed, meta[http-equiv], link, base').forEach((e) => e.remove());
  // An empty mount point is where scripts would put the page.
  out.shell = [...d.querySelectorAll('#root, #app, #__next, #__nuxt, app-root, [data-reactroot], main, [role=main]')].some((e) => e.textContent.trim().length < 40 && !e.querySelector('main, article, img'));
  const m = d.querySelector('main, [role=main], article') || d.body;
  if (m) out.busy = m.querySelectorAll('[aria-busy=true], [class*=skeleton i], [class*=spinner i], [class*=preloader i]').length;
  for (const e of d.querySelectorAll('*')) for (const a of [...e.attributes]) if (/^on/i.test(a.name) || a.name === 'autofocus') e.removeAttribute(a.name);
  const base = d.createElement('base');
  base.href = url;
  d.head.prepend(base);
  document.replaceChild(document.adoptNode(d.documentElement), document.documentElement);
  return out;
}
