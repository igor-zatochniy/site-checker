import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed, refresh, checkNow, inParallel, statusOf, threshold, isLate, memory } from './store.js';
import { bars, closeButton, hidden, icons, offer, openAlertsHelp, openDialog, say, shell } from './parts.js';

const list = { filter: 'all', query: '', sort: 'status', direction: 1, picked: new Set() };

const ORDER = { down: 0, failing: 1, new: 2, up: 3, paused: 4 };
const LABELS = { down: 'Down', failing: 'Failing', new: 'Checking', up: 'Up', paused: 'Paused' };
const GROUPS = [['all', 'All'], ['down', 'Down'], ['up', 'Up'], ['paused', 'Paused']];
const inGroup = (status, group) => group === 'all' || group === status || (group === 'down' && status === 'failing') || (group === 'up' && status === 'new');

const COLUMNS = {
  site: (row) => row.name,
  status: (row) => ORDER[row.status],
  answer: (row) => (row.status === 'up' ? row.monitor.last_latency_ms || 0 : row.status === 'down' || row.status === 'failing' ? Infinity : -1),
  uptime: (row) => (row.stats.checks_total ? row.stats.uptime_percent : 101),
};

function rows() {
  return state.overview.items.map((item) => ({
    ...item,
    id: item.monitor.id,
    name: format.siteName(item.monitor.url),
    status: statusOf(item),
    busy: state.busy.has(item.monitor.id),
  }));
}

function visible(all) {
  const query = list.query.trim().toLowerCase();
  const value = COLUMNS[list.sort];
  return all
    .filter((row) => inGroup(row.status, list.filter) && (!query || row.name.toLowerCase().includes(query)))
    .sort((a, b) => {
      const [x, y] = [value(a), value(b)];
      return ((x > y) - (x < y)) * list.direction || a.name.localeCompare(b.name);
    });
}

function cause(row) {
  const { monitor, open_incident: incident } = row;
  return format.reason(monitor.last_error || incident?.last_error, monitor.last_status_code, monitor.timeout_seconds);
}

function answer(row) {
  if (row.busy) return 'Checking';
  if (row.status === 'paused') return 'Not checked';
  if (row.status === 'new') return row.recent_checks.length ? 'Waiting' : 'First check';
  if (row.status === 'up') return format.milliseconds(row.monitor.last_latency_ms || 0);
  return cause(row).short;
}

// Banner: the one thing to know right now

function banner(all) {
  const by = (status) => all.filter((row) => row.status === status);
  const [down, failing, fresh, active] = [by('down'), by('failing'), by('new'), all.filter((row) => row.status !== 'paused')];
  const watched = active.filter((row) => row.status !== 'new');

  if (active.length && active.every((row) => isLate(row.monitor))) {
    const last = Math.max(0, ...active.map((row) => format.time(row.monitor.last_checked_at)?.getTime() || 0));
    return hero('late', 'The checks have stopped', last
      ? `No results since ${format.since(new Date(last))}, so nobody knows how the sites are now. Restart Site Checker on the server.`
      : 'No results at all so far. Check that the scheduler and the worker run on the server.');
  }
  if (down.length) {
    const starts = down.map((row) => format.time(row.open_incident.first_failure_at)).filter(Boolean);
    const first = down[0];
    const single = down.length === 1;
    const alerted = down.map((row) => format.time(row.open_incident.last_alerted_at)).filter(Boolean);
    const message = alerted.length ? ` Alert at ${format.since(new Date(Math.max(...alerted)))}.` : state.settings?.alerts.enabled ? '' : [' Nobody got a message. ', h('button', { type: 'button', class: 'link on-color', onClick: openAlertsHelp }, 'Connect messages')];
    const what = single
      ? `${cause(first).short} since ${format.since(starts[0])}, ${format.plural(first.open_incident.failure_count, 'check')} in a row.`
      : `${down.slice(0, 3).map((row) => row.name).join(', ')}${down.length > 3 ? ` and ${down.length - 3} more` : ''}. The first one since ${format.since(new Date(Math.min(...starts)))}.`;
    return hero('down', single ? `${first.name} is down` : `${format.number(down.length)} sites are down`, [what, message],
      single ? h('a', { class: 'button dark', href: `/sites/${first.id}` }, 'See what happened') : null,
      h('button', { type: 'button', class: 'button line', onClick: () => check(down) }, down.some((row) => row.busy) ? 'Checking' : 'Check now'));
  }
  if (failing.length) {
    const first = failing[0];
    const count = first.open_incident.failure_count;
    return hero('failing', failing.length === 1 ? `${first.name} missed ${count === 1 ? 'a check' : `${count} checks`}` : `${failing.length} sites missed a check`,
      `${failing.length === 1 ? `${cause(first).short}. ` : ''}It may be a short glitch. A site counts as down after ${threshold()} failures in a row.`,
      h('button', { type: 'button', class: 'button line', onClick: () => check(failing) }, failing.some((row) => row.busy) ? 'Checking' : 'Check now'));
  }
  if (!active.length) return hero('paused', 'All checks are paused', 'Nobody hears about an outage until you resume them.');
  if (!watched.length) return hero('up', `Checking ${fresh.length === 1 ? fresh[0].name : `${fresh.length} sites`}`, 'The first results arrive in a few seconds.');
  return hero('up', watched.length === 1 ? `${watched[0].name} is up` : `All ${format.number(watched.length)} sites are up`, recap(all));
}

