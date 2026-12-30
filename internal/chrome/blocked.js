// Says why the page is a human check instead of content: a short reason, or
// '' for an ordinary page. A captcha widget inside a normal page (a login
// form, a comment box) is not a block.
function () {
  const host = location.hostname, path = location.pathname;
  if (/(^|\.)google\.[a-z.]+$/.test(host) && path.startsWith('/sorry')) return 'Google asks to confirm you are not a robot';
  if (/(^|\.)yandex\.[a-z.]+$/.test(host) && path.startsWith('/showcaptcha')) return 'Yandex asks to confirm you are not a robot';
  if (document.querySelector('.anomaly-modal__modal')) return 'DuckDuckGo asks to confirm you are human';
  if (/(^|\.)search\.brave\.com$/.test(host) && document.querySelector('.captcha-wrapper, .captcha-card')) return 'Brave asks to confirm you are not a robot';
  const body = ((document.body && document.body.innerText) || '').trim();
  if (body.length > 1500) return '';
  if (document.querySelector('#challenge-form, #challenge-running, #challenge-stage, script[src*="/cdn-cgi/challenge-platform/"][src*="orchestrate"]')) return 'Cloudflare is checking the browser';
  for (const f of document.querySelectorAll('iframe[src]')) {
    if (!/recaptcha|hcaptcha\.com|challenges\.cloudflare\.com|captcha-delivery\.com|arkoselabs/.test(f.src)) continue;
    const r = f.getBoundingClientRect();
    // The invisible reCAPTCHA badge (256x60) sits on ordinary pages.
    if (r.width >= 250 && r.height >= 62 && !document.querySelector('input[type=password]')) return 'the page shows a captcha';
  }
  return '';
}
