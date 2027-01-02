import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed, refresh, checkNow, statusOf, isLate, onDesktop, noResult } from './store.js';
import { bars, hidden, icons, openDialog, say, shell } from './parts.js';
import { failure } from './sites.js';
import { duty, dutyButton } from './duty.js';
import { taken } from './incidents.js';
import { connected, trouble } from './alerts.js';
import { openNote } from './note.js';
import { languageOf } from './languages.js';
import { hasClients, openClient, ownerOf } from './clients.js';
import { absencesSince, coverage, share } from './day.js';
import { loadSpeed, speedView } from './speed.js';
import { troubles } from './trouble.js';
import { explain, openPlaces } from './places.js';
import { howToCall, lastSignal, openSignal, silence, waitOf } from './signal.js';

const CHART = 60;
const PAGE = 100;
const page = { id: null };

function open(id) {
  Object.assign(page, {
    id, item: null, checks: [], total: 0, incidents: [], incidentTotal: 0, month: null, missing: false,
    failed: false, onlyFailures: false, shown: 10, allIncidents: false, pointed: null, draft: null, errors: {}, saving: false,
  });
  load(id);
}

export async function load(id = page.id) {
  if (!id) return;
  loadSpeed(id);
  const to = new Date();
  try {
    const [monitor, checks, incidents, month] = await Promise.all([
      api.monitor(id), api.checks(id, PAGE), api.siteIncidents(id, 50),
      api.report({ from: new Date(to - 30 * format.DAY), to, buckets: 30, ids: [id] }),
    ]);
    if (page.id !== id) return;
    const known = new Set(checks.items.map((check) => check.id));
    Object.assign(page, {
      item: { monitor, open_incident: incidents.items.find((incident) => incident.status === 'open') },
      checks: [...checks.items, ...page.checks.filter((check) => !known.has(check.id))],
      total: checks.total, incidents: incidents.items, incidentTotal: incidents.total, month: month.items[0], absences: month.absences, failed: false,
    });
  } catch (error) {
    if (page.id !== id) return;
    if (error.status === 404) page.missing = true;
    else page.failed = true;
  }
  changed();
}

const reasonOf = (check, monitor) => format.reason(check.error, check.status_code, monitor.timeout_seconds);

function headline(status, monitor, incident) {
  if (status === 'paused') return 'Paused';
  if (status === 'unknown' || isLate(monitor)) return 'Nobody knows how it is now';
  if (status === 'new' && monitor.signal) return lastSignal(monitor) ? 'Waiting for a signal' : 'Waiting for the first signal';
  if (status === 'new') return page.total ? 'Checking now' : 'First check is running';
  if (status === 'up') return monitor.signal ? 'Up and sending signals' : 'Up and answering';
  const start = format.time(incident.first_failure_at);
  if (monitor.signal) return format.reason(monitor.last_error || incident.last_error).kind === 'signal' ? `Silent for ${format.soFar(Date.now() - start)}` : `In trouble for ${format.soFar(Date.now() - start)}`;
  return status === 'down' ? `Down for ${format.soFar(Date.now() - start)}` : `Missed ${format.plural(incident.failure_count, 'check')}`;
}

function summary(status, monitor, incident) {
  const last = format.time(monitor.last_checked_at);
  if (status === 'paused') return monitor.resume_at ? `The checks go on by themselves ${format.when(format.time(monitor.resume_at))}` : 'No checks and no messages until you resume them';
  if (status === 'unknown' || isLate(monitor)) {
    const result = monitor.last_error ? reasonOf({ error: monitor.last_error, status_code: monitor.last_status_code }, monitor).short.toLowerCase() : monitor.last_latency_ms ? `answered in ${format.milliseconds(monitor.last_latency_ms)}` : '';
    const remedy = state.overview?.offline ? 'The checks go on as soon as the internet is back' : `Restart Site Checker${onDesktop() ? '' : ' on the server'}`;
    return `${last ? `The last check was ${format.when(last)}${result ? `: ${result}` : ''}` : 'No checks so far'}. ${remedy}`;
  }
  if (monitor.signal && (status === 'new' || status === 'up')) return lastSignal(monitor) ? `The last signal came at ${format.since(lastSignal(monitor))}` : 'Give the program the address below';
  if (status === 'new' || !last) return 'The result arrives in a few seconds';
  if (status === 'up' && format.time(monitor.only_here_since)) return `Answered other countries in ${format.milliseconds(monitor.last_latency_ms || 0)} at ${format.since(last)}`;
  if (status === 'up') return `Answered in ${format.milliseconds(monitor.last_latency_ms || 0)} at ${format.since(last)}`;
  const short = monitor.signal ? '' : format.reason(monitor.last_error || incident.last_error, monitor.last_status_code, monitor.timeout_seconds).short;
  const alerted = format.time(incident.last_alerted_at);
  const message = alerted && !trouble() ? `, alert at ${format.since(alerted)}` : status === 'down' && !connected() ? ', nobody got a message' : '';
  return `${monitor.signal ? silence(monitor, incident) : `${short} since ${format.since(format.time(incident.first_failure_at))}`}${message}`;
}

