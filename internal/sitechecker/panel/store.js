import { api } from './api.js';
import { since, time } from './format.js';

export const QUARTER = 15 * 60_000;
export const QUARTERS = 96; // in 24 hours

export const state = {
  phase: 'loading', // loading, login, ready
  authRequired: true,
  sessionEnded: false,
  settings: null,
  overview: null,
  overviewAt: null,
  recentIncidents: [],
  clients: null, // who the sites belong to
  day: null, // the last 24 hours of every site
  latest: null, // more checks of the only site that is down
  unreachable: false,
  busy: new Set(), // monitor ids with a check that a person started
};

let render = () => {};
let scheduled = false;
export function onChange(callback) {
  render = callback;
}
export function changed() {
  if (scheduled) return;
  scheduled = true;
  queueMicrotask(() => {
    scheduled = false;
    render();
  });
}

// Small per-browser choices, such as a closed hint. The panel works without
// them, so a browser that refuses storage is fine.
export const memory = {
  get(name) {
    try {
      return localStorage.getItem(`site-checker.${name}`);
    } catch {
      return null;
    }
  },
  set(name, value) {
    try {
      localStorage.setItem(`site-checker.${name}`, value);
    } catch {
      // Nothing to do: the choice lasts until the page closes.
    }
  },
};

export function statusOf(item) {
  const { monitor, open_incident: incident } = item;
  if (!monitor.enabled) return 'paused';
  const last = time(monitor.last_checked_at);
  if (last && incident) return incident.failure_count >= threshold() ? 'down' : 'failing';
  // Without fresh checks nobody knows how the site is now, so an old good
  // result must not look like a site that is up.
  const unseen = last ? roundsMissed(monitor, last) : !monitor.signal;
  if (unseen && (isLate(monitor) || state.overview?.offline)) return 'unknown';
  // Right after a pause or a settings change, the last result says nothing
  // about the site as it is now.
  return !last || monitor.last_error || roundsMissed(monitor, last) ? 'new' : 'up';
}

export const threshold = () => Math.max(1, state.settings?.alerts.failure_threshold || 3);

// A check is late when two whole rounds were missed. If every site is late,
// the checks themselves have stopped, and "all up" would be a false promise.
export const isLate = (monitor) => monitor.enabled && roundsMissed(monitor, monitor.updated_at);

const roundsMissed = (monitor, last) =>
  Date.now() - time(last) > (monitor.interval_seconds * 2 + monitor.timeout_seconds + 90) * 1000;

// On a person's own computer there is no server to talk about.
export const onDesktop = () => Boolean(state.settings?.desktop);

// An outage that somebody took without a name belongs to this browser if the
// button was pressed here.
const TOOK = 'took';
const KEPT = 50;
const mark = (incident) => `${incident.id} ${incident.acknowledged_at}`;
export const tookHere = (incidents) => memory.set(TOOK, [...incidents.map(mark), ...(memory.get(TOOK) || '').split(',')].slice(0, KEPT).join());

// The person who takes care of an outage: a name, "You", or "Somebody".
export const personOf = (incident) => incident.acknowledged_by || (onDesktop() || (memory.get(TOOK) || '').split(',').includes(mark(incident)) ? 'You' : 'Somebody');

// Who takes care of an outage, in words for the middle of a sentence.
export function takenBy(incident) {
  if (!time(incident?.acknowledged_at)) return '';
  if (incident.acknowledged_by) return `${incident.acknowledged_by} is on it`;
  return personOf(incident) === 'You' ? 'you are on it' : 'somebody is on it';
}

// "Igor is on it since 11:20"
export const takenSince = (incident) => (takenBy(incident) ? `${takenBy(incident)} since ${since(time(incident.acknowledged_at))}` : '');

export const findSite = (id) => state.overview?.items.find((item) => item.monitor.id === id);

let refreshing = null;
export function refresh() {
  refreshing ??= load().finally(() => {
    refreshing = null;
    changed();
  });
  return refreshing;
}

async function load() {
  try {
    const [overview, incidents] = await Promise.all([api.overview(), api.incidents('', 100)]);
    state.overview = overview;
    state.overviewAt = new Date();
    state.recentIncidents = incidents.items;
    state.unreachable = false;
  } catch (error) {
    if (error.status !== 401) state.unreachable = true;
    return;
  }
  // The panel is useful without these, so they may fail on their own.
  await Promise.all([loadDay(), loadLatest(), loadClients()].map((part) => part.catch(() => {})));
}

async function loadClients() {
  if (state.settings?.reports) state.clients = (await api.clients()).items;
}

const DAY_REFRESH = 60_000;
async function loadDay() {
  // The first result of a new site shows up at once.
  const ids = state.overview.items.map((item) => `${item.monitor.id}${item.stats.checks_total ? '' : '?'}`).join();
  if (state.day?.ids === ids && Date.now() - state.day.at < DAY_REFRESH) return;
  const to = new Date(Math.ceil(Date.now() / QUARTER) * QUARTER);
  const from = new Date(to - QUARTERS * QUARTER);
  const report = await api.report({ from, to, buckets: QUARTERS });
  state.day = { ids, at: Date.now(), from, to, sites: new Map(report.items.map(({ monitor, buckets }) => [monitor.id, buckets])) };
}

async function loadLatest() {
  const down = state.overview.items.filter((item) => statusOf(item) === 'down');
  const id = down.length === 1 ? down[0].monitor.id : null;
  if (!id) state.latest = null;
  else state.latest = { id, checks: (await api.checks(id, QUARTERS)).items.reverse() };
}

// A check or a pause changes the picture of the day at once.
export const forgetDay = () => {
  if (state.day) state.day.at = 0;
};

const pause = (span) => new Promise((resolve) => setTimeout(resolve, span));

// Starts a check and waits for its result. Checks run in a queue, so the
// result arrives a little later than the answer to the request.
export async function checkNow(monitor) {
  if (state.busy.has(monitor.id)) return null;
  state.busy.add(monitor.id);
  changed();
  try {
    const previous = (await api.checks(monitor.id, 1)).items[0]?.id;
    await api.checkNow(monitor.id);
    const start = Date.now();
    // A failed check asks other countries and then tries once more from here.
    const patience = state.settings?.other_places ? monitor.timeout_seconds * 2 + 45 : monitor.timeout_seconds + 20;
    while (Date.now() < start + patience * 1000) {
      await pause(700);
      // A computer without internet skips checks, so there is nothing to wait for.
      if (onDesktop() && Date.now() - state.overviewAt > 3000) await refresh();
      if (state.overview?.offline && state.overviewAt > start + monitor.timeout_seconds * 1000) return null;
      const latest = (await api.checks(monitor.id, 1)).items[0];
      if (latest && latest.id !== previous) return latest;
    }
    return null;
  } finally {
    state.busy.delete(monitor.id);
    changed();
  }
}

export const noResult = (fallback) => (state.overview?.offline ? `${onDesktop() ? 'This computer' : 'The server'} is offline, so nothing was checked.` : fallback);

// Runs a task for each item, a few at a time, and keeps the order of results.
export async function inParallel(items, task, width = 4) {
  const results = new Array(items.length);
  let next = 0;
  const lane = async () => {
    while (next < items.length) {
      const index = next++;
      try {
        results[index] = { value: await task(items[index]) };
      } catch (error) {
        results[index] = { error };
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(width, items.length) }, lane));
  return results;
}
