import { h } from './dom.js';
import { api } from './api.js';
import { state, changed } from './store.js';
import { logo } from './parts.js';

const form = { key: '', visible: false, remember: true, error: '', busy: false };

// People paste the whole line from .env, so accept it with the name and quotes.
export function cleanKey(text) {
  return text.trim().replace(/^(export\s+)?API_KEY\s*=\s*/, '').replace(/^(['"])(.*)\1$/, '$2').trim();
}

async function signIn(event, enter) {
  event.preventDefault();
  if (form.busy) return;
  const key = cleanKey(form.key);
  if (!key) return fail('Enter the password.');
  form.busy = true;
  form.error = '';
  changed();
  try {
    await api.signIn(key, form.remember);
    Object.assign(form, { key: '', visible: false, busy: false });
    enter();
  } catch (error) {
    form.busy = false;
    if (error.status === 401) fail('Wrong password. Check that you copied all of it.');
    else if (error.status === 429) fail('Too many wrong passwords at the moment. Try again in a few seconds.');
    else if (error.status === 403) fail('The server refused the request. Open the panel at its own address and try again.');
    else fail('The server does not answer. Check the connection and try again.');
  }
}

function fail(text) {
  form.error = text;
  changed();
  queueMicrotask(() => document.getElementById('key')?.focus());
}

const isExposed = () => location.protocol === 'http:' && !/^(localhost|127\.|\[::1\])/.test(location.hostname);

// A quiet week with one outage. The heights are fixed so that the picture
// stays the same on every visit.
const PICTURE = [34, 41, 30, 44, 38, 29, 47, 36, 42, 33, 39, 28, 45, 37, 31, 43, 35, 40, 27, 46, 32, 38, 100, 100, 100, 100, 41, 34, 44, 30, 37, 42, 29, 45, 36, 40, 33, 39];

export function loginView(enter) {
  return h('main', { class: 'login' },
    h('section', { class: 'login-story' },
      h('div', { class: 'brand' }, logo(), h('span', {}, 'Site Checker')),
      h('div', { class: 'login-pitch' },
        h('p', { class: 'display' }, 'Know a site is down before your client calls'),
        h('p', {}, 'Every site you look after, checked around the clock.')),
      h('div', { class: 'login-bars', 'aria-hidden': 'true' }, PICTURE.map((height, index) =>
        h('span', { class: height === 100 ? 'peak' : null, style: { height: `${height}%`, 'animation-delay': `${index * 14}ms` } })))),
    h('div', { class: 'login-side' },
      h('form', { class: 'login-form', novalidate: true, onSubmit: (event) => signIn(event, enter) },
        h('h1', {}, 'Sign in'),
        state.sessionEnded ? h('p', { class: 'note' }, 'Your session has ended. After you sign in, you return to the same page.') : null,
        // Password managers need a user name to save the key under.
        h('input', { type: 'text', name: 'username', autocomplete: 'username', value: 'site-checker', hidden: true, readonly: true, tabindex: '-1', 'aria-hidden': 'true' }),
        h('div', { class: 'field' },
          h('label', { for: 'key' }, 'Password'),
          h('div', { class: 'with-button' },
            h('input', {
              id: 'key', name: 'password', type: form.visible ? 'text' : 'password', autocomplete: 'current-password',
              autocapitalize: 'off', spellcheck: 'false', autofocus: true, value: form.key,
              'aria-invalid': form.error ? 'true' : null, 'aria-describedby': 'key-error',
              onInput: (event) => { form.key = event.target.value; if (form.error) { form.error = ''; changed(); } },
            }),
            h('button', { type: 'button', 'aria-pressed': String(form.visible), 'aria-label': 'Show the password', onClick: () => { form.visible = !form.visible; changed(); } }, form.visible ? 'Hide' : 'Show')),
          h('span', { id: 'key-error', class: 'error', role: 'alert' }, form.error)),
        h('label', { class: 'check' },
          h('input', { type: 'checkbox', checked: form.remember, onChange: (event) => { form.remember = event.target.checked; } }),
          h('span', {}, 'Keep me signed in for 30 days')),
        h('button', { type: 'submit', class: 'button big' }, form.busy ? 'Signing in' : 'Sign in'),
        isExposed() ? h('p', { class: 'note' }, 'This page is open without HTTPS, so others on the network can read the password. Turn on HTTPS on the server first.') : null,
        h('details', {},
          h('summary', {}, 'Where do I find the password?'),
          h('p', {}, 'The installation showed it once. To see it again, run on the server: ', h('code', {}, 'sudo site-checker password')),
          h('p', {}, 'With Docker it is the line API_KEY in the .env file. If someone installed Site Checker for you, ask them.')))));
}