// Actions

async function runCheck(monitor) {
  const name = format.siteName(monitor.url);
  try {
    const result = await checkNow(monitor);
    await Promise.all([load(), refresh()]);
    if (!result) say(noResult('The check is still in the queue. The result appears here.'));
    else say(result.success ? `${name} answered in ${format.milliseconds(result.latency_ms)}.` : `Still not healthy: ${reasonOf(result, monitor).short}.`);
  } catch (error) {
    say(failure(error, 'The check did not start. Try again.'));
  }
}

async function apply(change, text, undo) {
  try {
    await api.change(page.id, change);
  } catch (error) {
    say(failure(error, 'The change was not saved. Try again.'));
    return false;
  }
  await Promise.all([load(), refresh()]);
  say(text, undo && { label: 'Undo', run: () => apply(undo, 'The change is undone.') });
  return true;
}

const pauseForAnHour = () => apply({ pause_minutes: 60 }, 'Checks are paused for an hour.', { enabled: true });
const setEnabled = (enabled) => apply({ enabled }, enabled ? 'Checks are running again.' : 'Checks are paused. The history stays.', { enabled: !enabled });

function askDelete(monitor, navigate) {
  const name = format.siteName(monitor.url);
  const lost = [format.plural(page.total, 'check'), page.incidentTotal ? format.plural(page.incidentTotal, 'incident') : ''].filter(Boolean).join(' and ');
  openDialog((controls) => [
    h('h2', { id: 'delete-title' }, `Delete ${name}?`),
    h('p', {}, `Its history goes too: ${lost}. This cannot be undone.${monitor.signal ? ' Its address stops working.' : ''}${monitor.enabled ? ` To stop the ${monitor.signal ? 'messages' : 'checks'} and keep the history, pause ${monitor.signal ? 'it' : 'the site'}.` : ''}`),
    h('div', { class: 'dialog-actions' },
      h('button', { type: 'button', class: 'button dark', autofocus: true, onClick: controls.close }, monitor.signal ? 'Keep it' : 'Keep the site'),
      monitor.enabled ? h('button', { type: 'button', class: 'button quiet', onClick: () => { controls.close(); setEnabled(false); } }, 'Pause it') : null,
      h('button', {
        type: 'button', class: 'button ghost danger', onClick: async () => {
          try {
            await api.remove(monitor.id);
          } catch (error) {
            controls.close();
            say(failure(error, 'The site was not deleted. Try again.'));
            return;
          }
          controls.close();
          await refresh();
          navigate('/');
          say(`${name} is deleted.`);
        },
      }, monitor.signal ? 'Delete it' : 'Delete the site')),
  ], { label: 'delete-title' });
}

// Settings

const whole = (low, high) => ({
  show: String, rule: `Enter a whole number from ${low} to ${format.number(high)}.`,
  read: (text) => (/^\d+$/.test(text) && Number(text) >= low && Number(text) <= high ? Number(text) : null),
});
const FIELDS = [
  { name: 'interval_seconds', label: 'Check every, seconds', ...whole(30, 86400) },
  { name: 'expected_status', label: 'Healthy status code', ...whole(100, 599) },
  { name: 'timeout_seconds', label: 'Wait up to, seconds', ...whole(1, 60) },
  {
    name: 'expected_text', label: 'Text on the page', hint: 'Without this text the site counts as down, even if it answers. Leave it empty to look at the status only.',
    show: String, read: (text) => (text.length <= 200 ? text : null), rule: 'Enter at most 200 characters.',
  },
  {
    name: 'slow_after_ms', label: 'Slow after, seconds', hint: 'You get a message when most answers take longer for 15 minutes. With 0 you get none.',
    show: (value) => String(value / 1000), rule: 'Enter 0 or a number from 0.1 to 60.',
    read: (text) => {
      const value = /^\d+([.,]\d+)?$/.test(text) ? Math.round(Number(text.replace(',', '.')) * 1000) : -1;
      return value === 0 || (value >= 100 && value <= 60_000) ? value : null;
    },
  },
];
const valueOf = (monitor, name) => monitor[name] ?? '';

