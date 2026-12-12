// Run with @playwright/test. Supply test data through OKO_QA_PARAM_<name>.
import { test, expect } from '@playwright/test';

const spec = __SPEC__;
test(spec.title, async ({browser}) => {
  const values = {run_id: String(Date.now()), case_id: spec.id};
  const budget = spec.timeout || 10000;
  test.setTimeout(budget * (spec.steps.length + 2));
  const verify = expect.configure({ timeout: budget });
  const substitute = s => (s || '').replace(/\{\{([A-Za-z][A-Za-z0-9_]*)\}\}/g, (_, name) => {
    const value = values[name] ?? process.env['OKO_QA_PARAM_' + name];
    if (value === undefined) throw Error('Provide OKO_QA_PARAM_' + name);
    return value;
  });
  const steps = spec.steps.map(s => ({ ...s, target:substitute(s.target),
    value:substitute(s.value), args:(s.args || []).map(substitute) }));
  const origin = new URL(spec.base).origin;
  const pages = new Map();
  let role = spec.role;
  async function perform(s) {
    role = s.role || role;
    if (!pages.has(role)) {
      const context = await browser.newContext();
      context.setDefaultTimeout(budget);
      pages.set(role, await context.newPage());
    }
    const p = pages.get(role);
    const get = t => t.startsWith('text=') ? p.getByText(t.slice(5)) : p.locator('css=' + t);
    const guard = () => expect(new URL(p.url()).origin).toBe(origin);
    const url = t => { const u = new URL(t, spec.base); expect(u.origin).toBe(origin); return u.href; };
    if (s.action !== 'open') guard();
    const [arg, target, wanted] = s.args;
    const field = s.target && get(s.target);
    if (s.label) await verify(field).toHaveAccessibleName(s.label);
    switch (s.action) {
      case 'open': await p.goto(url(s.target)); break;
      case 'reload': await p.reload(); break;
      case 'click': {
        const name = await field.evaluate(el => [el.innerText, el.title, el.getAttribute('aria-label'), el.getAttribute('value')].join(' '));
        if (__RISK__.test(name)) throw Error('Review potentially destructive action');
        await field.click(); break;
      }
      case 'hover': await field.hover(); break;
      case 'fill': {
        const kind = await field.evaluate(el => el.localName === 'select' ? 'select' : el.type);
        if (kind === 'select') {
          const index = await field.evaluate((el,v) => (__OPTION__).call(el,v), s.value);
          expect(index).toBeGreaterThanOrEqual(0);
          await field.selectOption({index});
          expect(await field.evaluate(el => el.selectedIndex)).toBe(index);
        } else if (['checkbox','radio'].includes(kind)) {
          if (!/^(true|false|1|0|yes|no|on|off|checked|unchecked|y|n)$/i.test(s.value)) throw Error('Invalid checkbox state');
          await field.setChecked(/^(true|1|yes|on|checked|y)$/i.test(s.value));
        } else {
          await field.fill(s.value);
          await verify(field).toHaveValue(s.value);
        }
        break;
      }
      case 'type':
        if (field) await field.focus();
        await p.keyboard.insertText(s.value);
        if (arg === 'submit') {
          if (field) await verify(field).toBeFocused();
          await p.keyboard.press('Enter');
        }
        break;
      case 'press': for (const key of s.args) await p.keyboard.press(key); break;
      case 'wait':
        if (field) await verify(field).toBeVisible();
        if (arg) await verify.poll(async () => (await p.locator('body').innerText()).toLowerCase()).toContain(arg.toLowerCase());
        if (target) await verify.poll(() => p.url()).toContain(target);
        if (wanted) await verify(get(wanted)).toBeHidden();
        break;
      case 'assert':
        switch (arg) {
          case 'visible': await verify(get(target)).toBeVisible(); break;
          case 'hidden': await verify(get(target)).toBeHidden(); break;
          case 'enabled': await verify(get(target)).toBeEnabled(); break;
          case 'disabled': await verify(get(target)).toBeDisabled(); break;
          case 'checked': await verify(get(target)).toBeChecked(); break;
          case 'unchecked': await verify(get(target)).toBeChecked({checked:false}); break;
          case 'text': await verify.poll(() => p.locator('body').innerText()).toContain(target); break;
          case 'url': await verify.poll(() => p.url()).toContain(target); break;
          case 'count': await verify(get(target)).toHaveCount(Number(wanted)); break;
          case 'value': await verify(get(target)).toHaveValue(wanted); break;
          default: throw Error('Unsupported assertion');
        }
        break;
      default: throw Error('Unsupported step');
    }
    guard();
  }
  const attempt = s => test.step(s.name || s.action, () => perform(s));
  const errors = [];
  try {
    for (const s of steps.slice(0, spec.cleanup)) await attempt(s);
  } catch (e) {
    errors.push(e);
  } finally {
    try {
      for (const s of steps.slice(spec.cleanup)) {
        try { await attempt(s); } catch (e) { errors.push(e); }
      }
      if (errors.length === 1) throw errors[0];
      if (errors.length) throw new AggregateError(errors, 'Case and cleanup failures');
    }
    finally { for (const p of pages.values()) await p.context().close(); }
  }
});

