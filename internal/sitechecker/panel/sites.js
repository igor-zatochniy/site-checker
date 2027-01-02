import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { QUARTER, state, changed, refresh, checkNow, forgetDay, inParallel, statusOf, takenBy, takenSince, threshold, isLate, memory, onDesktop, noResult } from './store.js';
import { bars, closeButton, hidden, icons, offer, openDialog, say, shell } from './parts.js';
import { connected, openAlerts, trouble } from './alerts.js';
import { absencesSince, absentText, coverage, dayAxis, dayOf, outagesSince, share, sharedDay, siteDay } from './day.js';
import { openNote } from './note.js';
import { hasCopies, openData } from './data.js';
import { troubles } from './trouble.js';
import { explain } from './places.js';
import { duty, dutyButton } from './duty.js';
import { hasSignals, lastSignal, openSignal, silence, waitOf } from './signal.js';
import { clients, groupSites, groupsSites, hasClients, openClient, ownerOf, summary } from './clients.js';

const list = { filter: 'all', query: '', sort: 'status', direction: 1, picked: new Set() };

export const ORDER = { down: 0, failing: 1, unknown: 2, new: 3, up: 4, paused: 5 };
export const LABELS = { down: 'Down', failing: 'Failing', unknown: 'Unknown', new: 'Checking', up: 'Up', paused: 'Paused' };
const GROUPS = [['all', 'All'], ['down', 'Down'], ['unknown', 'Unknown'], ['up', 'Up'], ['waiting', 'Waiting'], ['paused', 'Paused']];
const silentSoFar = ({ monitor, status }) => status === 'new' && Boolean(monitor.signal) && !lastSignal(monitor);
const inGroup = (row, group) => group === 'all' || group === row.status || (group === 'down' && row.status === 'failing') || (row.status === 'new' && group === (silentSoFar(row) ? 'waiting' : 'up'));

const COLUMNS = {
  site: (row) => row.name,
  // Healthy sites with something to tell come before the quiet ones.
  status: (row) => ORDER[row.status] - (row.status === 'up' && row.news ? 0.5 : 0),
  answer: (row) => (row.status === 'up' ? row.monitor.last_latency_ms || 0 : row.status === 'down' || row.status === 'failing' ? Infinity : -1),
  uptime: (row) => (row.stats.checks_total ? row.stats.uptime_percent : 101),
};

export function rows() {
  const yesterday = Date.now() - format.DAY;
  const all = state.overview.items.map((item) => ({
    ...item,
    id: item.monitor.id,
    name: format.siteName(item.monitor.url),
    status: statusOf(item),
    busy: state.busy.has(item.monitor.id),
  }));
  const answers = all.filter((row) => row.status === 'up' && !row.monitor.signal).map((row) => row.stats.average_latency_ms).sort((a, b) => a - b);
  const usual = answers[Math.floor(answers.length / 2)] || 0;
  for (const row of all) row.news = news(row, yesterday, usual);
  return all;
}

const SLOW = 1000;

// The last attempt, for a site that nobody looked at since.
function lastLook(monitor) {
  const last = format.time(monitor.last_checked_at);
  return last ? `Last checked ${format.when(last)}, no news since` : 'No checks yet';
}

// What a person should know about a site, apart from its numbers.
function news(row, yesterday, usual) {
  if (row.status === 'down') {
    const start = format.time(row.open_incident.first_failure_at);
    return { text: `Down for ${format.soFar(Date.now() - start)}, since ${format.since(start)}${takenBy(row.open_incident) ? `. ${format.sentence(takenSince(row.open_incident))}` : ''}` };
  }
  if (row.status === 'unknown') return { text: lastLook(row.monitor) };
  if (silentSoFar(row)) return { text: 'Waiting for the first signal' };
  if (row.status === 'failing' && row.monitor.signal) return { text: silence(row.monitor, row.open_incident) };
  if (row.status === 'failing') return { text: `Missed ${format.plural(row.open_incident.failure_count, 'check')}, it may be a short glitch` };
  if (row.status !== 'up') return null;
  const [outage] = outagesSince(yesterday, row.id);
  if (outage?.end) return { text: `Down from ${format.since(outage.start)} to ${format.since(outage.end)}`, outage };
  const [trouble] = troubles(row.monitor);
  if (trouble) return { text: trouble.short };
  const times = Math.floor(row.stats.average_latency_ms / usual);
  if (!row.monitor.signal && state.overview.items.length > 2 && row.stats.average_latency_ms >= SLOW && times >= 2) {
    return { text: `${times === 2 ? 'Twice as slow as' : `${format.word(times)} times slower than`} the others` };
  }
  return null;
}

function visible(all) {
  const query = list.query.trim().toLowerCase();
  const value = COLUMNS[list.sort];
  return all
    .filter((row) => inGroup(row, list.filter) && (!query || row.name.toLowerCase().includes(query) || ownerOf(row.id)?.name.toLowerCase().includes(query)))
    .sort((a, b) => {
      const [x, y] = [value(a), value(b)];
      return ((x > y) - (x < y)) * list.direction || a.name.localeCompare(b.name);
    });
}

function cause(row) {
  const { monitor, open_incident: incident } = row;
  return format.reason(monitor.last_error || incident?.last_error, monitor.last_status_code, monitor.timeout_seconds);
}

export function answer(row) {
  if (row.busy) return 'Checking';
  if (row.status === 'paused') return row.monitor.resume_at ? `Paused until ${format.clock(format.time(row.monitor.resume_at))}` : 'Not checked';
  if (row.monitor.signal && row.status === 'new') return lastSignal(row.monitor) ? 'Waiting' : 'No signal yet';
  if (row.monitor.signal && row.status === 'up') return format.sentence(format.ago(lastSignal(row.monitor)));
  if (row.status === 'unknown') return 'No fresh checks';
  if (row.status === 'new') return row.recent_checks.length ? 'Waiting' : 'First check';
  if (row.status === 'up') return format.milliseconds(row.monitor.last_latency_ms || 0);
  return cause(row).short;
}

