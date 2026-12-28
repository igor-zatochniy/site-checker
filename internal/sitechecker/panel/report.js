import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { changed, memory, state, threshold } from './store.js';
import { copyAndSay, logo, offer, shell } from './parts.js';
import { absencesSince, coverage } from './day.js';
import { hasReports, monthlyHint } from './monthly.js';
import { languageChoice, languageOf, likelyLanguage, reasonIn } from './languages.js';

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

// The name from the monthly reports, until a person types another one here.
const agency = () => report.agency ?? state.settings?.reports?.name ?? '';

const report = {
  period: 'week', chosen: null, client: '', agency: memory.get('agency'), signature: memory.get('signature') !== 'off',
  // The language that a person chose for this report.
  language: null, data: null, failed: false, version: 0, search: null,
};

export async function load() {
  const { range, buckets } = PERIODS.find(({ id }) => id === report.period);
  const [from, to] = range(new Date());
  const version = ++report.version;
  report.failed = false;
  try {
    const data = await api.report({ from, to, buckets, ids: report.chosen ? [...report.chosen] : [] });
    if (version !== report.version) return;
    report.data = { from, to, items: data.items.filter(({ monitor }) => !monitor.signal), absences: data.absences };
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
  report.language = null;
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

const answerTime = (site) => site?.stats.average_latency_ms || 0;
const covered = (t, found) => (found.covered < WHOLE ? ` ${t.covered(t.share(found.covered))}` : '');

function headline(t, { checked, fell, covered: part }) {
  if (!fell.length) return part < WHOLE ? t.upWhenChecked : t.stayedUp(checked.length);
  return checked.length === 1 ? t.siteDown(t.duration(fell[0].down)) : t.sitesDown(fell.length, checked.length);
}

const lead = (t, found) => story(t, found) + covered(t, found);

function story(t, { checks, checked, failures, fell, slowest }) {
  if (!fell.length) return failures ? t.someFailures(checks, failures) : `${t.noFailures(checks)} ${t.speed(checked.length, answerTime(slowest) > SLOW)}`;
  const longest = fell.flatMap((site) => site.outages).sort((a, b) => b.span - a.span)[0];
  // A client may read the report days later, so it names no "today".
  const when = t.when(longest.start);
  const began = isNight(longest.start) ? t.atNight(when) : when;
  return fell.length === 1 && fell[0].outages.length === 1 ? t.oneOutage(began) : t.outages(t.duration(fell.reduce((sum, site) => sum + site.down, 0)), began);
}

function advice(t, { fell, slowest }) {
  const items = fell.slice(0, 3).map((site) => {
    const { start, reason } = site.outages[0];
    return (t.advice[reason.kind] || t.advice.other)(site.name, t.when(start), reasonIn(t, reason));
  });
  if (answerTime(slowest) > SLOW) items.push(t.advice.slow(slowest.name, t.milliseconds(answerTime(slowest))));
  return items.length ? items : [t.advice.nothing];
}

// Takes the texts from the sheet, because a person may have edited them.
function plainText(t, found, period) {
  const text = (selector) => document.querySelector(`.sheet ${selector}`).innerText.trim();
  return [
    `${text('h1')}, ${period.replace(/\.$/, '')}.`,
    text('.sheet-lead'),
    '',
    ...found.fell.slice(0, 5).map((site) => t.line(site.name, t.duration(site.down), t.percent(site.stats))),
    ...(found.fell.length ? [''] : []),
    `${t.next}:`,
    ...text('.sheet-next [contenteditable]').split(/\n+/).map((item, index) => `${index + 1}. ${item}`),
  ].join('\n');
}

// A site added last week has no checks from last month. The report names the
// days that were really covered.
function coveredPeriod(t, { from, to, items }) {
  const covered = items.map(({ buckets }) => buckets.findIndex((bucket) => bucket.checks_total)).filter((index) => index >= 0);
  const width = items.length ? (to - from) / items[0].buckets.length : 0;
  const start = covered.length ? new Date(+from + Math.min(...covered) * width) : from;
  return t.period(start, new Date(to - 1));
}

// The sheet that the client sees

// Every text of the report can be edited in place before it is sent.
const editable = (label, ...children) => h('div', {
  contenteditable: 'true', role: 'textbox', 'aria-multiline': 'true', 'aria-label': label, spellcheck: 'false',
  onInput: (event) => { event.currentTarget.viewEdited = true; },
}, ...children);

function highlights(t, found) {
  const card = (kind, big, name, text) => h('div', { class: `sheet-card ${kind}` }, h('strong', { class: 'sheet-big' }, big), h('strong', {}, name), h('span', {}, text));
  if (found.fell.length) {
    return found.fell.slice(0, 2).map((site, index) => {
      const outage = site.outages[0];
      const times = t.times(t.weekday(outage.start), t.day(outage.start), t.clock(outage.start), outage.end && t.clock(outage.end));
      return card(index ? 'is-soft' : 'is-strong', format.sentence(t.duration(site.down)), site.name, [format.sentence(times), reasonIn(t, outage.reason), site.outages.length > 1 ? t.inTotal(site.outages.length) : null].filter(Boolean).join('. '));
    });
  }
  if (found.checked.length === 1) {
    const [{ name, stats }] = found.checked;
    return [card('is-calm', t.percent(stats), name, t.uptime), card('is-calm', t.milliseconds(stats.average_latency_ms), name, t.averageAnswer)];
  }
  return [
    found.slowest ? card(answerTime(found.slowest) > SLOW ? 'is-soft' : 'is-calm', t.milliseconds(answerTime(found.slowest)), found.slowest.name, t.slowest) : null,
    found.fastest ? card('is-calm', t.milliseconds(answerTime(found.fastest)), found.fastest.name, t.fastest) : null,
  ];
}

function strip(buckets) {
  const peak = Math.max(600, ...buckets.map((bucket) => bucket.average_latency_ms));
  return h('div', { class: 'bars', 'aria-hidden': 'true' }, buckets.map((bucket) => h('span', {
    class: !bucket.checks_total ? 'bar bar-none' : bucket.failed_checks ? 'bar bar-bad' : 'bar',
    style: { height: !bucket.checks_total ? '2px' : bucket.failed_checks ? '100%' : `${Math.max(12, Math.round((bucket.average_latency_ms / peak) * 62))}%` },
  })));
}

function axis(t, { from, to }) {
  const days = Math.round((to - from) / format.DAY);
  if (days > 7) return h('span', { class: 'axis' }, h('span', {}, t.day(from)), h('span', {}, t.day(new Date(to - 1))));
  return h('span', { class: 'axis' }, Array.from({ length: days }, (_, index) => h('span', {}, t.shortWeekday(new Date(+from + (index + 0.5) * format.DAY)))));
}

function sheet(t, data, found, period) {
  return h('article', { class: 'sheet', 'aria-label': 'Report preview', lang: t.code, key: `${report.version}${t.code}` },
    h('header', { class: 'sheet-head' },
      state.settings?.reports?.logo ? h('img', { class: 'sheet-logo', src: state.settings.reports.logo, alt: '' }) : null,
      h('strong', { class: 'sheet-agency' }, agency() || (state.settings?.reports?.logo ? '' : t.title)),
      h('span', {}, report.client ? `${report.client}, ${period}` : period)),
    h('h1', {}, editable('Headline', headline(t, found))),
    h('div', { class: 'sheet-lead' }, editable('Summary', lead(t, found))),
    h('div', { class: 'sheet-cards' }, highlights(t, found)),
    h('table', { class: 'sheet-table' },
      h('thead', {}, h('tr', {}, h('th', { scope: 'col' }, t.site), h('th', { scope: 'col', class: 'sheet-strip' }, axis(t, data)), h('th', { scope: 'col', class: 'right' }, t.uptime), h('th', { scope: 'col', class: 'right' }, t.average))),
      h('tbody', {}, found.sites.map(({ id, name, stats, buckets }) => h('tr', { key: id },
        h('th', { scope: 'row' }, name), h('td', { class: 'sheet-strip' }, strip(buckets)),
        h('td', { class: 'right' }, t.percent(stats)),
        h('td', { class: 'right' }, stats.checks_total > stats.failed_checks ? t.milliseconds(stats.average_latency_ms) : t.noData))))),
    h('section', { class: 'sheet-next' }, h('h2', {}, t.next),
      editable('Next steps', h('ol', {}, advice(t, found).map((item) => h('li', {}, item))))),
    h('footer', { class: 'sheet-foot' },
      h('span', {}, t.checksIn(found.checks, period) + covered(t, found)),
      report.signature ? h('a', { href: PROJECT_URL, target: '_blank', rel: 'noopener' }, logo(), t.signature) : null));
}

// Controls

let reloadTimer;
function sitePicker() {
  const sites = (state.overview?.items || []).filter((item) => !item.monitor.signal).map((item) => ({ id: item.monitor.id, name: format.siteName(item.monitor.url) })).sort((a, b) => a.name.localeCompare(b.name));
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

function controls(t, found, period) {
  const text = (id, label, name, placeholder) => h('div', { class: 'field' }, h('label', { for: id }, label),
    h('input', { id, value: name === 'agency' ? agency() : report[name], placeholder, onInput: (event) => { report[name] = event.target.value; if (name === 'agency') memory.set('agency', report.agency); changed(); } }));
  return h('aside', { class: 'panel report-controls', 'aria-label': 'Report settings' },
    h('h1', { tabindex: '-1' }, 'Client report'),
    h('fieldset', { class: 'field' }, h('legend', {}, 'Period'),
      h('div', { class: 'choices is-column' }, PERIODS.map(({ id, label }) => h('label', { class: 'choice' },
        h('input', { type: 'radio', name: 'period', checked: report.period === id, onChange: () => { report.period = id; load(); } }), h('span', {}, label))))),
    h('div', { class: 'field' }, h('span', { class: 'label' }, 'Sites'), sitePicker()),
    languageChoice(t.code, (code) => { report.language = code; changed(); }),
    text('client', 'Client', 'client', 'Kvitka Shop'),
    text('agency', 'Your name or agency', 'agency', 'Bright Agency'),
    h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: report.signature, onChange: (event) => { report.signature = event.target.checked; memory.set('signature', report.signature ? 'on' : 'off'); changed(); } }),
      h('span', {}, 'Mention Site Checker at the bottom')),
    found?.checked.length ? h('div', { class: 'report-actions' },
      h('button', { type: 'button', class: 'button big', onClick: () => { markSent(); window.print(); } }, 'Save as PDF'),
      h('button', { type: 'button', class: 'button quiet', onClick: () => { markSent(); copyAndSay(plainText(t, found, period), 'The summary is copied. Paste it into a chat or an email.'); } }, 'Copy as a message')) : null,
    h('p', { class: 'hint' }, 'Click the headline, the summary or the next steps in the report to edit them.'));
}