function hero(kind, title, text, ...actions) {
  return h('section', { class: `hero hero-${kind}` }, h('div', { class: 'wrap hero-row' },
    h('div', { class: 'hero-text' }, h('h1', { tabindex: '-1', 'aria-live': 'polite' }, title), h('p', {}, text)),
    actions.some(Boolean) ? h('div', { class: 'hero-actions' }, actions) : null));
}

const isNight = (date) => date.getHours() >= 22 || date.getHours() < 7;

export function weekOutages() {
  const from = Date.now() - 7 * format.DAY;
  return state.recentIncidents.filter((incident) => incident.failure_count >= threshold() && format.time(incident.first_failure_at) >= from);
}

// What the checks were worth this week, in the person's own numbers.
function recap(all) {
  const checks = all.reduce((sum, row) => sum + row.stats.checks_total, 0);
  const outages = weekOutages();
  const night = outages.filter((incident) => isNight(format.time(incident.first_failure_at))).length;
  const made = `${format.plural(checks, 'check')} in the last 7 days`;
  if (!outages.length) return `${made}, no outages.`;
  const caught = `${made}, ${format.plural(outages.length, 'outage')} caught`;
  if (!night) return `${caught}.`;
  return outages.length === 1 ? `${caught} at night.` : `${caught}, ${night === outages.length ? 'all' : night} of them at night.`;
}

// Actions

async function check(targets) {
  const results = await inParallel(targets, (row) => checkNow(row.monitor));
  await refresh();
  if (targets.length === 1) {
    const [{ value, error }] = results;
    const { name, monitor } = targets[0];
    if (error) return say(failure(error, `${name} was not checked.`));
    if (!value) return say(`The check of ${name} is still in the queue. The result appears here.`);
    return say(value.success ? `${name} answered in ${format.milliseconds(value.latency_ms)}.` : `${name}: ${lowerFirst(format.reason(value.error, value.status_code, monitor.timeout_seconds).short)}.`);
  }
  const done = results.filter(({ value }) => value);
  const good = done.filter(({ value }) => value.success).length;
  return say(`${format.plural(done.length, 'site')} checked, ${good === done.length ? 'all answered' : `${done.length - good} failed`}.`);
}

const lowerFirst = (text) => text[0].toLowerCase() + text.slice(1);
export const failure = (error, fallback) => (error.code === 'unreachable' ? 'The server does not answer. Nothing was changed.' : fallback);