// Banner: the one thing to know right now

function banner(all) {
  const by = (status) => all.filter((row) => row.status === status);
  const [down, failing, fresh, active] = [by('down'), by('failing'), by('new'), all.filter((row) => row.status !== 'paused')];
  const unknown = by('unknown');
  const watched = active.filter((row) => row.status !== 'new');
  const last = Math.max(0, ...active.map((row) => format.time(row.monitor.last_checked_at)?.getTime() || 0));
  const seen = last ? format.when(new Date(last)) : '';

  if (state.unreachable && onDesktop()) {
    return hero('late', 'Site Checker is closed', `Nobody checks your sites now${seen ? `. The last checks were ${seen}` : ''}. Start it again, and this page goes on by itself.`);
  }
  if (state.overview.offline && active.length) {
    return hero('late', `${onDesktop() ? 'This computer' : 'The server'} is offline`, `Nobody knows how the sites are now, and they may be fine.${seen ? ` The last checks were ${seen}.` : ''} The checks go on as soon as the internet is back.`);
  }
  if (active.length && active.every((row) => isLate(row.monitor))) {
    return hero('late', 'The checks have stopped', last
      ? `No results since ${format.since(new Date(last))}, so nobody knows how the sites are now. ${onDesktop() ? 'Quit Site Checker and start it again.' : 'Restart Site Checker on the server.'}`
      : onDesktop() ? 'No results at all so far. Quit Site Checker and start it again.' : 'No results at all so far. Restart Site Checker on the server. If its parts run separately, check the scheduler and the worker.');
  }
  if (down.length) return downBanner(down);
  if (failing.length) {
    const first = failing[0];
    const count = first.open_incident.failure_count;
    if (failing.length === 1 && first.monitor.signal) {
      return hero('failing', `${first.name} is ${/^no signal/.test(first.monitor.last_error || first.open_incident.last_error) ? 'late' : 'in trouble'}`,
        `${silence(first.monitor, first.open_incident)}. You get a message if this does not end soon.`);
    }
    return hero('failing', failing.length === 1 ? `${first.name} missed ${count === 1 ? 'a check' : `${count} checks`}` : `${failing.length} sites missed a check`,
      `${failing.length === 1 ? `${cause(first).short}. ` : ''}It may be a short glitch. A site counts as down after ${threshold()} failures in a row.`,
      { actions: h('button', { type: 'button', class: 'button line', onClick: () => check(failing) }, failing.some((row) => row.busy) ? 'Checking' : 'Check now') });
  }
  if (unknown.length) {
    const [one] = unknown;
    return hero('late', unknown.length === 1 ? `Nobody knows how ${one.name} is now` : `${unknown.length} sites have no fresh checks`,
      `${unknown.length === 1 ? `${lastLook(one.monitor)}.` : 'Nobody knows how they are now.'} ${unknown.length < active.length ? 'The others are checked as usual. ' : ''}${onDesktop() ? 'If this does not end in a minute, quit Site Checker and start it again.' : 'If this does not end in a minute, restart Site Checker on the server.'}`,
      unknown.every((row) => row.monitor.signal) ? {} : { actions: h('button', { type: 'button', class: 'button line', onClick: () => check(unknown) }, unknown.some((row) => row.busy) ? 'Checking' : 'Check now') });
  }
  if (!active.length) return hero('paused', 'All checks are paused', 'Nobody hears about an outage until you resume them.');
  if (!watched.length && fresh.every((row) => row.monitor.signal && !lastSignal(row.monitor))) {
    return hero('up', `Waiting for ${fresh.length === 1 ? fresh[0].name : 'the first signals'}`, 'Its address is on its page. Until the first signal comes, nobody gets a message.');
  }
  if (!watched.length) return hero('up', `Checking ${fresh.length === 1 ? fresh[0].name : `${fresh.length} sites`}`, 'The first results arrive in a few seconds.');
  return hero('up', watched.length === 1 ? `${watched[0].name} is up` : `All ${format.number(watched.length)} up`, recap(all), { big: watched.length > 1, strip: sharedDay() });
}

function hero(kind, title, text, { actions = null, big = false, strip = null, aside = null } = {}) {
  return h('section', { class: `hero hero-${kind}${strip ? ' has-strip' : ''}` }, h('div', { class: 'wrap' },
    h('div', { class: 'hero-row' },
      h('div', { class: 'hero-text' }, h('h1', { tabindex: '-1', 'aria-live': 'polite', class: big ? 'is-big' : null }, title), Array.isArray(text) ? text : kind !== 'up' ? h('p', {}, text) : null, aside && actions ? h('div', { class: 'hero-actions' }, actions) : null),
      aside || (kind === 'up' ? h('p', { class: 'hero-recap' }, text) : actions ? h('div', { class: 'hero-actions' }, actions) : null)),
    strip));
}

// An outage: what happened, how long it lasts, who is on it, and what to do.
// The facts stand first. What may be behind them comes after, and says so.
function downBanner(rows) {
  const startOf = (row) => format.time(row.open_incident.first_failure_at);
  const down = [...rows].sort((a, b) => startOf(a) - startOf(b));
  const [first] = down;
  const since = startOf(first);
  const single = down.length === 1;
  const site = single && !first.monitor.signal;
  const silent = !connected() && !trouble();
  const lead = dutyButton(down);
  const checks = single && state.latest?.id === first.id ? state.latest.checks : first.recent_checks;
  const facts = [
    h('p', { class: 'fact' }, single ? factOf(first) : groupFact(down)),
    h('p', {}, single ? explain(first.monitor, first.open_incident, cause(first)) : groupGuess(down, startOf)),
    silent ? h('p', {}, 'Nobody got a message. ', h('button', { type: 'button', class: 'link on-color', onClick: openAlerts }, 'Connect messages')) : null,
    duty(down),
  ];
  return hero('down', single ? `${first.name} is down` : `${format.number(down.length)} sites are down`, facts, {
    actions: [
      lead,
      site ? h('a', { class: `button ${lead ? 'line' : 'dark'}`, href: first.monitor.url, target: '_blank', rel: 'noopener noreferrer' }, 'Open the site', hidden(' in a new tab')) : null,
      site ? h('button', { type: 'button', class: 'button line', onClick: () => openNote(first.monitor) }, 'Note for the client') : null,
      single && !site ? h('a', { class: `button ${lead ? 'line' : 'dark'}`, href: `/sites/${first.id}` }, 'Show its history') : null,
      down.some((row) => !row.monitor.signal) ? h('button', { type: 'button', class: `button ${lead || site ? 'line' : 'dark'}`, onClick: () => check(down) }, down.some((row) => row.busy) ? 'Checking' : 'Check now') : null,
    ],
    aside: timer(since, single ? null : first.name),
    strip: single ? h('div', { class: 'strip' }, h('div', { class: 'bars bars-wide', role: 'img', 'aria-label': `The last ${format.plural(checks.length, 'check')}, ${checks.filter((point) => !point.success).length} failed` }, bars(checks))) : sharedDay(),
  });
}

