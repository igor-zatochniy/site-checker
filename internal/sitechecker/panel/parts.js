import { h, patch } from './dom.js';
import { memory, state, changed } from './store.js';

export const logo = () => h('svg', { width: 26, height: 22, viewBox: '0 0 30 26', 'aria-hidden': 'true', class: 'logo' },
  h('rect', { x: 0, y: 12, width: 5, height: 14 }),
  h('rect', { x: 8, y: 8, width: 5, height: 18 }),
  h('rect', { x: 16, y: 0, width: 5, height: 26, class: 'logo-peak' }),
  h('rect', { x: 24, y: 10, width: 5, height: 16 }));

const drawing = (size, ...shapes) => h('svg', { width: size, height: size, viewBox: '0 0 20 20', fill: 'none', 'aria-hidden': 'true', class: 'icon' }, ...shapes);
const stroke = (d) => h('path', { d, stroke: 'currentColor', 'stroke-width': 2, 'stroke-linecap': 'round', 'stroke-linejoin': 'round' });

export const icons = {
  up: () => drawing(20, h('circle', { cx: 10, cy: 10, r: 8.6, stroke: 'currentColor', 'stroke-width': 1.8 }), stroke('M6.2 10.4l2.6 2.5 5-5.6')),
  down: () => drawing(20, h('path', { d: 'M10 1.5L19 18H1z', fill: 'currentColor', stroke: 'currentColor', 'stroke-width': 1.6, 'stroke-linejoin': 'round' }), h('path', { d: 'M10 7.5v5M10 15.2v.2', stroke: '#fff', 'stroke-width': 2, 'stroke-linecap': 'round' })),
  failing: () => drawing(20, h('path', { d: 'M10 2.2L18.2 17.200H1.800z', stroke: 'currentColor', 'stroke-width': 1.8, 'stroke-linejoin': 'round' }), stroke('M10 8v4M10 14.600v.1')),
  paused: () => drawing(20, stroke('M7 5v10M13 5v10')),
  new: () => drawing(20, h('circle', { cx: 10, cy: 10, r: 8.6, stroke: 'currentColor', 'stroke-width': 1.8, 'stroke-dasharray': '3 3' })),
  close: () => drawing(20, stroke('M4 4l12 12M16 4L4 16')),
  back: () => drawing(18, stroke('M12 4l-6 6 6 6')),
  out: () => drawing(16, stroke('M7 4H4v12h12v-3M11 4h5v5M16 4l-7 7')),
  done: () => drawing(18, stroke('M4 10.500l4 4 8-9')),
};

export const hidden = (text) => h('span', { class: 'visually-hidden' }, text);

// One bar is one check. Failures reach the top, so they stand out without
// colour as well.
export function bars(points, { count = points.length, top = 0, paused = false } = {}) {
  const peak = Math.max(top, ...points.map((point) => (point.success ? point.latency_ms : 0)), 1);
  const missing = Array.from({ length: Math.max(0, count - points.length) }, () => h('span', { class: 'bar bar-none' }));
  return [...missing, ...points.map((point) => h('span', {
    class: point.success ? (paused ? 'bar bar-paused' : 'bar') : 'bar bar-bad',
    style: { height: point.success ? `${Math.max(16, Math.round((point.latency_ms / peak) * 62))}%` : '100%' },
  }))];
}

export function shell(section, content, { banner = null } = {}) {
  const open = (state.overview?.items || []).filter((item) => item.open_incident).length;
  const link = (href, name, extra) => h('a', { href, class: 'nav-link', 'aria-current': section === name ? 'page' : null }, name, extra);
  return h('div', { class: 'shell' },
    h('a', { class: 'skip', href: '#content', onClick: skipToContent }, 'Skip to the content'),
    h('header', { class: 'top' }, h('div', { class: 'wrap top-row' },
      h('a', { class: 'brand', href: '/' }, logo(), h('span', {}, 'Site Checker')),
      h('nav', { 'aria-label': 'Sections', class: 'nav' },
        link('/', 'Sites'),
        link('/incidents', 'Incidents', open ? h('span', { class: 'badge' }, String(open), hidden(' open')) : null),
        link('/report', 'Report')),
      h('div', { id: 'top-actions', class: 'top-actions' }, topAction()))),
    state.unreachable ? h('div', { class: 'notice', role: 'alert' }, h('div', { class: 'wrap' },
      state.overviewAt ? 'The server does not answer. You see the last known state; the page keeps trying.' : 'The server does not answer. The page keeps trying.')) : null,
    h('main', { id: 'content', tabindex: '-1' }, banner, h('div', { class: 'wrap main' }, content)),
    h('footer', { class: 'wrap foot' },
      h('span', {}, `Site Checker ${state.settings?.version || ''}`.trim()),
      state.settings?.contact ? h('a', { href: contactLink('Hello! I use Site Checker and have a question: '), target: '_blank', rel: 'noopener' }, `Help from ${contactName()}`) : null,
      state.authRequired ? h('button', { type: 'button', class: 'link', onClick: () => leave() }, 'Sign out') : null));
}

