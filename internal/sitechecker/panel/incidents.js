import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed, findSite, threshold } from './store.js';
import { icons, shell } from './parts.js';

const PAGE = 50;
const list = { status: '', items: null, total: 0, failed: false, limit: PAGE };

export async function load() {
  const { status, limit } = list;
  try {
    const pages = await Promise.all(Array.from({ length: Math.ceil(limit / PAGE) }, (_, index) => api.incidents(status, PAGE, index * PAGE)));
    if (status !== list.status) return;
    Object.assign(list, { items: pages.flatMap((page) => page.items), total: pages[0].total, failed: false });
  } catch {
    list.failed = true;
  }
  changed();
}

const show = (status) => {
  Object.assign(list, { status, items: null, limit: PAGE });
  changed();
  load();
};

function row(incident) {
  const site = findSite(incident.monitor_id);
  const name = site ? format.siteName(site.monitor.url) : 'Deleted site';
  const [start, end] = [format.time(incident.first_failure_at), format.time(incident.resolved_at)];
  const glitch = end && incident.failure_count < threshold();
  return h('tr', { role: 'row', key: incident.id, class: end ? null : 'is-bad' },
    h('th', { scope: 'row', role: 'rowheader', class: 'i-site' }, h('a', { href: `/sites/${incident.monitor_id}` }, name)),
    h('td', { role: 'cell', class: 'i-start' }, format.moment(start)),
    h('td', { role: 'cell', class: 'i-span' }, end ? format.sentence(format.duration(end - start)) : h('span', { class: 'status status-down' }, icons.down(), `Not over, ${format.duration(Date.now() - start)}`)),
    h('td', { role: 'cell', class: 'i-reason' }, format.reason(incident.last_error, 0, site?.monitor.timeout_seconds).short, glitch ? h('span', { class: 'small' }, ' Short glitch') : null),
    h('td', { role: 'cell', class: 'i-count right' }, format.number(incident.failure_count), h('span', { class: 'small-label' }, incident.failure_count === 1 ? ' failure' : ' failures')),
    h('td', { role: 'cell', class: 'i-alerts right' }, format.number(incident.alert_count), h('span', { class: 'small-label' }, incident.alert_count === 1 ? ' alert' : ' alerts')));
}

function rule() {
  const alerts = state.settings?.alerts;
  if (!alerts) return '';
  if (!alerts.enabled) return `A site counts as down after ${alerts.failure_threshold} failures in a row. Messages are not connected yet.`;
  return `A message goes out after ${alerts.failure_threshold} failures in a row, then at most once in ${format.duration(alerts.cooldown_seconds * 1000)}.`;
}

export function incidentsView() {
  if (!list.items && !list.failed && !list.asked) {
    list.asked = true;
    load();
  }
  const chip = (status, label) => h('button', { type: 'button', class: 'chip', 'aria-pressed': String(list.status === status), onClick: () => show(status) }, label);
  const column = (label, right) => h('th', { scope: 'col', role: 'columnheader', class: right ? 'right' : null }, label);
  const empty = { '': 'Nothing yet. When a site stops answering, the time, the reason and how long it lasted appear here.', open: 'Nothing is down right now.', resolved: 'No finished incidents yet.' };
  return shell('Incidents', [
    h('div', { class: 'section-head page-head' }, h('h1', { tabindex: '-1' }, 'Incidents'),
      h('div', { class: 'chips', role: 'group', 'aria-label': 'Show' }, chip('', 'All'), chip('open', 'Open'), chip('resolved', 'Finished'))),
    !list.items ? h('p', { class: 'loading' }, list.failed ? 'The incidents did not load. The page keeps trying.' : 'Loading the incidents')
      : !list.items.length ? h('p', { class: 'lead' }, empty[list.status])
        : h('table', { class: 'plain incident-table', role: 'table' },
          h('thead', { role: 'rowgroup' }, h('tr', { role: 'row' }, column('Site'), column('Started'), column('Lasted'), column('Reason'), column('Failures', true), column('Alerts', true))),
          h('tbody', { role: 'rowgroup' }, list.items.map(row))),
    list.items && list.items.length < list.total ? h('button', { type: 'button', class: 'text-button', onClick: () => { list.limit += PAGE; load(); } }, 'Show older incidents') : null,
    list.items ? h('p', { class: 'updated' }, rule()) : null,
  ]);
}