// How long it lasts, in numbers that nobody takes for the time of day. For a
// group it names the outage that the count starts from.
function timer(since, first) {
  const span = Date.now() - since;
  return h('div', { class: 'timer', role: 'timer', 'aria-label': `${first ? `The first one, ${first}, has been down` : 'Down'} for ${format.soFar(span)}, since ${format.since(since)}` },
    h('span', { class: 'timer-label', 'aria-hidden': 'true' }, first ? 'The first one is down for' : 'Down for'),
    h('span', { class: 'timer-value', 'data-since': String(+since), 'aria-hidden': 'true' }, timerParts(span)),
    h('span', { class: 'timer-label', 'aria-hidden': 'true' }, `${first ? `${first}, ` : ''}since ${format.since(since)}`));
}

export const timerParts = (span) => format.stopwatch(span).map(([value, unit]) => h('span', {}, value, h('small', {}, unit)));

function factOf(row) {
  const { short, name } = cause(row);
  const { failure_count: failures } = row.open_incident;
  const what = name ? `${name}, ${lowerFirst(short)}` : short;
  return row.monitor.signal ? `${what}.` : `${what}, ${failures === 1 ? '1 failed check' : `${format.number(failures)} checks in a row`}.`;
}

// A name stays on one line, also if it has a hyphen in it.
const SHOWN = 3;
function groupFact(down) {
  const rest = down.length - SHOWN;
  const named = down.slice(0, SHOWN);
  const joint = (index) => (index === 0 ? '' : index < named.length - 1 || rest > 0 ? ', ' : named.length > 2 ? ', and ' : ' and ');
  const reasons = new Set(down.map((row) => cause(row).short));
  return [
    named.map((row, index) => [joint(index), h('span', { class: 'name' }, row.name)]), rest > 0 ? `, and ${rest} more` : '',
    // The same reason for all of them is a fact. Otherwise each row tells its own.
    reasons.size === 1 ? `: ${lowerFirst([...reasons][0])}.` : '.',
  ];
}

const TOGETHER = 60_000;
function groupGuess(down, startOf) {
  const starts = down.map(startOf);
  return Math.max(...starts) - Math.min(...starts) <= TOGETHER
    ? 'They stopped within a minute of each other. A shared server is a possible cause, so check its hosting metrics first.'
    : 'They stopped at different times, so each may have its own cause. Open a site to see what to check first.';
}

// What happened so far, step by step.
function steps(row) {
  const { open_incident: incident, monitor } = row;
  const silent = monitor.signal && cause(row).kind === 'signal';
  const start = format.time(incident.first_failure_at);
  const alerted = format.time(incident.last_alerted_at);
  const taken = format.time(incident.acknowledged_at);
  const next = Math.round((format.time(monitor.next_check_at) - Date.now()) / 1000);
  const step = (when, title, text, later = false) => h('li', { class: later ? 'is-later' : null }, h('span', { class: 'step-time' }, when), h('strong', {}, title), h('span', {}, text));
  return h('ol', { class: 'story', 'aria-label': 'What happened so far', key: 'story' },
    monitor.signal ? step(format.since(start), silent ? 'The last signal' : 'The program reported a problem', silent ? `Nothing came after it for ${waitOf(monitor)}` : cause(row).short) : step(format.since(start), 'The first failed check', monitor.last_status_code && monitor.last_status_code !== monitor.expected_status ? `Status ${monitor.last_status_code} instead of ${monitor.expected_status}` : cause(row).short),
    alerted ? step(format.since(alerted), incident.alert_count > 1 ? `${format.plural(incident.alert_count, 'message')} so far` : 'You got a message', trouble() ? 'It has not arrived yet' : incident.alert_count > 1 ? 'The time is the time of the last one' : monitor.signal ? (silent ? `After ${waitOf(monitor)} of silence` : 'It did not end by itself') : `After ${format.plural(threshold(), 'failure')} in a row`)
      : step('No message', connected() ? 'Messages came later' : 'Messages are not connected', 'So nobody heard about it'),
    taken ? step(format.since(taken), format.sentence(takenBy(incident)), 'No reminders until recovery')
      : step(format.since(format.time(monitor.last_checked_at) || start), silent ? 'Still silent' : 'Still down', monitor.signal ? 'Site Checker looks every minute' : `${format.plural(incident.failure_count, 'failed check')} in a row`),
    step(row.busy ? 'Now' : next > 0 ? `In ${format.plural(next, 'second')}` : 'In a moment', monitor.signal ? 'The next look' : 'The next check', `${connected() ? 'You hear at once' : 'The page changes'} when ${monitor.signal ? 'it' : 'the site'} is back`, true));
}