function validate() {
  page.errors = {};
  for (const { name, read, rule } of FIELDS) if (read(page.draft[name].trim()) === null) page.errors[name] = rule;
  return FIELDS.find(({ name }) => page.errors[name])?.name;
}

async function save(event, monitor) {
  event.preventDefault();
  const wrong = validate();
  if (wrong) {
    changed();
    document.getElementById(wrong).focus();
    return;
  }
  const change = {};
  const undo = {};
  for (const { name, read } of FIELDS) {
    const value = read(page.draft[name].trim());
    if (value === valueOf(monitor, name)) continue;
    change[name] = value;
    undo[name] = valueOf(monitor, name);
  }
  if (!Object.keys(change).length || await apply(change, 'Settings are saved.', undo)) page.draft = null;
  changed();
}

function settings(monitor, navigate) {
  if (page.draft) {
    return h('form', { class: 'settings-form', novalidate: true, key: 'form', onSubmit: (event) => save(event, monitor) },
      FIELDS.map(({ name, label, hint }) => h('div', { class: 'field' },
        h('label', { for: name }, label),
        h('input', {
          id: name, inputmode: name === 'expected_text' ? null : name === 'slow_after_ms' ? 'decimal' : 'numeric', value: page.draft[name],
          'aria-invalid': page.errors[name] ? 'true' : null, 'aria-describedby': `${hint ? `${name}-hint ` : ''}${name}-error`,
          onInput: (event) => { page.draft[name] = event.target.value; delete page.errors[name]; changed(); },
        }),
        hint ? h('span', { id: `${name}-hint`, class: 'hint' }, hint) : null,
        h('span', { id: `${name}-error`, class: 'error', role: 'alert' }, page.errors[name] || ''))),
      h('div', { class: 'dialog-actions' },
        h('button', { type: 'submit', class: 'button' }, 'Save settings'),
        h('button', { type: 'button', class: 'button ghost', onClick: () => { page.draft = null; changed(); } }, 'Cancel')));
  }
  const [certificate, domain] = [format.time(monitor.certificate_expires_at), format.time(monitor.domain_expires_at)];
  const owner = ownerOf(monitor.id);
  const line = (term, value) => h('div', {}, h('dt', {}, term), h('dd', {}, value));
  return h('div', { key: 'facts' },
    h('dl', { class: 'facts' }, monitor.signal ? [
      line('Message after', `${waitOf(monitor)} of silence`),
      line('Last signal', lastSignal(monitor) ? format.moment(lastSignal(monitor)) : 'None yet'),
      line('Added', format.fullDay(format.time(monitor.created_at))),
    ] : [
      line('Check every', format.every(monitor.interval_seconds)),
      line('Healthy', `Status ${monitor.expected_status} within ${monitor.timeout_seconds} s`),
      monitor.expected_text ? line('Text on the page', `“${monitor.expected_text}”`) : null,
      line('Slow', monitor.slow_after_ms ? `More than ${format.seconds(monitor.slow_after_ms)}` : 'No messages'),
      certificate ? line('Certificate', `Until ${format.fullDay(certificate)}`) : null,
      monitor.domain ? line('Domain', domain ? `Until ${format.fullDay(domain)}`
        : `The .${monitor.domain.split('.').pop()} registry ${format.time(monitor.domain_checked_at) ? 'does not tell' : 'has not answered yet'}`) : null,
      hasClients() ? line('Client', owner ? h('button', { type: 'button', class: 'link', onClick: () => openClient(owner) }, owner.name)
        : h('button', { type: 'button', class: 'link', onClick: () => openClient(null, { name: format.siteName(monitor.url).replace(/^www\./, ''), site_ids: [monitor.id] }) }, 'Make a client')) : null,
      monitor.client_language ? line('Client reads', languageOf(monitor.client_language).name) : null,
      line('Added', format.fullDay(format.time(monitor.created_at))),
    ]),
    h('button', { type: 'button', class: 'text-button danger', onClick: () => askDelete(monitor, navigate) }, monitor.signal ? 'Delete this program' : 'Delete this site'));
}