async function setEnabled(targets, enabled, { undo = true } = {}) {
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

// Adding sites

const INTERVALS = [[60, '1 min'], [300, '5 min'], [900, '15 min'], [3600, '1 h']];
const freshForm = () => ({ text: '', problems: [], interval: 60, status: '200', wait: '5', ruleError: '', busy: false });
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
    url, interval_seconds: form.interval, timeout_seconds: Number(form.wait), expected_status: Number(form.status),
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
    return `${name} was not added, because the server did not answer. Try again.`;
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
    if (!state.overview?.items.some((item) => statusOf(item) === 'new')) break;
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
        h('p', { class: 'hint' }, `Now: status ${form.status || '…'} within ${form.wait || '…'} seconds, after redirects.`),
        h('div', { class: 'pair' },
          h('div', { class: 'field' }, h('label', { for: 'rule-status' }, 'Status code'),
            h('input', { id: 'rule-status', inputmode: 'numeric', value: form.status, 'aria-describedby': 'rule-error', onInput: (event) => { form.status = event.target.value; form.ruleError = ''; update(); } })),
          h('div', { class: 'field' }, h('label', { for: 'rule-wait' }, 'Wait, seconds'),
            h('input', { id: 'rule-wait', inputmode: 'numeric', value: form.wait, 'aria-describedby': 'rule-error', onInput: (event) => { form.wait = event.target.value; form.ruleError = ''; update(); } }))),
        h('span', { id: 'rule-error', class: 'error', role: 'alert' }, form.ruleError)),
      h('button', { type: 'submit', class: 'button big' }, form.busy ? 'Adding' : total > 1 ? `Add ${total} sites` : 'Add the site'));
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
      h('button', { type: 'submit', class: 'button big' }, first.busy ? 'Adding' : total > 1 ? `Watch ${total} sites` : 'Start watching')));
}

// The way from the first site to the first happy client

