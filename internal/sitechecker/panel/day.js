import { h } from './dom.js';
import * as format from './format.js';
import { QUARTER, QUARTERS, onDesktop, state, threshold } from './store.js';

// The last 24 hours in quarters of an hour. A quarter without a single check
// stays empty: nobody knows how the sites were then.

export const dayOf = (id) => state.day?.sites.get(id) || null;

// Outages that people heard about, or would have heard about.
export function outagesSince(from, id = null) {
  return state.recentIncidents
    .filter((incident) => incident.failure_count >= threshold() && (!id || incident.monitor_id === id))
    .map((incident) => ({ incident, start: format.time(incident.first_failure_at), end: format.time(incident.resolved_at) }))
    .filter(({ end }) => !end || end >= from)
    .sort((a, b) => b.start - a.start);
}

export function absencesSince(from, to = new Date(), absences = state.overview?.absences) {
  return (absences || [])
    .map(({ from: start, to: end, reason }) => ({ start: new Date(Math.max(new Date(start), from)), end: new Date(Math.min(new Date(end), to)), reason }))
    .filter(({ start, end }) => end > start);
}

// The share of the time when the checks were running, from 0 to 1.
export function coverage(absences, from, to) {
  const missed = absences.reduce((sum, { start, end }) => sum + (end - start), 0);
  return to > from ? Math.max(0, 1 - missed / (to - from)) : 1;
}

export const share = (part) => (part >= 0.995 ? '100%' : `${Math.max(1, Math.floor(part * 100))}%`);

const ABSENT = { asleep: 'Computer asleep', closed: 'Site Checker closed', offline: 'No internet', unknown: 'Nothing was checked' };
const ABSENT_SERVER = { ...ABSENT, asleep: 'Server paused', closed: 'Site Checker stopped' };
export const absentText = (reason) => (onDesktop() ? ABSENT : ABSENT_SERVER)[reason] || ABSENT.unknown;

const bar = (index, height) => `M${index * 10} 100v-${height}h7v${height}z`;

function drawing(buckets, { isBad, height, label, className = '' }) {
  let [good, bad, none] = ['', '', ''];
  buckets.forEach((bucket, index) => {
    if (isBad(bucket, index)) bad += bar(index, 100);
    else if (!bucket.checks_total) none += bar(index, 4);
    else good += bar(index, height(bucket));
  });
  const path = (d, name) => (d ? h('path', { d, class: name }) : null);
  return h('svg', { class: `strip-bars ${className}`, viewBox: `0 0 ${QUARTERS * 10 - 3} 100`, preserveAspectRatio: 'none', role: 'img', 'aria-label': label },
    path(good, 'strip-good'), path(none, 'strip-empty'), path(bad, 'strip-down'));
}

// One site in the table. Slow sites have higher bars than fast ones.
export function siteDay(id, name) {
  const buckets = dayOf(id);
  if (!buckets) return h('div', { class: 'strip-bars' });
  const failed = buckets.reduce((sum, bucket) => sum + bucket.failed_checks, 0);
  const made = buckets.reduce((sum, bucket) => sum + bucket.checks_total, 0);
  return drawing(buckets, {
    label: `Last 24 hours of ${name}: ${made ? `${format.plural(made, 'check')}, ${failed ? `${failed} failed` : 'none failed'}` : 'no checks'}`,
    isBad: (bucket) => bucket.failed_checks > 0,
    height: (bucket) => Math.max(12, Math.round(Math.sqrt(Math.min(bucket.average_latency_ms, 1300) / 1300) * 75)),
  });
}

// All sites in one strip that stands on the edge of the banner.
export function sharedDay() {
  if (!state.day) return h('div', { class: 'strip' }, h('div', { class: 'strip-bars strip-shared' }));
  const { from, to, sites } = state.day;
  const all = Array.from({ length: QUARTERS }, (_, index) => {
    const sum = { checks_total: 0, failed_checks: 0, latency: 0 };
    for (const buckets of sites.values()) {
      const bucket = buckets[index];
      const good = bucket.checks_total - bucket.failed_checks;
      sum.checks_total += bucket.checks_total;
      sum.failed_checks += bucket.failed_checks;
      sum.latency += bucket.average_latency_ms * good;
    }
    const good = sum.checks_total - sum.failed_checks;
    return { ...sum, average_latency_ms: good ? sum.latency / good : 0 };
  });
  const outages = outagesSince(from);
  const inQuarter = (index, { start, end }) => start < +from + (index + 1) * QUARTER && (end || new Date()) > +from + index * QUARTER;
  const down = all.map((bucket, index) => bucket.failed_checks > 0 && outages.some((outage) => inQuarter(index, outage)));
  const peak = Math.max(1, ...all.map((bucket) => bucket.average_latency_ms));
  const absences = absencesSince(from).filter(({ start, end }) => end - start >= QUARTER);
  const story = [
    outages.length ? format.plural(outages.length, 'outage') : 'No outages',
    ...absences.map((absence) => `${absentText(absence.reason).toLowerCase()} from ${format.clock(absence.start)} to ${format.clock(absence.end)}`),
  ].join(', ');
  return h('div', { class: 'strip' },
    drawing(all, { className: 'strip-shared', label: `Last 24 hours. ${story}.`, isBad: (_, index) => down[index], height: (bucket) => Math.round(20 + 24 * (bucket.average_latency_ms / peak)) }),
    labels(from, to, outages, absences, down));
}

// The longest outage and the longest absence get a name if there is room.
function labels(from, to, outages, absences, down) {
  const place = (moment) => ((moment - from) / (to - from)) * 100;
  const longest = (list) => list.reduce((best, item) => (!best || (item.end || to) - item.start > (best.end || to) - best.start ? item : best), null);
  const outage = longest(outages);
  const absence = longest(absences);
  const parts = [];
  if (outage) {
    const end = outage.end || new Date();
    const right = place(end) < 76;
    parts.push(h('span', { class: `strip-label ${right ? '' : 'is-left'}`, key: 'outage', style: { left: `${right ? place(end) + 1.2 : Math.max(0, place(outage.start)) - 1}%` } }, `Down for ${outage.end ? format.duration(end - outage.start) : format.soFar(end - outage.start)}`));
  }
  if (absence) {
    const middle = Math.min(88, Math.max(12, (place(absence.start) + place(absence.end)) / 2));
    const crossed = down.some((isDown, index) => isDown && Math.abs((index / QUARTERS) * 100 - middle) < 13);
    if (!crossed) parts.push(h('span', { class: 'strip-label is-absence', key: 'absence', style: { left: `${middle}%` } }, `${absentText(absence.reason)}, ${format.clock(absence.start)} to ${format.clock(absence.end)}`));
  }
  return parts;
}

// Four times under the strip, at whole hours.
export function dayAxis() {
  if (!state.day) return h('div', { class: 'strip-axis' });
  const { from, to } = state.day;
  const marks = [6, 12, 18].map((hours) => {
    const moment = new Date(+from + hours * 3_600_000);
    moment.setMinutes(0, 0, 0);
    return moment;
  });
  return h('div', { class: 'strip-axis', 'aria-hidden': 'true' },
    h('span', {}, format.clock(from)),
    marks.map((moment) => h('span', { class: 'is-mark', style: { left: `${((moment - from) / (to - from)) * 100}%` } }, format.clock(moment))),
    h('span', { class: 'is-now' }, 'Now'));
}
