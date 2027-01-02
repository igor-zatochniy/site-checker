import { h, patch } from './dom.js';
import { api, whenSignedOut } from './api.js';
import * as format from './format.js';
import { state, changed, onChange, onDesktop, refresh, statusOf } from './store.js';
import { hush, onLeave, onSearch, setNotice, setTools, setTopAction } from './parts.js';
import { openCommands } from './command.js';
import { alertsNotice } from './alerts.js';
import { canBeWatched, hasCopies, openData, openWatch } from './data.js';
import { loginView } from './login.js';
import { openAdd, sitesView, timerParts } from './sites.js';
import { load as loadSite, siteView } from './site.js';
import { load as loadIncidents, incidentsView } from './incidents.js';
import { reportView } from './report.js';
import { load as loadReports, monthlyView } from './monthly.js';
import { clients, clientsView, openClient } from './clients.js';

const VISIBLE_REFRESH = 15_000;
const HIDDEN_REFRESH = 60_000;

function route() {
  const [, section, id] = location.pathname.split('/');
  if (section === 'sites' && id) return { name: 'site', id: decodeURIComponent(id) };
  return { name: section || 'sites' };
}

function navigate(address) {
  history.pushState(null, '', address);
  hush();
  open();
  render();
  arrive();
}

// The archive of the reports is read when its page opens.
function open() {
  if (route().name === 'reports') loadReports();
}

// A new page starts at the top, with the focus on its heading, so that a
// screen reader says where the person is.
function arrive() {
  window.scrollTo(0, 0);
  document.querySelector('#app h1')?.focus({ preventScroll: true });
}

function view() {
  if (state.phase === 'loading') return h('p', { class: 'loading loading-page' }, state.unreachable ? 'The server does not answer. The page keeps trying.' : '');
  if (state.phase === 'login') return loginView(enter);
  const { name, id } = route();
  if (name === 'site') return siteView(id, navigate);
  if (name === 'clients') return clientsView();
  if (name === 'incidents') return incidentsView();
  if (name === 'report') return reportView(location.search);
  if (name === 'reports') return monthlyView();
  return sitesView();
}

function render() {
  patch(document.getElementById('app'), view());
  const troubled = state.phase === 'ready' ? (state.overview?.items || []).filter((item) => statusOf(item) === 'down') : [];
  const titles = { sites: 'Sites', site: 'Site', clients: 'Clients', incidents: 'Incidents', report: 'Report', reports: 'Monthly reports' };
  const here = route();
  const site = here.name === 'site' && state.overview?.items.find((item) => item.monitor.id === here.id);
  const section = state.phase === 'login' ? 'Sign in' : site ? format.siteName(site.monitor.url) : titles[here.name];
  // The tab itself says that something is wrong, even in the background.
  document.title = troubled.length
    ? `(${troubled.length}) ${troubled.length === 1 ? `${format.siteName(troubled[0].monitor.url)} is down` : 'sites are down'}, Site Checker`
    : `${section}, Site Checker`;
  // The frame of a window without tabs takes the colour of the banner.
  const tone = document.querySelector('.shell')?.className.match(/tone-(\w+)/)?.[1];
  document.querySelector('meta[name=theme-color]').content = { up: '#2137e8', down: '#ff6b2c', failing: '#ffd3bf', late: '#10132b' }[tone] || getComputedStyle(document.body).backgroundColor;
  const icon = document.querySelector('link[rel=icon]');
  const wanted = troubled.length ? '/assets/icon-down.svg' : '/assets/icon.svg';
  if (icon.getAttribute('href') !== wanted) icon.setAttribute('href', wanted);
}

async function enter() {
  state.phase = 'ready';
  state.sessionEnded = false;
  changed();
  try {
    state.settings = await api.settings();
  } catch {
    // The next refresh retries; the panel shows what it has.
  }
  open();
  await refresh();
  arrive();
}

whenSignedOut(() => {
  if (state.phase !== 'ready') return;
  document.querySelector('dialog[open]')?.close();
  Object.assign(state, { phase: 'login', sessionEnded: true });
  changed();
});

