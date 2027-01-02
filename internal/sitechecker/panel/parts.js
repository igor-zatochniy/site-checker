import { h, patch } from './dom.js';
import { clock } from './format.js';
import { memory, state, changed, onDesktop } from './store.js';

export const logo = () => h('svg', { width: 26, height: 22, viewBox: '0 0 30 26', 'aria-hidden': 'true', class: 'logo' },
  h('rect', { x: 0, y: 12, width: 5, height: 14 }),
  h('rect', { x: 8, y: 8, width: 5, height: 18 }),
  h('rect', { x: 16, y: 0, width: 5, height: 26, class: 'logo-peak' }),
  h('rect', { x: 24, y: 10, width: 5, height: 16 }));

const drawing = (size, ...shapes) => h('svg', { width: size, height: size, viewBox: '0 0 20 20', fill: 'none', 'aria-hidden': 'true', class: 'icon' }, ...shapes);
const stroke = (d) => h('path', { d, stroke: 'currentColor', 'stroke-width': 2, 'stroke-linecap': 'round', 'stroke-linejoin': 'round' });

export const icons = {
  up: () => drawing(20, h('circle', { cx: 10, cy: 10, r: 8.6, stroke: 'currentColor', 'stroke-width': 1.8 }), stroke('M6.2 10.4l2.6 2.5 5-5.6')),
  down: () => drawing(20, h('path', { d: 'M10 1.5L19 18H1z', fill: 'currentColor', stroke: 'currentColor', 'stroke-width': 1.6, 'stroke-linejoin': 'round' }), h('path', { d: 'M10 7.5v5M10 15.2v.2', class: 'icon-cut', 'stroke-width': 2, 'stroke-linecap': 'round' })),
  failing: () => drawing(20, h('path', { d: 'M10 2.2L18.2 17.200H1.800z', stroke: 'currentColor', 'stroke-width': 1.8, 'stroke-linejoin': 'round' }), stroke('M10 8v4M10 14.600v.1')),
  paused: () => drawing(20, stroke('M7 5v10M13 5v10')),
  unknown: () => drawing(20, h('circle', { cx: 10, cy: 10, r: 8.6, stroke: 'currentColor', 'stroke-width': 1.8 }), stroke('M7.700 7.800a2.400 2.400 0 1 1 3.300 2.200c-.7.3-1 .8-1 1.500M10 14.300v.1')),
  person: () => drawing(20, h('circle', { cx: 10, cy: 6.5, r: 3.6, stroke: 'currentColor', 'stroke-width': 1.8 }), stroke('M3.200 17.600c.8-3.400 3.400-5.100 6.800-5.100s6 1.700 6.800 5.100')),
  new: () => drawing(20, h('circle', { cx: 10, cy: 10, r: 8.6, stroke: 'currentColor', 'stroke-width': 1.8, 'stroke-dasharray': '3 3' })),
  close: () => drawing(20, stroke('M4 4l12 12M16 4L4 16')),
  back: () => drawing(18, stroke('M12 4l-6 6 6 6')),
  out: () => drawing(16, stroke('M7 4H4v12h12v-3M11 4h5v5M16 4l-7 7')),
  again: () => drawing(20, stroke('M16.4 10.6a6.5 6.5 0 1 1-1.5-4.8'), stroke('M15.6 2.4v3.7h-3.7')),
  resume: () => drawing(20, stroke('M7 4.500l8.500 5.500L7 15.500z')),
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
  // The top of the page takes the colour of the banner below it.
  const hero = banner?.classList.contains('hero') ? banner : banner?.querySelector('.hero');
  const tone = hero && !state.unreachable && !notice() ? [...hero.classList].find((name) => /^hero-(up|down|failing|late|paused)$/.test(name)) : null;
  const open = (state.overview?.items || []).filter((item) => item.open_incident).length;
  const link = (href, name, extra) => h('a', { href, class: 'nav-link', 'aria-current': section === name ? 'page' : null }, name, extra);
  return h('div', { class: `shell${tone ? ` ${tone.replace('hero', 'tone')}` : ''}` },
    h('a', { class: 'skip', href: '#content', onClick: skipToContent }, 'Skip to the content'),
    h('header', { class: 'top' }, h('div', { class: 'wrap top-row' },
      h('a', { class: 'brand', href: '/' }, logo(), h('span', {}, 'Site Checker')),
      h('nav', { 'aria-label': 'Sections', class: 'nav' },
        link('/', 'Sites'),
        state.settings?.reports ? link('/clients', 'Clients') : null,
        link('/incidents', 'Incidents', open ? h('span', { class: 'badge' }, String(open), hidden(' open')) : null),
        link('/report', 'Report')),
      h('div', { id: 'top-actions', class: 'top-actions' }, topAction()))),
    state.unreachable ? unreachable(banner) : notice(),
    h('main', { id: 'content', tabindex: '-1' }, banner, h('div', { class: 'wrap main' }, content)),
    h('footer', { class: 'wrap foot' },
      h('span', {}, `Site Checker ${state.settings?.version || ''}`.trim()),
      state.settings?.contact ? h('a', { href: contactLink('Hello! I use Site Checker and have a question: '), target: '_blank', rel: 'noopener' }, `Help from ${contactName()}`) : null,
      tools(),
      state.overview?.items.length ? h('button', { type: 'button', class: 'link', onClick: () => search() }, 'Search and actions', h('span', { class: 'for-keyboard' }, `, ${/Mac/.test(navigator.platform) ? '⌘' : 'Ctrl'} K`)) : null,
      state.authRequired ? h('button', { type: 'button', class: 'link', onClick: () => leave() }, 'Sign out') : null));
}

// The banner of the first page says the same on a person's own computer.
function unreachable(banner) {
  if (onDesktop() && banner) return null;
  const text = onDesktop() ? 'Site Checker is closed, so nobody checks your sites. Start it again, and this page goes on by itself.'
    : `The server does not answer. ${state.overviewAt ? `You see how the sites were at ${clock(state.overviewAt)}, not how they are now. The page` : 'The page'} keeps trying.`;
  return h('div', { class: 'notice', role: 'alert' }, h('div', { class: 'wrap' }, text));
}

let topAction = () => null;
let notice = () => null;
let tools = () => null;
let leave = () => {};
let search = () => {};
export function setTopAction(view) {
  topAction = view;
}
export function setNotice(view) {
  notice = view;
}
export function setTools(view) {
  tools = view;
}
export function onSearch(callback) {
  search = callback;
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
export function openDialog(view, { drawer = false, name = drawer ? 'drawer' : '', label, onClose } = {}) {
  const dialog = h('dialog', { class: `dialog ${name}`.trim(), 'aria-labelledby': label });
  const controls = { close: () => dialog.close(), update: () => patch(dialog, view(controls)) };
  dialog.addEventListener('close', () => {
    dialog.remove();
    onClose?.();
  });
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