// Sections

function chart(status, monitor, text) {
  const points = page.checks.slice(0, CHART).reverse();
  if (!points.length) return h('div', { class: 'chart' });
  const pointed = page.pointed === null ? null : points[Math.min(page.pointed, points.length - 1)];
  const said = (check) => monitor.signal ? `${format.since(format.time(check.checked_at))}, ${check.success ? 'all is well' : reasonOf(check, monitor).short.toLowerCase()}` : `${format.since(format.time(check.checked_at))}, ${check.success ? `answered ${check.elsewhere ? 'elsewhere ' : ''}in ${format.milliseconds(check.latency_ms)}` : reasonOf(check, monitor).short.toLowerCase()}`;
  const point = (index) => { if (page.pointed !== index) { page.pointed = index; changed(); } };
  return [
    h('div', { class: 'chart-head' }, h('strong', {}, pointed ? said(pointed) : text), h('span', {}, monitor.signal ? `Last ${format.plural(points.length, 'minute')}` : `Last ${format.plural(points.length, 'check')}`)),
    h('div', { class: 'chart' },
      h('div', { class: 'bars', 'aria-hidden': 'true' }, bars(points, { paused: status === 'paused' }).map((bar, index) => {
        if (page.pointed !== null && points[index] === pointed) bar.classList.add('is-pointed');
        return bar;
      })),
      h('input', {
        type: 'range', min: 0, max: points.length - 1, step: 1, value: String(page.pointed ?? points.length - 1),
        'aria-label': 'Move through the last checks', 'aria-valuetext': pointed ? said(pointed) : text,
        onInput: (event) => point(Number(event.target.value)),
        onMousemove: (event) => {
          const box = event.currentTarget.getBoundingClientRect();
          point(Math.max(0, Math.min(points.length - 1, Math.floor(((event.clientX - box.left) / box.width) * points.length))));
        },
        onMouseleave: () => { page.pointed = null; changed(); },
        onBlur: () => { page.pointed = null; changed(); },
      })),
  ];
}

function month() {
  if (!page.month?.stats.checks_total) return null;
  const { buckets } = page.month;
  const start = Date.now() - 30 * format.DAY;
  const from = new Date(Math.max(start, format.time(page.item.monitor.created_at)));
  const checked = coverage(absencesSince(from, new Date(), page.absences), from, new Date());
  return h('section', { class: 'month', 'aria-labelledby': 'month-title' },
    h('h2', { id: 'month-title' }, 'Last 30 days'),
    h('ol', { class: 'days' }, buckets.map((bucket, index) => {
      const from = new Date(start + index * format.DAY);
      const text = bucket.checks_total ? (bucket.failed_checks ? `${bucket.failed_checks} of ${format.number(bucket.checks_total)} checks failed` : 'no failures') : 'no checks';
      const share = bucket.failed_checks / (bucket.checks_total || 1);
      const level = !bucket.checks_total ? 'none' : !bucket.failed_checks ? 'good' : share < 0.02 ? 'some' : 'bad';
      return h('li', { class: `day day-${level}`, title: `24 hours from ${format.moment(from)}: ${text}` }, hidden(`24 hours from ${format.moment(from)}: ${text}`));
    })),
    h('div', { class: 'days-legend', 'aria-hidden': 'true' }, h('span', {}, '30 days ago'), h('span', {}, 'Orange: some checks failed'), h('span', {}, 'Now')),
    checked < 0.99 ? h('p', { class: 'hint' }, `The checks were running ${share(checked)} of the time. The rest of it ${onDesktop() ? 'this computer was asleep or offline, or Site Checker was closed' : 'the server was offline or Site Checker did not run'}.`) : null);
}