let topAction = () => null;
let leave = () => {};
export function setTopAction(view) {
  topAction = view;
}
export function onLeave(callback) {
  leave = callback;
}

function skipToContent(event) {
  event.preventDefault();
  document.getElementById('content').focus();
}

// Messages at the bottom of the page

let toastTimer;
export function say(text, action) {
  const box = document.getElementById('toasts');
  clearTimeout(toastTimer);
  const close = () => patch(box, []);
  patch(box, h('div', { class: 'toast', key: `${text}${Date.now()}` },
    h('span', {}, text),
    action ? h('button', { type: 'button', onClick: () => { close(); action.run(); } }, action.label) : null));
  toastTimer = setTimeout(close, action ? 10_000 : 7_000);
}

export function hush() {
  clearTimeout(toastTimer);
  patch(document.getElementById('toasts'), []);
}

export async function copy(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // Browsers allow the clipboard API only on HTTPS and localhost.
    const field = h('textarea', { class: 'visually-hidden', value: text });
    const host = document.querySelector('dialog[open]') || document.body;
    const focused = document.activeElement;
    host.append(field);
    field.select();
    const copied = document.execCommand('copy');
    field.remove();
    focused?.focus();
    return copied;
  }
}

export async function copyAndSay(text, done) {
  say(await copy(text) ? done : 'The browser did not allow copying. Select the text and copy it by hand.');
}

// The native dialog keeps focus inside, closes on Escape and returns focus.
export function openDialog(view, { drawer = false, label } = {}) {
  const dialog = h('dialog', { class: drawer ? 'dialog drawer' : 'dialog', 'aria-labelledby': label });
  const controls = { close: () => dialog.close(), update: () => patch(dialog, view(controls)) };
  dialog.addEventListener('close', () => dialog.remove());
  dialog.addEventListener('mousedown', (event) => {
    if (event.target === dialog) dialog.close();
  });
  controls.update();
  document.body.append(dialog);
  dialog.showModal();
  return controls;
}

export const closeButton = (controls) => h('button', { type: 'button', class: 'icon-button', 'aria-label': 'Close', onClick: controls.close }, icons.close());

// Offers of paid help. They follow four rules: only next to the need they
// answer, never during an outage, a closed offer never comes back, and after a
// "no" there is a month of silence.
const SILENCE = 30 * 24 * 60 * 60 * 1000;

export const contactName = () => state.settings?.contact?.name || 'the author';

export function contactLink(message) {
  const url = state.settings?.contact?.url;
  if (!url) return null;
  const text = encodeURIComponent(message);
  if (url.startsWith('mailto:')) return `${url}${url.includes('?') ? '&' : '?'}subject=Site%20Checker&body=${text}`;
  if (/^https:\/\/(t|telegram)\.me\/[^/?]+$/.test(url)) return `${url}?text=${text}`;
  return url;
}

export function offer({ name, title, text, message }) {
  if (!state.settings?.contact || memory.get(`closed.${name}`) || Date.now() < Number(memory.get('offers-after'))) return null;
  const close = () => {
    memory.set(`closed.${name}`, '1');
    memory.set('offers-after', String(Date.now() + SILENCE));
    changed();
  };
  return h('aside', { class: 'offer', 'aria-label': title, key: `offer-${name}` },
    h('div', {}, h('strong', {}, title), h('p', {}, text)),
    h('div', { class: 'offer-actions' },
      h('a', { class: 'button', href: contactLink(message), target: '_blank', rel: 'noopener' }, `Ask ${contactName()}`),
      h('button', { type: 'button', class: 'button quiet', onClick: close }, 'No, thanks')));
}

export function openAlertsHelp() {
  const setting = "ALERT_WEBHOOK_URL='https://your-webhook-address'";
  const command = 'docker compose --profile alerts up --build -d';
  let copied = '';
  const code = (text, controls) => h('div', { class: 'code' }, h('code', {}, text),
    h('button', { type: 'button', onClick: async () => { copied = await copy(text) ? text : ''; controls.update(); } }, copied === text ? 'Copied' : 'Copy'));
  openDialog((controls) => [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'alerts-title' }, 'Get a message when a site goes down'), closeButton(controls)),
    h('p', {}, 'Site Checker sends each outage to one web address, a webhook. n8n, Make or your own script turns it into a Telegram, Slack or email message.'),
    h('ol', { class: 'steps' },
      h('li', {}, 'Create a webhook in n8n or Make and copy its address.'),
      h('li', {}, 'On the server, put the address into the .env file:', code(setting, controls)),
      h('li', {}, 'Restart Site Checker there:', code(command, controls))),
    state.settings?.contact ? h('div', { class: 'offer' },
      h('div', {}, h('strong', {}, 'Rather not touch the server?'), h('p', {}, `${contactName()} connects Telegram, Slack or email for you.`)),
      h('div', { class: 'offer-actions' }, h('a', { class: 'button', target: '_blank', rel: 'noopener', href: contactLink('Hello! Please connect Site Checker messages for me. I want them in: ') }, `Ask ${contactName()}`))) : null,
  ], { label: 'alerts-title' });
}