// The last 24 hours in one or two sentences.
function recap(all) {
  const now = new Date();
  const from = new Date(now - format.DAY);
  const outages = outagesSince(from);
  const nameOf = ({ incident }) => all.find((row) => row.id === incident.monitor_id)?.name || 'A deleted site';
  const span = ({ start, end }) => (end || now) - start;
  const missed = absencesSince(from).reduce((sum, { start, end }) => sum + (end - start), 0);
  const parts = [];
  if (outages.length === 1) {
    const [outage] = outages;
    parts.push(`${all.length === 1 ? 'It' : nameOf(outage)} was down for ${format.duration(span(outage)).replace(' ', '\u00a0')}. It has been up again since ${format.since(outage.end || now)}.`);
  } else if (outages.length) {
    const longest = outages.reduce((best, outage) => (span(outage) > span(best) ? outage : best));
    parts.push(`${format.word(outages.length)} outages in 24 hours. The longest took ${format.duration(span(longest))}: ${nameOf(longest)}.`);
  } else {
    const checks = all.reduce((sum, row) => sum + row.stats.checks_total, 0);
    const young = all.every((row) => format.time(row.monitor.created_at) > from);
    parts.push(young ? `No outages so far, ${format.plural(checks, 'check')}.` : `No outages in 24 hours, ${format.plural(checks, 'check')} in ${state.overview.window_days} days.`);
  }
  if (missed >= 10 * 60_000) parts.push(`For ${format.duration(missed)} nobody looked.`);
  return parts.join(' ');
}

// Actions

export async function check(chosen) {
  // Nobody can call a program that has no address.
  const targets = chosen.filter((row) => !row.monitor.signal);
  if (!targets.length) return say('This program calls by itself. There is nothing to check from here.');
  const results = await inParallel(targets, (row) => checkNow(row.monitor));
  forgetDay();
  await refresh();
  if (targets.length === 1) {
    const [{ value, error }] = results;
    const { name, monitor } = targets[0];
    if (error) return say(failure(error, `${name} was not checked.`));
    if (!value) return say(noResult(`The check of ${name} is still in the queue. The result appears here.`));
    return say(value.success ? `${name} answered in ${format.milliseconds(value.latency_ms)}.` : `${name}: ${lowerFirst(format.reason(value.error, value.status_code, monitor.timeout_seconds).short)}.`);
  }
  const done = results.filter(({ value }) => value);
  const good = done.filter(({ value }) => value.success).length;
  return say(`${format.plural(done.length, 'site')} checked, ${good === done.length ? 'all answered' : `${done.length - good} failed`}.`);
}

const lowerFirst = (text) => text[0].toLowerCase() + text.slice(1);
export const failure = (error, fallback) => (error.code === 'unreachable' ? `${onDesktop() ? 'Site Checker is closed' : 'The server does not answer'}. Nothing was changed.` : fallback);

export async function setEnabled(targets, enabled, { undo = true } = {}) {
  const results = await inParallel(targets, (row) => api.change(row.id, { enabled }));
  const changedRows = targets.filter((_, index) => !results[index].error);
  list.picked.clear();
  await refresh();
  if (!changedRows.length) return say(failure(results[0].error, 'The site was not changed. Try again.'));
  const what = changedRows.length === 1 ? changedRows[0].name : `${changedRows.length} sites`;
  const verb = changedRows.length === 1 ? 'is' : 'are';
  const missed = targets.length - changedRows.length;
  return say(`${what} ${verb} ${enabled ? 'checked again' : 'paused'}.${missed ? ` ${format.plural(missed, 'site')} could not be changed.` : ''}`,
    undo ? { label: 'Undo', run: () => setEnabled(changedRows, !enabled, { undo: false }) } : undefined);
}

export async function pauseForAnHour(row) {
  try {
    await api.change(row.id, { pause_minutes: 60 });
  } catch (error) {
    say(failure(error, 'The site was not changed. Try again.'));
    return;
  }
  await refresh();
  say(`${row.name} is paused for an hour.`, { label: 'Undo', run: () => setEnabled([row], true, { undo: false }) });
}

// Adding sites

const INTERVALS = [[60, '1 min'], [300, '5 min'], [900, '15 min'], [3600, '1 h']];
const freshForm = () => ({ text: '', problems: [], interval: 60, status: '200', wait: '5', words: '', ruleError: '', busy: false });
const first = freshForm();

const inRange = (value, low, high) => /^\d+$/.test(value.trim()) && Number(value) >= low && Number(value) <= high;

async function add(form, update) {
  if (form.busy) return false;
  const existing = (state.overview?.items || []).map((item) => item.monitor.url);
  const { urls, problems } = format.parseAddresses(form.text, existing);
  form.problems = problems.map(({ text }) => text);
  form.ruleError = !inRange(form.status, 100, 599) ? 'Enter a status code from 100 to 599.' : !inRange(form.wait, 1, 60) ? 'Enter a wait from 1 to 60 seconds.' : '';
  if (!form.text.trim()) form.problems = ['Paste at least one address.'];
  if (form.problems.length || form.ruleError) {
    update();
    document.getElementById(form.problems.length ? 'addresses' : 'rule-status')?.focus();
    return false;
  }

  form.busy = true;
  update();
  const results = await inParallel(urls, (url) => api.create({
    url, interval_seconds: form.interval, timeout_seconds: Number(form.wait), expected_status: Number(form.status), expected_text: form.words.trim(),
  }));
  form.busy = false;
  const failed = urls.filter((_, index) => results[index].error);
  const added = urls.length - failed.length;
  form.text = failed.join('\n');
  form.problems = failed.map((url) => {
    const { error } = results[urls.indexOf(url)];
    const name = format.siteName(url);
    if (error.code === 'monitor_exists') return `${name} is already on your list.`;
    if (error.code === 'invalid_monitor') return `${name} cannot be checked. Private networks and unusual ports are closed for safety.`;
    return `${name} was not added, because ${onDesktop() ? 'Site Checker' : 'the server'} did not answer. Try again.`;
  });
  if (added) {
    Object.assign(list, { filter: 'all', query: '' });
    await refresh();
    followFirstChecks();
    say(added === 1 && urls.length === 1 ? `${format.siteName(urls[0])} is added. The first check is running.` : `${format.plural(added, 'site')} added. The first checks are running.`);
  }
  update();
  return !failed.length;
}

