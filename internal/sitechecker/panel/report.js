import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { changed, memory, state, threshold } from './store.js';
import { copyAndSay, logo, offer, shell } from './parts.js';
import { absencesSince, coverage, share } from './day.js';

const PROJECT_URL = 'https://github.com/igor-zatochniy/site-checker';

// Whole days, today included, so that the weekday labels match the bars.
const lastDays = (count) => (now) => [
  new Date(now.getFullYear(), now.getMonth(), now.getDate() - count + 1),
  new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1),
];

const PERIODS = [
  { id: 'week', label: 'Last 7 days', buckets: 56, range: lastDays(7) },
  { id: 'month', label: 'Last 30 days', buckets: 60, range: lastDays(30) },
  { id: 'calendar', label: 'Last calendar month', buckets: 60, range: (now) => [new Date(now.getFullYear(), now.getMonth() - 1, 1), new Date(now.getFullYear(), now.getMonth(), 1)] },
];

const report = {
  period: 'week', chosen: null, client: '', agency: memory.get('agency') || '', signature: memory.get('signature') !== 'off',
  data: null, failed: false, version: 0, search: null,
};

export async function load() {
  const { range, buckets } = PERIODS.find(({ id }) => id === report.period);
  const [from, to] = range(new Date());
  const version = ++report.version;
  report.failed = false;
  try {
    const data = await api.report({ from, to, buckets, ids: report.chosen ? [...report.chosen] : [] });
    if (version !== report.version) return;
    report.data = { from, to, items: data.items, absences: data.absences };
  } catch {
    if (version !== report.version) return;
    report.failed = true;
  }
  changed();
}

function start(search) {
  report.search = search;
  const ids = new URLSearchParams(search).get('sites')?.split(',').filter(Boolean);
  report.chosen = ids?.length ? new Set(ids) : null;
  report.data = null;
  load();
}

// Findings: what a client wants to know first

function findings({ from, to, items, absences }) {
  const until = Math.min(to, Date.now());
  const begun = new Date(Math.max(from, Math.min(until, ...items.map(({ monitor }) => format.time(monitor.created_at)))));
  const sites = items.map(({ monitor, stats, buckets, incidents }) => {
    const outages = incidents.filter((incident) => incident.failure_count >= threshold()).map((incident) => {
      const start = new Date(Math.max(format.time(incident.first_failure_at), from));
      const end = format.time(incident.resolved_at);
      return { start, end, span: Math.min(end || until, until) - start, reason: format.reason(incident.last_error, 0, monitor.timeout_seconds) };
    }).sort((a, b) => b.span - a.span);
    return { id: monitor.id, name: format.siteName(monitor.url), stats, buckets, outages, down: outages.reduce((sum, outage) => sum + outage.span, 0), glitches: incidents.length - outages.length };
  });
  sites.sort((a, b) => b.down - a.down || a.name.localeCompare(b.name));
  const checked = sites.filter((site) => site.stats.checks_total);
  const fell = checked.filter((site) => site.outages.length);
  const byAnswer = checked.filter((site) => site.stats.average_latency_ms).sort((a, b) => b.stats.average_latency_ms - a.stats.average_latency_ms);
  return {
    sites, checked, fell,
    checks: checked.reduce((sum, site) => sum + site.stats.checks_total, 0),
    failures: checked.reduce((sum, site) => sum + site.stats.failed_checks, 0),
    // On a person's own computer the checks stop when it sleeps.
    covered: coverage(absencesSince(begun, new Date(until), absences), begun, until),
    slowest: byAnswer[0], fastest: byAnswer.length > 1 ? byAnswer.at(-1) : null,
  };
}

const isNight = (date) => date.getHours() >= 22 || date.getHours() < 7;
const SLOW = 1000;

const WHOLE = 0.99;

function headline({ checked, fell, covered }) {
  const total = checked.length;
  if (!fell.length && covered < WHOLE) return total === 1 ? 'Your site was up at every check' : 'Your sites were up at every check';
  if (total === 1) return fell.length ? `Your site was down for ${format.duration(fell[0].down)}` : 'Your site stayed up';
  if (!fell.length) return `All ${total <= 10 ? format.word(total).toLowerCase() : format.number(total)} of your sites stayed up`;
  if (fell.length === total) return 'Every one of your sites went down';
  return `${format.word(fell.length)} of your ${total <= 10 ? format.word(total).toLowerCase() : format.number(total)} sites went down`;
}