function setup(all) {
  const steps = [
    { done: true, text: 'Add your sites' },
    { done: Boolean(state.settings?.alerts.enabled), text: 'Get a message about every outage', action: h('button', { type: 'button', class: 'button small', onClick: openAlertsHelp }, 'Connect') },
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
  const ended = weekOutages().find((incident) => format.time(incident.resolved_at));
  const site = ended && state.overview.items.find((item) => item.monitor.id === ended.monitor_id);
  const span = ended && format.duration(format.time(ended.resolved_at) - format.time(ended.first_failure_at));
  return (site && offer({
    name: 'recovery',
    title: 'Hear when a site is back, too',
    text: `${format.siteName(site.monitor.url)} was down for ${span} this week.${ended.alert_count ? ' You got a message when it started.' : ''} Another message can say when it is over.`,
    message: 'Hello! I want Site Checker to send a message when a site is back up.',
  })) || (all.length >= 10 && offer({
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
  return h('table', { class: 'sites', role: 'table' },
    h('thead', { role: 'rowgroup' }, h('tr', { role: 'row' },
      h('td', { role: 'columnheader', class: 'c-pick' }, h('label', { class: 'pick' }, hidden('Select all sites shown'),
        h('input', { type: 'checkbox', checked: picked > 0 && picked === shown.length, indeterminate: picked > 0 && picked < shown.length, onChange: (event) => { shown.forEach((row) => (event.target.checked ? list.picked.add(row.id) : list.picked.delete(row.id))); changed(); } }))),
      sortButton('site', 'Site', 'c-site'),
      sortButton('status', 'Status', 'c-status'),
      h('th', { scope: 'col', role: 'columnheader', class: 'c-bars' }, 'Last 30 checks'),
      sortButton('answer', 'Answer', 'c-answer'),
      sortButton('uptime', `Uptime, ${state.overview.window_days} days`, 'c-uptime'),
      h('th', { scope: 'col', role: 'columnheader', class: 'c-every' }, 'Every'),
      h('td', { role: 'columnheader', class: 'c-act' }, hidden('Action')))),
    h('tbody', { role: 'rowgroup' }, shown.map(tableRow)));
}

function tableRow(row) {
  const bad = row.recent_checks.filter((point) => !point.success).length;
  const story = row.recent_checks.length ? `${format.plural(row.recent_checks.length, 'check')}, ${bad ? `${bad} failed` : 'none failed'}` : 'No checks yet';
  return h('tr', { role: 'row', key: row.id, class: `row-${row.status}${list.picked.has(row.id) ? ' is-picked' : ''}` },
    h('td', { role: 'cell', class: 'c-pick' }, h('label', { class: 'pick' }, hidden(`Select ${row.name}`),
      h('input', { type: 'checkbox', checked: list.picked.has(row.id), onChange: (event) => { if (event.target.checked) list.picked.add(row.id); else list.picked.delete(row.id); changed(); } }))),
    h('th', { scope: 'row', role: 'rowheader', class: 'c-site' }, h('a', { href: `/sites/${row.id}` }, row.name)),
    h('td', { role: 'cell', class: 'c-status' }, h('span', { class: `status status-${row.status}` }, icons[row.status](), LABELS[row.status])),
    h('td', { role: 'cell', class: 'c-bars' }, h('div', { class: 'bars', role: 'img', 'aria-label': story }, bars(row.recent_checks, { count: 30, top: 600, paused: row.status === 'paused' }))),
    h('td', { role: 'cell', class: 'c-answer' }, answer(row)),
    h('td', { role: 'cell', class: 'c-uptime' }, h('span', { class: 'small-label' }, 'Uptime '), format.percent(row.stats)),
    h('td', { role: 'cell', class: 'c-every' }, format.every(row.monitor.interval_seconds)),
    h('td', { role: 'cell', class: 'c-act' }, row.status === 'paused'
      ? h('button', { type: 'button', class: 'text-button', onClick: () => setEnabled([row], true) }, 'Resume', hidden(` ${row.name}`))
      : h('button', { type: 'button', class: 'text-button', onClick: () => check([row]) }, row.busy ? 'Checking' : 'Check now', hidden(` ${row.name}`))));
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
    h('button', { type: 'button', class: 'button small ghost', onClick: () => { list.picked.clear(); changed(); } }, 'Clear'));
}

export function sitesView() {
  if (!state.overview) return shell('Sites', h('p', { class: 'loading' }, state.unreachable ? '' : 'Loading your sites'));
  const all = rows();
  if (!all.length) return shell('Sites', firstRun());

  const shown = visible(all);
  const groups = GROUPS.map(([id, label]) => [id, label, all.filter((row) => inGroup(row.status, id)).length]).filter(([id, , total]) => id === 'all' || total || list.filter === id);
  return shell('Sites', [
    setup(all),
    h('div', { class: 'tools', key: 'tools' },
      h('div', { class: 'chips', role: 'group', 'aria-label': 'Show' }, groups.map(([id, label, total]) =>
        h('button', { type: 'button', class: 'chip', 'aria-pressed': String(list.filter === id), onClick: () => { list.filter = id; changed(); } }, `${label} ${format.number(total)}`))),
      all.length > 7 ? h('div', { class: 'find' }, h('label', { for: 'find', class: 'visually-hidden' }, 'Find a site'),
        h('input', { id: 'find', type: 'search', placeholder: 'Find a site', value: list.query, onInput: (event) => { list.query = event.target.value; changed(); } })) : null),
    shown.length ? table(all, shown) : h('div', { class: 'nothing' },
      h('p', {}, list.query ? `No site matches “${list.query}”.` : 'No sites here right now.'),
      h('button', { type: 'button', class: 'link', onClick: () => { Object.assign(list, { filter: 'all', query: '' }); changed(); } }, 'Show all sites')),
    h('p', { class: 'updated', key: 'updated' }, `Updated ${format.ago(state.overviewAt)}. The list refreshes by itself.`),
    offers(all),
    bulk(all),
  ], { banner: banner(all) });
}