onLeave(async () => {
  try {
    await api.signOut();
  } finally {
    Object.assign(state, { phase: 'login', sessionEnded: false, overview: null, overviewAt: null, recentIncidents: [], clients: null, day: null, latest: null });
    history.replaceState(null, '', '/');
    changed();
  }
});

setNotice(alertsNotice);
onSearch(() => openCommands(navigate));
setTools(() => [
  hasCopies() ? h('button', { type: 'button', class: 'link', onClick: openData }, 'Your data') : null,
  canBeWatched() ? h('button', { type: 'button', class: 'link', onClick: openWatch }, 'Watch this server') : null,
]);
setTopAction(() => {
  if (route().name === 'clients') return clients().length ? h('button', { type: 'button', class: 'button', onClick: () => openClient() }, 'Add a client') : null;
  return state.overview?.items.length ? h('button', { type: 'button', class: 'button', onClick: openAdd }, 'Add sites') : null;
});

document.addEventListener('click', (event) => {
  const link = event.target.closest?.('a[href^="/"]');
  if (!link || link.target || event.defaultPrevented || event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  navigate(link.getAttribute('href'));
});

document.addEventListener('keydown', (event) => {
  // By the place of the key, so that it works in every keyboard layout.
  if ((event.ctrlKey || event.metaKey) && !event.shiftKey && !event.altKey && event.code === 'KeyK' && state.phase === 'ready' && state.overview?.items.length) {
    event.preventDefault();
    if (!document.querySelector('dialog[open]')) openCommands(navigate);
    return;
  }
  if (state.phase !== 'ready' || event.metaKey || event.ctrlKey || event.altKey || document.querySelector('dialog[open]')) return;
  if (event.target.closest('input, textarea, select, [contenteditable]')) return;
  const find = document.getElementById('find');
  if (event.key === '/' && find) {
    event.preventDefault();
    find.focus();
  } else if (event.key === 'n' && state.overview?.items.length) {
    event.preventDefault();
    openAdd();
  }
});

window.addEventListener('popstate', () => { open(); render(); arrive(); });

// On a person's own computer the settings also change in the menu by the clock,
// and an update can replace the program while its page is open.
let pageVersion = null;
async function lookAtSettings() {
  const before = state.settings;
  const settings = await api.settings().catch(() => null);
  if (!settings) return;
  pageVersion ??= (before || settings).version;
  if (pageVersion !== settings.version && !document.querySelector('dialog[open]')) location.reload();
  if (state.settings === before) state.settings = settings;
}

async function tick() {
  if (state.phase === 'loading') await begin();
  else if (state.phase === 'ready') {
    if (!state.settings || onDesktop()) await lookAtSettings();
    await refresh();
    const { name } = route();
    if (!document.hidden && name === 'site') await loadSite();
    if (!document.hidden && name === 'incidents') await loadIncidents();
    if (!document.hidden && name === 'reports') await loadReports();
  }
}

let timer;
function plan() {
  clearTimeout(timer);
  timer = setTimeout(async () => {
    await tick();
    plan();
  }, document.hidden ? HIDDEN_REFRESH : VISIBLE_REFRESH);
}

document.addEventListener('visibilitychange', async () => {
  if (!document.hidden) await tick();
  plan();
});

async function begin() {
  try {
    const session = await api.session();
    state.unreachable = false;
    state.authRequired = session.auth_required;
    if (session.authenticated) await enter();
    else {
      state.phase = 'login';
      render();
      document.getElementById('key').focus();
    }
  } catch {
    state.unreachable = true;
  }
  changed();
}

// The time of an outage runs without drawing the whole page every second.
setInterval(() => {
  for (const node of document.querySelectorAll('[data-since]')) patch(node, timerParts(Date.now() - Number(node.dataset.since)));
}, 1000);

onChange(render);
begin();
plan();
// Relative times such as "12 seconds ago" stay true between refreshes.
setInterval(() => { if (!document.hidden && state.phase === 'ready' && route().name !== 'report') changed(); }, 5_000);