const lead = (found) => `${story(found)}${found.covered < WHOLE ? ` The checks were running ${share(found.covered)} of the time.` : ''}`;

function story({ checks, checked, failures, fell, slowest }) {
  if (!fell.length) {
    const slow = slowest?.stats.average_latency_ms > SLOW;
    const tail = checked.length === 1 ? `The site ${slow ? 'is slow enough to fix now' : 'also answered fast'}.` : slow ? 'One site is slow enough to fix now.' : 'Every site also answered fast.';
    return failures ? `${format.number(checks)} checks. ${failures === 1 ? 'One failed, and the site was back right away.' : `${format.number(failures)} failed, and each time the site was back right away.`}` : `${format.number(checks)} checks and not one failure. ${tail}`;
  }
  const longest = fell.flatMap((site) => site.outages).sort((a, b) => b.span - a.span)[0];
  const total = fell.reduce((sum, site) => sum + site.down, 0);
  const began = `${isNight(longest.start) ? 'at night, ' : ''}${format.when(longest.start)}`;
  return fell.length === 1 && fell[0].outages.length === 1
    ? `It happened ${began}. The other checks went well.`
    : `${format.sentence(format.duration(total))} in total. The longest outage began ${began}.`;
}

function advice({ fell, slowest }) {
  const items = fell.slice(0, 3).map((site) => {
    const { start, reason } = site.outages[0];
    const at = `${format.weekday(start)} at ${format.clock(start)}`;
    switch (reason.kind) {
      case 'busy': return `Check the hosting limits of ${site.name}. ${reason.short} means the server was busy or in maintenance.`;
      case 'broken': return `Look at the error log of ${site.name} for ${at}. ${reason.short} is an error in the site itself.`;
      case 'missing': return `Restore the page ${site.name} or redirect it to a new address.`;
      case 'denied': return `Check the firewall of ${site.name}. It turned the checks away and could do the same to visitors.`;
      case 'certificate': return `Renew the HTTPS certificate of ${site.name} and turn on automatic renewal.`;
      case 'domain': return `Check when the domain of ${site.name} expires and who manages its DNS.`;
      default: return `Ask the host of ${site.name} whether a backup or an update ran on ${at}.`;
    }
  });
  if (slowest?.stats.average_latency_ms > SLOW) items.push(`Speed up ${slowest.name}. It takes ${format.milliseconds(slowest.stats.average_latency_ms)} to answer on average.`);
  return items.length ? items : ['Nothing urgent. Keep the checks running: a quiet period says little about the next one.'];
}

// Takes the texts from the sheet, because a person may have edited them.
function plainText(found, period) {
  const text = (selector) => document.querySelector(`.sheet ${selector}`).innerText.trim();
  return [
    `${text('h1')}, ${period}.`,
    text('.sheet-lead'),
    '',
    ...found.fell.slice(0, 5).map((site) => `${site.name}: down for ${format.duration(site.down)}, uptime ${format.percent(site.stats)}`),
    ...(found.fell.length ? [''] : []),
    'What I would do next:',
    ...text('.sheet-next [contenteditable]').split(/\n+/).map((item, index) => `${index + 1}. ${item}`),
  ].join('\n');
}

// A site added last week has no checks from last month. The report names the
// days that were really covered.
function coveredPeriod({ from, to, items }) {
  const covered = items.map(({ buckets }) => buckets.findIndex((bucket) => bucket.checks_total)).filter((index) => index >= 0);
  const width = items.length ? (to - from) / items[0].buckets.length : 0;
  const start = covered.length ? new Date(+from + Math.min(...covered) * width) : from;
  return format.period(start, new Date(to - 1));
}

// The sheet that the client sees

// Every text of the report can be edited in place before it is sent.
const editable = (label, ...children) => h('div', {
  contenteditable: 'true', role: 'textbox', 'aria-multiline': 'true', 'aria-label': label, spellcheck: 'false',
  onInput: (event) => { event.currentTarget.viewEdited = true; },
}, ...children);