function latest(monitor) {
  const all = page.onlyFailures ? page.checks.filter((check) => !check.success) : page.checks;
  const shown = all.slice(0, page.shown);
  const more = all.length > page.shown || page.checks.length < page.total;
  const showMore = async () => {
    page.shown += 20;
    changed();
    if (all.length >= page.shown || page.checks.length >= page.total) return;
    try {
      const older = await api.checks(monitor.id, PAGE, page.checks.length);
      const known = new Set(page.checks.map((check) => check.id));
      page.checks.push(...older.items.filter((check) => !known.has(check.id)));
    } catch (error) {
      say(failure(error, 'Older checks did not load. Try again.'));
    }
    changed();
  };
  const filter = (only, label) => h('button', { type: 'button', class: 'chip', 'aria-pressed': String(page.onlyFailures === only), onClick: () => { Object.assign(page, { onlyFailures: only, shown: 10 }); changed(); } }, label);
  return h('section', { class: 'latest', 'aria-labelledby': 'latest-title' },
    h('div', { class: 'section-head' }, h('h2', { id: 'latest-title' }, 'Latest checks'),
      h('div', { class: 'chips', role: 'group', 'aria-label': 'Show' }, filter(false, 'All'), filter(true, 'Failures only'))),
    shown.length ? h('table', { class: 'plain' },
      h('thead', {}, h('tr', {}, h('th', { scope: 'col' }, 'Time'), h('th', { scope: 'col' }, 'Result'), h('th', { scope: 'col', class: 'right' }, 'Status'), h('th', { scope: 'col', class: 'right' }, 'Took'))),
      h('tbody', {}, shown.map((check) => h('tr', { key: check.id, class: check.success ? null : 'is-bad' },
        h('th', { scope: 'row' }, format.moment(format.time(check.checked_at)).replace(/^Today, /, '')),
        h('td', {}, h('span', { class: `status status-${check.success ? 'up' : 'down'}` }, check.success ? icons.up() : icons.down(), check.success ? (check.elsewhere ? 'Answered elsewhere' : 'Answered') : reasonOf(check, monitor).name || reasonOf(check, monitor).short)),
        h('td', { class: 'right' }, check.status_code || 'None'),
        h('td', { class: 'right' }, format.milliseconds(check.latency_ms))))))
      : h('p', { class: 'hint' }, page.onlyFailures ? `No failures among the last ${format.number(page.checks.length)} checks.` : 'No checks yet.'),
    more ? h('button', { type: 'button', class: 'text-button', onClick: showMore }, page.onlyFailures ? 'Look further back' : 'Show older checks') : null);
}

function incidentList() {
  if (!page.incidents.length) return h('p', { class: 'hint' }, 'None so far.');
  const shown = page.allIncidents ? page.incidents : page.incidents.slice(0, 4);
  return [
    h('ul', { class: 'incidents' }, shown.map((incident) => {
      const [start, end] = [format.time(incident.first_failure_at), format.time(incident.resolved_at)];
      return h('li', { key: incident.id, class: end ? null : 'is-open' },
        h('strong', {}, end ? format.stretch(start, end) : `${format.moment(start)}, not over yet`),
        h('span', {}, [`${format.sentence(end ? format.duration(end - start) : `${format.soFar(Date.now() - start)} so far`)}`, format.plural(incident.failure_count, 'failure'), incident.alert_count ? format.plural(incident.alert_count, 'alert') : ''].filter(Boolean).join(', ')),
        taken(incident) ? h('span', { class: 'i-taken' }, taken(incident)) : null);
    })),
    page.incidents.length > 4 && !page.allIncidents ? h('button', { type: 'button', class: 'text-button', onClick: () => { page.allIncidents = true; changed(); } }, `Show all ${page.incidents.length}`) : null,
  ];
}