// New sites get their first result within seconds; refresh until they do.
let following = false;
async function followFirstChecks() {
  if (following) return;
  following = true;
  for (let round = 0; round < 30 && state.phase === 'ready'; round++) {
    await new Promise((resolve) => setTimeout(resolve, 1500));
    await refresh();
    if (!state.overview?.items.some((item) => statusOf(item) === 'new' && !item.monitor.signal)) break;
  }
  following = false;
}

function addressField(form, update, { autofocus = false } = {}) {
  return h('div', { class: 'field' },
    h('label', { for: 'addresses' }, 'Addresses, one per line'),
    h('textarea', {
      id: 'addresses', rows: 6, autofocus, placeholder: 'example.com', value: form.text, spellcheck: 'false', autocapitalize: 'off',
      'aria-invalid': form.problems.length ? 'true' : null, 'aria-describedby': 'addresses-error',
      onInput: (event) => { form.text = event.target.value; form.problems = []; update(); },
    }),
    h('div', { id: 'addresses-error', class: 'error', role: 'alert' }, form.problems.slice(0, 5).map((text) => h('p', {}, text)),
      form.problems.length > 5 ? h('p', {}, `And ${form.problems.length - 5} more.`) : null));
}

const count = (form) => form.text.split(/[\s,;]+/).filter(Boolean).length;

export function openAdd() {
  if (document.querySelector('dialog[open]')) return;
  const form = freshForm();
  openDialog((controls) => {
    const update = () => controls.update();
    const total = count(form);
    return h('form', { novalidate: true, onSubmit: async (event) => { event.preventDefault(); if (await add(form, update)) controls.close(); } },
      h('div', { class: 'dialog-head' }, h('h2', { id: 'add-title' }, 'Add sites'), closeButton(controls)),
      addressField(form, update, { autofocus: true }),
      h('fieldset', { class: 'field' }, h('legend', {}, 'Check every'),
        h('div', { class: 'choices' }, INTERVALS.map(([seconds, label]) => h('label', { class: 'choice' },
          h('input', { type: 'radio', name: 'interval', checked: form.interval === seconds, onChange: () => { form.interval = seconds; } }), h('span', {}, label))))),
      h('details', {},
        h('summary', {}, 'Change what counts as healthy'),
        h('p', { class: 'hint' }, `Now: status ${form.status || '…'} within ${form.wait || '…'} seconds, after redirects${form.words.trim() ? `, with “${form.words.trim()}” on the page` : ''}.`),
        h('div', { class: 'pair' },
          h('div', { class: 'field' }, h('label', { for: 'rule-status' }, 'Status code'),
            h('input', { id: 'rule-status', inputmode: 'numeric', value: form.status, 'aria-describedby': 'rule-error', onInput: (event) => { form.status = event.target.value; form.ruleError = ''; update(); } })),
          h('div', { class: 'field' }, h('label', { for: 'rule-wait' }, 'Wait, seconds'),
            h('input', { id: 'rule-wait', inputmode: 'numeric', value: form.wait, 'aria-describedby': 'rule-error', onInput: (event) => { form.wait = event.target.value; form.ruleError = ''; update(); } }))),
        h('div', { class: 'field' }, h('label', { for: 'rule-words' }, 'Text on the page, if you like'),
          h('input', { id: 'rule-words', maxlength: 200, value: form.words, 'aria-describedby': 'rule-words-hint', onInput: (event) => { form.words = event.target.value; update(); } }),
          h('span', { id: 'rule-words-hint', class: 'hint' }, 'Without this text the site counts as down, even if it answers. Good for the name of a shop or the button to buy.')),
        h('span', { id: 'rule-error', class: 'error', role: 'alert' }, form.ruleError)),
      h('button', { type: 'submit', class: 'button big' }, form.busy ? 'Adding' : total > 1 ? `Add ${total} sites` : 'Add the site'),
      hasSignals() ? h('p', { class: 'hint' }, 'A bot or a backup without an address? ', h('button', { type: 'button', class: 'link', onClick: () => { controls.close(); openSignal(); } }, 'Watch it by its signals')) : null);
  }, { drawer: true, label: 'add-title' });
}

function firstRun() {
  const total = count(first);
  return h('div', { class: 'first' },
    h('div', { class: 'first-text' },
      h('h1', { class: 'display', tabindex: '-1' }, 'Paste your sites, checks start right away'),
      h('p', {}, `Each site gets one check a minute. It counts as down after ${threshold()} failures in a row, so a short glitch does not wake anyone.`)),
    h('form', { class: 'panel', novalidate: true, onSubmit: (event) => { event.preventDefault(); add(first, changed); } },
      addressField(first, changed),
      h('button', { type: 'submit', class: 'button big' }, first.busy ? 'Adding' : total > 1 ? `Watch ${total} sites` : 'Start watching'),
      hasCopies() ? h('p', { class: 'hint' }, 'Moving from another computer? ', h('button', { type: 'button', class: 'link', onClick: openData }, 'Load a copy of your data')) : null,
      hasSignals() ? h('p', { class: 'hint' }, 'A bot or a backup without an address? ', h('button', { type: 'button', class: 'link', onClick: () => openSignal() }, 'Watch it by its signals')) : null));
}

// The way from the first site to the first happy client

function setup(all) {
  const steps = [
    { done: true, text: 'Add your sites' },
    { done: connected(), text: 'Get a message about every outage', action: h('button', { type: 'button', class: 'button small', onClick: openAlerts }, 'Connect') },
    { done: Boolean(memory.get('report-sent')), text: 'Send a client the first report', action: h('a', { class: 'button small quiet', href: '/report' }, 'Open the report') },
  ];
  const done = steps.filter((step) => step.done).length;
  if (done === steps.length || memory.get('closed.setup') || all.some((row) => row.status === 'down')) return null;
  return h('section', { class: 'setup', 'aria-labelledby': 'setup-title', key: 'setup' },
    h('div', { class: 'setup-head' }, h('h2', { id: 'setup-title' }, `Set up: ${done} of ${steps.length} done`),
      h('button', { type: 'button', class: 'link', onClick: () => { memory.set('closed.setup', '1'); changed(); } }, 'Hide')),
    h('ol', {}, steps.map((step) => h('li', { class: step.done ? 'is-done' : null },
      h('span', { class: 'step-mark' }, step.done ? icons.done() : null), h('span', { class: 'step-text' }, step.text, step.done ? hidden(', done') : null), step.done ? null : step.action))));
}