function highlights(found) {
  const card = (kind, big, name, text) => h('div', { class: `sheet-card ${kind}` }, h('strong', { class: 'sheet-big' }, big), h('strong', {}, name), h('span', {}, text));
  if (found.fell.length) {
    return found.fell.slice(0, 2).map((site, index) => {
      const outage = site.outages[0];
      const times = `${format.weekday(outage.start)}, ${format.day(outage.start)}, ${format.clock(outage.start)}${outage.end ? ` to ${format.clock(outage.end)}` : ', not over yet'}`;
      return card(index ? 'is-soft' : 'is-strong', format.sentence(format.duration(site.down)), site.name, `${times}. ${outage.reason.short}${site.outages.length > 1 ? `. ${site.outages.length} outages in total` : ''}`);
    });
  }
  if (found.checked.length === 1) {
    const [{ name, stats }] = found.checked;
    return [card('is-calm', format.percent(stats), name, 'Uptime'), card('is-calm', format.milliseconds(stats.average_latency_ms), name, 'Average answer')];
  }
  return [
    found.slowest ? card(found.slowest.stats.average_latency_ms > SLOW ? 'is-soft' : 'is-calm', format.milliseconds(found.slowest.stats.average_latency_ms), found.slowest.name, 'The slowest on average') : null,
    found.fastest ? card('is-calm', format.milliseconds(found.fastest.stats.average_latency_ms), found.fastest.name, 'The fastest on average') : null,
  ];
}

function strip(buckets) {
  const peak = Math.max(600, ...buckets.map((bucket) => bucket.average_latency_ms));
  return h('div', { class: 'bars', 'aria-hidden': 'true' }, buckets.map((bucket) => h('span', {
    class: !bucket.checks_total ? 'bar bar-none' : bucket.failed_checks ? 'bar bar-bad' : 'bar',
    style: { height: !bucket.checks_total ? '2px' : bucket.failed_checks ? '100%' : `${Math.max(12, Math.round((bucket.average_latency_ms / peak) * 62))}%` },
  })));
}

function axis({ from, to }) {
  const days = Math.round((to - from) / format.DAY);
  if (days > 7) return h('span', { class: 'axis' }, h('span', {}, format.day(from)), h('span', {}, format.day(new Date(to - 1))));
  return h('span', { class: 'axis' }, Array.from({ length: days }, (_, index) => h('span', {}, format.weekday(new Date(+from + (index + 0.5) * format.DAY)).slice(0, 3))));
}

function sheet(data, found, period) {
  const key = `${report.version}`;
  return h('article', { class: 'sheet', 'aria-label': 'Report preview', key },
    h('header', { class: 'sheet-head' },
      h('strong', { class: 'sheet-agency' }, report.agency || 'Website report'),
      h('span', {}, report.client ? `${report.client}, ${period}` : period)),
    h('h1', {}, editable('Headline', headline(found))),
    h('div', { class: 'sheet-lead' }, editable('Summary', lead(found))),
    h('div', { class: 'sheet-cards' }, highlights(found)),
    h('table', { class: 'sheet-table' },
      h('thead', {}, h('tr', {}, h('th', { scope: 'col' }, 'Site'), h('th', { scope: 'col', class: 'sheet-strip' }, axis(data)), h('th', { scope: 'col', class: 'right' }, 'Uptime'), h('th', { scope: 'col', class: 'right' }, 'Average'))),
      h('tbody', {}, found.sites.map(({ id, name, stats, buckets }) => h('tr', { key: id },
        h('th', { scope: 'row' }, name), h('td', { class: 'sheet-strip' }, strip(buckets)),
        h('td', { class: 'right' }, format.percent(stats)),
        h('td', { class: 'right' }, stats.checks_total > stats.failed_checks ? format.milliseconds(stats.average_latency_ms) : 'No data'))))),
    h('section', { class: 'sheet-next' }, h('h2', {}, 'What I would do next'),
      editable('Next steps', h('ol', {}, advice(found).map((item) => h('li', {}, item))))),
    h('footer', { class: 'sheet-foot' },
      h('span', {}, `${format.number(found.checks)} checks, ${period}.${found.covered < WHOLE ? ` Checked ${share(found.covered)} of the time.` : ''}`),
      report.signature ? h('a', { href: PROJECT_URL, target: '_blank', rel: 'noopener' }, logo(), 'Checked with Site Checker') : null));
}