export function siteView(id, navigate) {
  if (page.id !== id) open(id);
  if (page.missing) {
    return shell('Sites', h('div', { class: 'nothing' }, h('h1', { tabindex: '-1' }, 'This site is not on the list'), h('p', {}, 'It was deleted, or the link is incomplete.'), h('a', { class: 'button', href: '/' }, 'Show all sites')));
  }
  if (!page.item) return shell('Sites', h('p', { class: 'loading' }, page.failed ? 'The site did not load. The page keeps trying.' : 'Loading the site'));

  const { monitor, open_incident: incident } = page.item;
  const status = statusOf(page.item);
  const text = summary(status, monitor, incident);
  const busy = state.busy.has(monitor.id);
  const down = status === 'down' ? [{ ...page.item, status }] : [];
  const reload = () => Promise.all([load(), refresh()]);
  const lead = dutyButton(down, reload);
  const kind = status === 'unknown' || (status !== 'paused' && isLate(monitor)) ? 'late' : status === 'new' ? 'up' : status;
  const stats = page.month?.stats;
  const stat = (value, term) => h('div', {}, h('dt', {}, term), h('dd', {}, value));
  const broken = status === 'down' || status === 'failing';
  const problem = broken ? format.reason(monitor.last_error || incident.last_error, monitor.last_status_code, monitor.timeout_seconds) : null;

  const banner = h('div', { key: `site-${id}` },
    h('section', { class: `hero hero-site hero-${kind}` }, h('div', { class: 'wrap' },
      h('a', { class: 'back', href: '/' }, icons.back(), 'All sites'),
      h('div', { class: 'hero-row' },
        h('div', { class: 'hero-text' },
          monitor.signal ? h('span', { class: 'address' }, format.siteName(monitor.url))
            : h('a', { class: 'address', href: monitor.url, target: '_blank', rel: 'noopener noreferrer' }, format.siteName(monitor.url), icons.out(), hidden(' opens in a new tab')),
          h('h1', { tabindex: '-1', 'aria-live': 'polite' }, headline(status, monitor, incident)),
          down.length ? duty(down, reload) : null),
        h('div', { class: 'hero-actions' },
          lead,
          status === 'paused' || monitor.signal ? null : h('button', { type: 'button', class: `button ${lead ? 'line' : 'dark'}`, onClick: () => runCheck(monitor) }, busy ? 'Checking' : 'Check now'),
          state.settings?.other_places && status !== 'paused' && !monitor.signal ? h('button', { type: 'button', class: 'button line', title: 'Open the site from other countries', onClick: () => openPlaces(monitor) }, 'Other countries') : null,
          monitor.signal ? null : h('button', { type: 'button', class: 'button line', onClick: () => openNote(monitor) }, 'Note for the client'),
          status === 'paused' ? null : h('button', { type: 'button', class: 'button line', title: 'The checks go on by themselves afterwards', onClick: pauseForAnHour }, 'Pause for an hour'),
          h('button', { type: 'button', class: status === 'paused' ? 'button dark' : 'button line', onClick: () => setEnabled(status === 'paused') }, status === 'paused' ? 'Resume' : 'Pause'))),
      chart(status, monitor, text))),
    stats ? h('section', { class: 'numbers' }, h('dl', { class: 'wrap' },
      stat(format.percent(stats), 'Uptime in 30 days'),
      monitor.signal ? stat(waitOf(monitor), 'Silence before a message') : stat(stats.checks_total > stats.failed_checks ? format.milliseconds(stats.average_latency_ms) : 'No data', 'Average answer'),
      stat(format.number(stats.checks_total), monitor.signal ? 'Minutes watched' : 'Checks'),
      stat(format.number(stats.failed_checks), monitor.signal ? 'Minutes in trouble' : 'Failed'))) : null);

  return shell('Sites', [
    problem ? h('section', { class: 'help', 'aria-labelledby': 'help-title', key: 'help' },
      h('h2', { id: 'help-title' }, problem.kind === 'reported' ? 'The program reported this problem itself' : `What can be behind “${problem.short}”`),
      h('p', {}, explain(monitor, incident, problem)),
      monitor.last_error && !monitor.signal ? h('details', {}, h('summary', {}, 'Technical text for the host'), h('code', {}, monitor.last_error)) : null) : null,
    troubles(monitor).map(({ kind, title, text }) => h('section', { class: 'help', 'aria-label': title, key: `trouble-${kind}` }, h('h2', {}, title), h('p', {}, text))),
    h('div', { class: 'columns' },
      h('div', { class: 'column-main' }, monitor.signal ? [
        h('section', { class: 'connect', 'aria-labelledby': 'connect-title', key: 'connect' }, h('h2', { id: 'connect-title' }, 'How the program reports'), howToCall(monitor)), month(),
      ] : [stats?.checks_total ? speedView(monitor.slow_after_ms) : null, month(), latest(monitor)]),
      h('aside', { class: 'panel column-side' },
        h('h2', {}, 'Incidents'), incidentList(),
        h('div', { class: 'section-head' }, h('h2', {}, 'Settings'),
          page.draft ? null : h('button', { type: 'button', class: 'button small quiet', onClick: () => { if (monitor.signal) { openSignal(monitor); return; } page.draft = Object.fromEntries(FIELDS.map(({ name, show }) => [name, show(valueOf(monitor, name))])); page.errors = {}; changed(); } }, 'Edit')),
        settings(monitor, navigate))),
  ], { banner });
}