function offers(all) {
  if (all.some((row) => row.status === 'down' || row.status === 'failing')) return null;
  if (setup(all)) return null;
  return (all.length >= 10 && offer({
    name: 'reports',
    title: 'Reports that send themselves',
    text: `You watch ${all.length} sites. Each client can get a monthly report by email, with your logo.`,
    message: `Hello! I watch ${all.length} sites with Site Checker and want automatic client reports with my logo.`,
  })) || null;
}

// The list

function table(all, shown) {
  const sortButton = (column, label, className) => {
    const active = list.sort === column;
    return h('th', { scope: 'col', role: 'columnheader', class: className, 'aria-sort': active ? (list.direction === 1 ? 'ascending' : 'descending') : null },
      h('button', { type: 'button', class: 'sort', onClick: () => { list.direction = active ? -list.direction : 1; list.sort = column; changed(); } },
        label, h('span', { class: 'arrow', 'aria-hidden': 'true' }, active ? (list.direction === 1 ? '↑' : '↓') : '')));
  };
  const picked = shown.filter((row) => list.picked.has(row.id)).length;
  const everyShown = !sameRhythm(all);
  return h('table', { class: 'sites', role: 'table' },
    h('thead', { role: 'rowgroup' }, h('tr', { role: 'row' },
      h('td', { role: 'columnheader', class: 'c-pick' }, h('label', { class: 'pick' }, hidden('Select all sites shown'),
        h('input', { type: 'checkbox', checked: picked > 0 && picked === shown.length, indeterminate: picked > 0 && picked < shown.length, onChange: (event) => { shown.forEach((row) => (event.target.checked ? list.picked.add(row.id) : list.picked.delete(row.id))); changed(); } }))),
      sortButton('status', 'Status', 'c-status'),
      sortButton('site', 'Site', 'c-site'),
      h('th', { scope: 'col', role: 'columnheader', class: 'c-bars' }, 'Last 24 hours'),
      sortButton('answer', 'Answer', 'c-answer'),
      sortButton('uptime', `Uptime, ${state.overview.window_days} days`, 'c-uptime'),
      everyShown ? h('th', { scope: 'col', role: 'columnheader', class: 'c-every' }, 'Every') : null,
      h('td', { role: 'columnheader', class: 'c-act' }, hidden('Action')))),
    h('tbody', { role: 'rowgroup' }, !groupsSites() ? shown.map((row) => tableRow(row, everyShown))
      : byClient(shown).map(({ client, sites }) => [groupRow(client, sites, everyShown), sites.map((row) => tableRow(row, everyShown))])));
}

// The client whose site comes first in the chosen order comes first as well, so
// an outage is still at the top. Sites without a client are at the end.
function byClient(shown) {
  const groups = new Map();
  for (const row of shown) {
    const client = ownerOf(row.id);
    if (!groups.has(client?.id)) groups.set(client?.id, { client, sites: [] });
    groups.get(client?.id).sites.push(row);
  }
  const trouble = ({ client, sites }) => !client && !sites.some((row) => row.status === 'down');
  return [...groups.values()].sort((a, b) => trouble(a) - trouble(b));
}

const groupRow = (client, sites, everyShown) => h('tr', { role: 'row', key: `client-${client?.id}`, class: 'row-client' },
  h('th', { scope: 'rowgroup', role: 'rowheader', colspan: everyShown ? 8 : 7 },
    h('div', {}, client ? h('button', { type: 'button', class: 'client-name', title: 'Edit', onClick: () => openClient(client) }, client.name) : h('span', { class: 'client-name' }, 'Without a client'),
      client && sites.length > 1 ? summary(sites) : null)));

// A column that says the same in every row says it once, under the table.
const rhythms = (all) => new Set(all.filter((row) => !row.monitor.signal).map((row) => row.monitor.interval_seconds));
const sameRhythm = (all) => rhythms(all).size < 2;

function tableRow(row, everyShown) {
  const paused = row.status === 'paused';
  return h('tr', { role: 'row', key: row.id, class: `row-${row.status}${list.picked.has(row.id) ? ' is-picked' : ''}` },
    h('td', { role: 'cell', class: 'c-pick' }, h('label', { class: 'pick' }, hidden(`Select ${row.name}`),
      h('input', { type: 'checkbox', checked: list.picked.has(row.id), onChange: (event) => { if (event.target.checked) list.picked.add(row.id); else list.picked.delete(row.id); changed(); } }))),
    h('td', { role: 'cell', class: 'c-status' }, h('span', { class: `status status-${row.status}`, title: LABELS[row.status] }, icons[row.status](), hidden(LABELS[row.status]))),
    h('th', { scope: 'row', role: 'rowheader', class: 'c-site' }, h('a', { href: `/sites/${row.id}` }, row.name),
      row.news ? h('div', { class: 'news' }, h('span', {}, row.news.text), row.news.outage ? h('button', { type: 'button', class: 'link', onClick: () => openNote(row.monitor) }, 'Note for the client') : null) : null),
    h('td', { role: 'cell', class: 'c-bars' }, siteDay(row.id, row.name)),
    h('td', { role: 'cell', class: 'c-answer' }, answer(row)),
    h('td', { role: 'cell', class: 'c-uptime' }, h('span', { class: 'small-label' }, 'Uptime '), format.percent(row.stats)),
    everyShown ? h('td', { role: 'cell', class: 'c-every' }, row.monitor.signal ? 'By itself' : format.every(row.monitor.interval_seconds)) : null,
    h('td', { role: 'cell', class: 'c-act' }, row.monitor.signal && !paused ? null : h('button', {
      type: 'button', class: `icon-button${row.busy ? ' is-busy' : ''}`, title: paused ? 'Resume' : 'Check now', 'aria-label': `${paused ? 'Resume' : row.busy ? 'Checking' : 'Check'} ${row.name}${paused || row.busy ? '' : ' now'}`,
      onClick: () => (paused ? setEnabled([row], true) : check([row])),
    }, paused ? icons.resume() : icons.again())));
}