// One client has one language. Sites with different ones say nothing.
function languageOfSites(items = []) {
  const chosen = new Set(items.map(({ monitor }) => monitor.client_language).filter(Boolean));
  return chosen.size === 1 ? [...chosen][0] : null;
}

export function reportView(search) {
  if (report.search !== search) start(search);
  const { data } = report;
  const found = data && findings(data);
  const t = languageOf(report.language) || likelyLanguage(languageOfSites(data?.items));
  const period = data ? coveredPeriod(t, data) : '';
  const preview = !data ? h('p', { class: 'loading' }, report.failed ? 'The report did not load. Choose the period again to retry.' : 'Building the report')
    : found.checked.length ? sheet(t, data, found, period)
      : h('div', { class: 'nothing' }, h('p', {}, data.items.length ? 'No checks in this period yet. Choose another period, or come back when the sites have some history.' : 'Add your first site, and its report appears here.'), h('a', { class: 'button', href: '/' }, 'Go to the sites'));
  return shell('Report', [
    h('div', { class: 'report' }, controls(t, found, period), h('div', { class: 'report-preview' }, preview)),
    hasReports() ? monthlyHint() : found?.checked.length ? offer({
      name: 'reports',
      title: 'Reports that send themselves',
      text: 'Each client can get this report every month by email, with your logo and in your colours.',
      message: 'Hello! I want Site Checker to send monthly client reports with my logo.',
    }) : null,
  ]);
}
