import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { changed } from './store.js';

// How the answer time of one site changes. One point is the average of all the
// answers in its part of the period.

const PERIODS = [
  { id: 'day', label: '24 hours', span: format.DAY, points: 96, part: 'quarter of an hour', keep: 60_000 },
  { id: 'week', label: '7 days', span: 7 * format.DAY, points: 84, part: '2 hours', keep: 300_000 },
  { id: 'month', label: '30 days', span: 30 * format.DAY, points: 120, part: '6 hours', keep: 300_000 },
];
const speed = { site: null, period: PERIODS[0], data: null, failed: false, version: 0, pointed: null };

export async function loadSpeed(site) {
  if (speed.site !== site) Object.assign(speed, { site, data: null, pointed: null });
  const { period, data } = speed;
  if (!site || (data?.period === period && Date.now() - data.to < period.keep)) return;
  const version = ++speed.version;
  const to = new Date();
  try {
    const report = await api.report({ from: new Date(to - period.span), to, buckets: period.points, ids: [site] });
    if (version !== speed.version) return;
    Object.assign(speed, { data: { period, to, buckets: report.items[0]?.buckets || [] }, failed: false });
  } catch {
    if (version !== speed.version) return;
    speed.failed = true;
  }
  changed();
}

function choose(period) {
  Object.assign(speed, { period, pointed: null });
  changed();
  loadSpeed(speed.site);
}

const answered = (bucket) => bucket.checks_total > bucket.failed_checks;

// The top of the scale is a round number, so that its half is easy to read.
function scaleFor(peak) {
  const power = 10 ** Math.floor(Math.log10(Math.max(peak, 1)));
  return [1, 2, 4, 6, 8, 10].map((step) => step * power).find((top) => top >= peak);
}

function line(points, top) {
  let [path, area, start, last] = ['', '', null, null];
  const finish = () => {
    if (start === null) return;
    // A single point between two gaps is still visible as a short line.
    if (start === last) path += 'h0.6';
    area += `L${last + 0.5} 100L${start + 0.5} 100z`;
    start = null;
  };
  points.forEach((bucket, index) => {
    if (!answered(bucket)) return finish();
    const spot = `${index + 0.5} ${(100 - (bucket.average_latency_ms / top) * 100).toFixed(2)}`;
    path += `${start === null ? 'M' : 'L'}${spot}`;
    area += `${start === null ? 'M' : 'L'}${spot}`;
    if (start === null) start = index;
    last = index;
  });
  finish();
  return { path, area };
}

function moments(from, { id, span }) {
  return [0, 0.25, 0.5, 0.75].map((part) => {
    const moment = new Date(+from + span * part);
    return { part, text: id === 'day' ? format.clock(moment) : format.day(moment) };
  });
}

function plot({ period, to, buckets }, limit) {
  const from = new Date(to - period.span);
  const peak = Math.max(...buckets.filter(answered).map((bucket) => bucket.average_latency_ms));
  const top = scaleFor(peak * 1.05);
  const limitShown = limit > 0 && limit <= top;
  const { path, area } = line(buckets, top);
  const width = period.span / buckets.length;
  const spanOf = (index) => {
    const start = new Date(+from + index * width);
    const end = new Date(+start + width);
    return `${format.moment(start)} to ${format.startOfDay(start) < format.startOfDay(end) ? format.moment(end).toLowerCase() : format.clock(end)}`;
  };
  const said = (index) => {
    const bucket = buckets[index];
    if (!bucket.checks_total) return `${spanOf(index)}: no checks`;
    return `${spanOf(index)}: ${answered(bucket) ? format.seconds(bucket.average_latency_ms) : 'no answer'}`;
  };
  const slowest = buckets.reduce((best, bucket, index) => (answered(bucket) && (best < 0 || bucket.average_latency_ms > buckets[best].average_latency_ms) ? index : best), -1);
  const made = buckets.reduce((sum, bucket) => sum + bucket.checks_total - bucket.failed_checks, 0);
  const average = buckets.reduce((sum, bucket) => sum + bucket.average_latency_ms * (bucket.checks_total - bucket.failed_checks), 0) / made;
  const pointed = speed.pointed === null ? null : Math.min(speed.pointed, buckets.length - 1);
  const summary = buckets.filter(answered).length === 1 ? `${format.seconds(average)} so far` : `${format.seconds(average)} on average. The slowest ${period.part}: ${format.seconds(peak)}, ${spanOf(slowest).replace(/^(Today|Yesterday)/, (word) => word.toLowerCase())}`;
  const point = (index) => { if (speed.pointed !== index) { speed.pointed = index; changed(); } };
  const away = () => { speed.pointed = null; changed(); };
  const at = (index) => `${((index + 0.5) / buckets.length) * 100}%`;
  const level = (value) => `${(1 - value / top) * 100}%`;
  const marked = pointed !== null && answered(buckets[pointed]);
  return [
    h('p', { class: 'speed-said' }, pointed === null ? summary : said(pointed)),
    h('div', { class: 'speed-plot' },
      h('div', { class: 'speed-area' },
        [top, top / 2, 0].map((value) => h('span', { class: 'speed-level', style: { top: level(value) }, 'aria-hidden': 'true' }, h('span', {}, value ? format.seconds(value) : '0'))),
        h('svg', { viewBox: `0 0 ${buckets.length} 100`, preserveAspectRatio: 'none', 'aria-hidden': 'true' },
          h('path', { d: area, class: 'speed-fill' }), h('path', { d: path, class: 'speed-line' })),
        limitShown ? h('span', { class: 'speed-limit', style: { top: level(limit) } }, h('span', {}, `Slow after ${format.seconds(limit)}`)) : null,
        pointed === null ? null : h('span', { class: 'speed-cross', style: { left: at(pointed) } }),
        marked ? h('span', { class: 'speed-dot', style: { left: at(pointed), top: level(buckets[pointed].average_latency_ms) } }) : null,
        h('input', {
          type: 'range', min: 0, max: buckets.length - 1, step: 1, value: String(pointed ?? buckets.length - 1),
          'aria-label': `Answer time in the last ${period.label}`, 'aria-valuetext': pointed === null ? summary : said(pointed),
          onInput: (event) => point(Number(event.target.value)),
          onMousemove: (event) => {
            const box = event.currentTarget.getBoundingClientRect();
            point(Math.max(0, Math.min(buckets.length - 1, Math.floor(((event.clientX - box.left) / box.width) * buckets.length))));
          },
          onMouseleave: away,
          onBlur: away,
        })),
      h('div', { class: 'speed-moments', 'aria-hidden': 'true' },
        moments(from, period).map(({ part, text }) => h('span', { style: { left: `${part * 100}%` } }, text)), h('span', { class: 'is-now' }, 'Now'))),
  ];
}

export function speedView(limit) {
  const { data, period, failed } = speed;
  const shown = data?.buckets.some(answered);
  return h('section', { class: 'speed', 'aria-labelledby': 'speed-title' },
    h('div', { class: 'section-head' }, h('h2', { id: 'speed-title' }, 'Answer time'),
      h('div', { class: 'chips', role: 'group', 'aria-label': 'Period' },
        PERIODS.map((item) => h('button', { type: 'button', class: 'chip', 'aria-pressed': String(item === period), onClick: () => choose(item) }, item.label)))),
    shown ? h('div', { class: data.period === period ? null : 'is-old' }, plot(data, limit))
      : h('p', { class: 'hint' }, failed ? 'The chart did not load. The page keeps trying.' : data ? 'No answers in this time.' : 'Loading the chart'));
}