function bulk(all) {
  const picked = all.filter((row) => list.picked.has(row.id));
  if (!picked.length) return null;
  const allPaused = picked.every((row) => row.status === 'paused');
  return h('div', { class: 'bulk', role: 'group', 'aria-label': 'Selected sites', key: 'bulk' },
    h('strong', {}, format.plural(picked.length, 'site')),
    allPaused ? null : h('button', { type: 'button', class: 'button small', onClick: () => { list.picked.clear(); check(picked.filter((row) => row.status !== 'paused')); } }, 'Check now'),
    h('button', { type: 'button', class: 'button small quiet', onClick: () => setEnabled(picked.filter((row) => (row.status === 'paused') === allPaused), allPaused) }, allPaused ? 'Resume' : 'Pause'),
    h('a', { class: 'button small quiet', href: `/report?sites=${picked.map((row) => row.id).join(',')}`, onClick: () => list.picked.clear() }, 'Report'),
    hasClients() ? h('button', { type: 'button', class: 'button small quiet', onClick: () => { const ids = picked.filter((row) => !row.monitor.signal).map((row) => row.id); list.picked.clear(); changed(); openClient(null, { site_ids: ids }); } }, 'Make a client') : null,
    h('button', { type: 'button', class: 'button small ghost', onClick: () => { list.picked.clear(); changed(); } }, 'Clear'));
}

export function sitesView() {
  if (!state.overview) return shell('Sites', h('p', { class: 'loading' }, state.unreachable ? '' : 'Loading your sites'));
  const all = rows();
  if (!all.length) return shell('Sites', firstRun());

  const frame = { banner: banner(all) };
  const [only] = all;
  const [rhythm] = rhythms(all);
  if (all.length === 1 && only.status !== 'paused' && !only.monitor.signal) return shell('Sites', [only.status === 'down' ? steps(only) : dayAxis(), setup(all), oneSite(only), offers(all)], frame);

  const shown = visible(all);
  const down = all.filter((row) => row.status === 'down');
  const groups = GROUPS.map(([id, label]) => [id, label, all.filter((row) => inGroup(row, id)).length]).filter(([id, , total]) => id === 'all' || total || list.filter === id);
  return shell('Sites', [
    down.length === 1 ? steps(down[0]) : frame.banner.classList.contains('has-strip') ? dayAxis() : null,
    setup(all),
    computerQuestion(),
    h('div', { class: 'tools', key: 'tools' },
      h('div', { class: 'chips', role: 'group', 'aria-label': 'Show' }, groups.map(([id, label, total]) =>
        h('button', { type: 'button', class: 'chip', 'aria-pressed': String(list.filter === id), onClick: () => { list.filter = id; changed(); } }, `${label} ${format.number(total)}`)),
        clients().length ? h('button', { type: 'button', class: 'chip chip-apart', 'aria-pressed': String(groupsSites()), onClick: () => groupSites(!groupsSites()) }, 'By client') : null),
      all.length > 7 ? h('div', { class: 'find' }, h('label', { for: 'find', class: 'visually-hidden' }, 'Find a site'),
        h('input', { id: 'find', type: 'search', placeholder: clients().length ? 'Find a site or a client' : 'Find a site', value: list.query, onInput: (event) => { list.query = event.target.value; changed(); } })) : null),
    shown.length ? table(all, shown) : h('div', { class: 'nothing' },
      h('p', {}, list.query ? `No site matches “${list.query}”.` : 'No sites here right now.'),
      h('button', { type: 'button', class: 'link', onClick: () => { Object.assign(list, { filter: 'all', query: '' }); changed(); } }, 'Show all sites')),
    h('p', { class: 'updated', key: 'updated' }, rhythms(all).size === 1 ? `Every site is checked ${rhythm === 60 ? 'once a minute' : `every ${format.duration(rhythm * 1000).replace(/^1 /, '')}`}. ` : '', `Updated ${format.ago(state.overviewAt)}.`, computerLine()),
    offers(all),
    bulk(all),
  ], frame);
}

// A single site needs no list. Its day takes the place.
function oneSite(row) {
  const now = new Date();
  const begun = Math.max(now - format.DAY, format.time(row.monitor.created_at));
  const from = new Date(begun);
  const buckets = dayOf(row.id) || [];
  const sum = (field) => buckets.reduce((total, bucket) => total + bucket[field], 0);
  const [made, failed] = [sum('checks_total'), sum('failed_checks')];
  const good = made - failed;
  const average = good ? buckets.reduce((total, bucket) => total + bucket.average_latency_ms * (bucket.checks_total - bucket.failed_checks), 0) / good : 0;
  const checked = coverage(absencesSince(from), from, now);
  const outages = outagesSince(from, row.id);
  const stat = (value, term) => h('div', {}, h('dt', {}, term), h('dd', {}, value));
  return [
    onDesktop() || made ? h('dl', { class: 'figures', key: 'figures' },
      onDesktop() ? stat(share(checked), 'of the time was checked') : stat(format.number(made), 'checks in 24 hours'),
      stat(made ? format.percent({ checks_total: made, failed_checks: failed, uptime_percent: (good / made) * 100 }) : 'No data', onDesktop() ? 'uptime in that time' : 'uptime'),
      stat(good ? format.milliseconds(average) : 'No data', 'average answer'),
      stat(format.number(outages.length), outages.length === 1 ? 'outage' : 'outages')) : null,
    h('div', { class: 'one', key: 'one' },
      h('section', { 'aria-labelledby': 'one-title' },
        h('div', { class: 'section-head' }, h('h2', { id: 'one-title' }, 'Last 24 hours'),
          h('div', { class: 'one-actions' },
            row.status === 'down' ? null : h('button', { type: 'button', class: 'button small quiet', onClick: () => check([row]) }, row.busy ? 'Checking' : 'Check now'),
            row.status === 'down' ? null : h('button', { type: 'button', class: 'button small quiet', onClick: () => openNote(row.monitor) }, 'Note for the client'),
            h('a', { class: 'button small quiet', href: `/sites/${row.id}` }, 'History and settings'))),
        dayLog(row, from, now, buckets, outages)),
      computerQuestion()),
    h('p', { class: 'updated', key: 'updated' }, `Updated ${format.ago(state.overviewAt)}.`, computerLine()),
  ];
}