// Controls

let reloadTimer;
function sitePicker() {
  const sites = (state.overview?.items || []).map((item) => ({ id: item.monitor.id, name: format.siteName(item.monitor.url) })).sort((a, b) => a.name.localeCompare(b.name));
  const isChosen = (id) => !report.chosen || report.chosen.has(id);
  const total = sites.filter(({ id }) => isChosen(id)).length;
  const set = (ids) => { report.chosen = ids.size === sites.length ? null : ids; changed(); clearTimeout(reloadTimer); reloadTimer = setTimeout(load, 350); };
  return h('details', { class: 'picker' },
    h('summary', {}, total === sites.length ? `${total > 1 ? 'All ' : ''}${format.plural(total, 'site')}` : `${total} of ${format.plural(sites.length, 'site')}`),
    h('div', { class: 'picker-list' }, sites.map(({ id, name }) => h('label', { class: 'check', key: id },
      h('input', { type: 'checkbox', checked: isChosen(id), onChange: (event) => { const ids = new Set(sites.map((site) => site.id).filter(isChosen)); if (event.target.checked) ids.add(id); else ids.delete(id); if (ids.size) set(ids); else { event.target.checked = true; } } }),
      h('span', {}, name)))));
}

function markSent() {
  memory.set('report-sent', '1');
  changed();
}

function controls(found, period) {
  const text = (id, label, name, placeholder) => h('div', { class: 'field' }, h('label', { for: id }, label),
    h('input', { id, value: report[name], placeholder, onInput: (event) => { report[name] = event.target.value; if (name === 'agency') memory.set('agency', report.agency); changed(); } }));
  return h('aside', { class: 'panel report-controls', 'aria-label': 'Report settings' },
    h('h1', { tabindex: '-1' }, 'Client report'),
    h('fieldset', { class: 'field' }, h('legend', {}, 'Period'),
      h('div', { class: 'choices is-column' }, PERIODS.map(({ id, label }) => h('label', { class: 'choice' },
        h('input', { type: 'radio', name: 'period', checked: report.period === id, onChange: () => { report.period = id; load(); } }), h('span', {}, label))))),
    h('div', { class: 'field' }, h('span', { class: 'label' }, 'Sites'), sitePicker()),
    text('client', 'Client', 'client', 'Kvitka Shop'),
    text('agency', 'Your name or agency', 'agency', 'Bright Agency'),
    h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: report.signature, onChange: (event) => { report.signature = event.target.checked; memory.set('signature', report.signature ? 'on' : 'off'); changed(); } }),
      h('span', {}, 'Mention Site Checker at the bottom')),
    found?.checked.length ? h('div', { class: 'report-actions' },
      h('button', { type: 'button', class: 'button big', onClick: () => { markSent(); window.print(); } }, 'Save as PDF'),
      h('button', { type: 'button', class: 'button quiet', onClick: () => { markSent(); copyAndSay(plainText(found, period), 'The summary is copied. Paste it into a chat or an email.'); } }, 'Copy as a message')) : null,
    h('p', { class: 'hint' }, 'Click the headline, the summary or the next steps in the report to edit them.'));
}

export function reportView(search) {
  if (report.search !== search) start(search);
  const { data } = report;
  const found = data && findings(data);
  const period = data ? coveredPeriod(data) : '';
  const preview = !data ? h('p', { class: 'loading' }, report.failed ? 'The report did not load. Choose the period again to retry.' : 'Building the report')
    : found.checked.length ? sheet(data, found, period)
      : h('div', { class: 'nothing' }, h('p', {}, data.items.length ? 'No checks in this period yet. Choose another period, or come back when the sites have some history.' : 'Add your first site, and its report appears here.'), h('a', { class: 'button', href: '/' }, 'Go to the sites'));
  return shell('Report', [
    h('div', { class: 'report' }, controls(found, period), h('div', { class: 'report-preview' }, preview)),
    found?.checked.length ? offer({
      name: 'reports',
      title: 'Reports that send themselves',
      text: 'Each client can get this report every month by email, with your logo and in your colours.',
      message: 'Hello! I want Site Checker to send monthly client reports with my logo.',
    }) : null,
  ]);
}