// The day in words, the newest part first.
function dayLog(row, from, now, buckets, outages) {
  if (!state.day) return h('p', { class: 'hint' }, 'Loading the day');
  const breaks = [
    ...absencesSince(from).filter(({ start, end }) => end - start >= 5 * 60_000).map((part) => ({ ...part, text: `${absentText(part.reason)}${part.reason === 'unknown' ? '' : ', nothing was checked'}`, kind: 'absent' })),
    ...outages.map(({ incident, start, end }) => ({ start: new Date(Math.max(start, from)), end: end || now, text: `Down, ${lowerFirst(format.reason(incident.last_error, 0, row.monitor.timeout_seconds).short)}`, kind: 'down' })),
  ].sort((a, b) => a.start - b.start);
  const parts = [];
  let at = from;
  const healthy = (start, end) => {
    const inside = buckets.filter((bucket, index) => {
      const begins = +state.day.from + index * QUARTER;
      return Math.max(begins, from) >= start - (start === from ? QUARTER : 0) && begins < end;
    });
    const made = inside.reduce((sum, bucket) => sum + bucket.checks_total - bucket.failed_checks, 0);
    const spent = inside.reduce((sum, bucket) => sum + bucket.average_latency_ms * (bucket.checks_total - bucket.failed_checks), 0);
    if (made) parts.push({ start, end, text: `Up, ${format.milliseconds(spent / made)} on average`, kind: 'up' });
  };
  for (const part of breaks) {
    if (part.end <= at) continue;
    healthy(at, part.start);
    parts.push(part);
    at = part.end;
  }
  if (at < now && row.status === 'up') healthy(at, now);
  return parts.length ? h('table', { class: 'plain day-log' }, h('tbody', {}, parts.reverse().slice(0, 12).map((part) => h('tr', { class: `log-${part.kind}`, key: `${+part.start}${part.kind}` },
    h('th', { scope: 'row' }, `${format.clock(part.start)} to ${part.end >= now ? 'now' : format.clock(part.end)}`),
    h('td', {}, part.text), h('td', { class: 'right' }, format.duration(part.end - part.start))))))
    : h('p', { class: 'hint' }, 'The first results arrive in a few seconds.');
}

// What stops the checks on a person's own computer: sleep, and nobody starting
// the program again

const COMPUTER = [{
  setting: 'keep_awake',
  save: api.keepAwake,
  after: ['asleep', 'unknown'],
  question: 'Keep this computer awake?',
  text: 'While it sleeps, nobody checks your sites. It can stay awake while it is plugged in, with the screen off. Closing the lid still puts it to sleep.',
  yes: 'Keep it awake',
  on: 'This computer stays awake while it is plugged in.',
  off: 'This computer may fall asleep again.',
  isOff: 'No checks while this computer sleeps.',
  no: 'Let it sleep',
}, {
  setting: 'starts_with_computer',
  save: api.startWithComputer,
  after: ['closed'],
  question: 'Start Site Checker with Windows?',
  text: 'While it is closed, nobody checks your sites. It can start by itself when you turn on the computer. It stays by the clock and opens no window.',
  yes: 'Start with Windows',
  on: 'Site Checker starts with Windows.',
  off: 'Site Checker does not start by itself any more.',
  isOff: 'Site Checker does not start by itself.',
  no: 'Turn off',
}];

async function changeComputer(option, enabled) {
  try {
    state.settings = await option.save(enabled);
  } catch (error) {
    say(failure(error, 'This was not saved. Try again.'));
    return;
  }
  changed();
  say(enabled ? option.on : option.off);
}

// One question at a time, only after it cost some checks, and never during an
// outage.
function openQuestion() {
  if (rows().some((row) => row.status === 'down')) return null;
  const lost = absencesSince(new Date(Date.now() - format.DAY)).filter(({ start, end }) => end - start >= 10 * 60_000).map(({ reason }) => reason);
  return COMPUTER.find(({ setting, after }) => state.settings?.[setting] === false && !memory.get(`closed.${setting}`) && lost.some((reason) => after.includes(reason)));
}

function computerQuestion() {
  const option = openQuestion();
  if (!option) return null;
  return h('section', { class: 'awake', 'aria-labelledby': 'awake-title', key: option.setting },
    h('div', {}, h('h2', { id: 'awake-title' }, option.question), h('p', {}, option.text)),
    h('div', { class: 'offer-actions' },
      h('button', { type: 'button', class: 'button', onClick: () => changeComputer(option, true) }, option.yes),
      h('button', { type: 'button', class: 'button quiet', onClick: () => { memory.set(`closed.${option.setting}`, '1'); changed(); } }, 'Not now')));
}

function computerLine() {
  const asked = openQuestion();
  return COMPUTER.filter((option) => option !== asked && state.settings?.[option.setting] !== undefined).map((option) => {
    const enabled = state.settings[option.setting];
    return [` ${enabled ? option.on : option.isOff} `,
      h('button', { type: 'button', class: 'link', onClick: () => changeComputer(option, !enabled) }, enabled ? option.no : option.yes), '.'];
  });
}

