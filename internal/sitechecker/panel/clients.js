import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { changed, memory, refresh, state } from './store.js';
import { closeButton, hidden, icons, openDialog, say, shell } from './parts.js';
import { answer, failure, LABELS, ORDER, rows } from './sites.js';
import { siteDay } from './day.js';
import { LANGUAGE_NAMES, LANGUAGES } from './languages.js';

// Clients: the sites that belong together, with one report about all of them.

export const hasClients = () => Boolean(state.settings?.reports);
export const clients = () => state.clients || [];
export const ownerOf = (siteId) => clients().find((client) => client.site_ids.includes(siteId));

const byState = (a, b) => ORDER[a.status] - ORDER[b.status] || a.name.localeCompare(b.name);

// The parts of a report that a client may do without.
const PARTS = [
  ['speed', 'How fast the sites answer', 'the speed'],
  ['days', 'The month day by day', 'the days'],
  ['outages', 'The list of outages', 'the list of outages'],
];

const INTERVALS = [60, 300, 900, 3600];
const intervalsOf = (ids) => [...new Set((state.overview?.items || []).filter(({ monitor }) => ids.includes(monitor.id)).map(({ monitor }) => monitor.interval_seconds))];
const languageOfSites = (ids) => {
  const codes = new Set((state.overview?.items || []).filter(({ monitor }) => ids.includes(monitor.id)).map(({ monitor }) => monitor.client_language || ''));
  return codes.size === 1 ? [...codes][0] : '';
};

// Adding and changing

const TROUBLE = {
  client_exists: 'You have a client with this name already.',
  client_not_found: 'This client is not here any more. Reload the page.',
};

function mistake(error) {
  if (error.code !== 'invalid_name') return TROUBLE[error.code] || failure(error, 'The client was not saved. Try again.');
  const [, letters] = /characters: (.+)$/.exec(error.message) || [];
  return letters ? `The report cannot show ${letters}. Leave it out.` : 'The name is too long. Use at most 60 characters.';
}

const inputOf = ({ name, language, site_ids, send, without }) => ({ name, language, site_ids, send, without });

export function openClient(client, preset = {}) {
  if (document.querySelector('dialog[open]')) return;
  const form = {
    name: '', site_ids: [], send: true, without: [], interval: 0, query: '', error: '', busy: false,
    // A new client speaks the language of the sites until somebody chooses.
    language: client ? client.language : null,
    ...preset, ...(client ? inputOf(client) : {}),
  };
  form.site_ids = [...form.site_ids];
  form.without = [...form.without];
  const language = () => form.language ?? languageOfSites(form.site_ids);

  async function save(controls) {
    if (form.busy) return;
    form.error = form.name.trim() ? '' : 'Write the name of the client.';
    if (!form.error) {
      form.busy = true;
      controls.update();
      const input = { ...inputOf(form), name: form.name, language: language(), interval_seconds: form.interval };
      try {
        const saved = await (client ? api.changeClient(client.id, input) : api.createClient(input));
        await refresh();
        controls.close();
        say(client ? `${saved.name} is saved.` : `${saved.name} is added.`);
        return;
      } catch (error) {
        form.error = mistake(error);
      }
      form.busy = false;
    }
    controls.update();
    document.getElementById('client-name')?.focus();
  }

  openDialog((controls) => {
    const update = () => controls.update();
    return h('form', { novalidate: true, onSubmit: (event) => { event.preventDefault(); save(controls); } },
      h('div', { class: 'dialog-head' }, h('h2', { id: 'client-title' }, client ? client.name : 'Add a client'), closeButton(controls)),
      h('div', { class: 'field' }, h('label', { for: 'client-name' }, 'Name'),
        h('input', { id: 'client-name', value: form.name, autofocus: !client, autocomplete: 'off', placeholder: 'Demo Shop', 'aria-invalid': form.error ? 'true' : null, 'aria-describedby': 'client-name-error',
          onInput: (event) => { Object.assign(form, { name: event.target.value, error: '' }); update(); } }),
        h('span', { id: 'client-name-error', class: 'error', role: 'alert' }, form.error)),
      sitesField(form, client, update),
      h('fieldset', { class: 'field' }, h('legend', {}, 'Language of the client'),
        h('div', { class: 'choices is-three' }, [['', 'Usual'], ...LANGUAGES.map(({ code, name }) => [code, name])].map(([code, name]) => h('label', { class: 'choice', key: code || 'usual' },
          h('input', { type: 'radio', name: 'client-language', checked: language() === code, onChange: () => { form.language = code; update(); } }), h('span', { lang: code || null }, name)))),
        h('span', { class: 'hint' }, ['For the monthly report and the notes about outages.', form.language === '' || (form.language === null && !language()) ? ' “Usual” is the language that you chose for all monthly reports.' : ''])),
      rhythmField(form, update),
      reportField(form, update),
      h('div', { class: 'dialog-actions' },
        h('button', { type: 'submit', class: 'button big' }, form.busy ? 'Saving' : client ? 'Save' : 'Add the client'),
        client ? h('button', { type: 'button', class: 'button big ghost danger', onClick: () => { controls.close(); remove(client); } }, 'Delete the client') : null));
  }, { drawer: true, label: 'client-title' });
}

function sitesField(form, client, update) {
  const query = form.query.trim().toLowerCase();
  const all = (state.overview?.items || []).filter(({ monitor }) => !monitor.signal).map(({ monitor }) => ({ id: monitor.id, name: format.siteName(monitor.url) })).sort((a, b) => a.name.localeCompare(b.name));
  const toggle = (id) => {
    form.site_ids = form.site_ids.includes(id) ? form.site_ids.filter((other) => other !== id) : [...form.site_ids, id];
    update();
  };
  return h('fieldset', { class: 'field' }, h('legend', {}, form.site_ids.length ? `Sites, ${format.number(form.site_ids.length)} chosen` : 'Sites'),
    all.length > 7 ? h('input', { type: 'search', placeholder: 'Find a site', 'aria-label': 'Find a site', value: form.query, onInput: (event) => { form.query = event.target.value; update(); } }) : null,
    all.length ? h('div', { class: 'site-choices' }, all.filter(({ name }) => name.toLowerCase().includes(query)).map(({ id, name }) => {
      const owner = ownerOf(id);
      return h('label', { class: 'check', key: id }, h('input', { type: 'checkbox', checked: form.site_ids.includes(id), onChange: () => toggle(id) }),
        h('span', {}, name, owner && owner.id !== client?.id ? h('span', { class: 'hint' }, ` now with ${owner.name}`) : null));
    })) : h('span', { class: 'hint' }, 'There are no sites yet.'));
}

function rhythmField(form, update) {
  const present = intervalsOf(form.site_ids);
  const chosen = form.interval || (present.length === 1 ? present[0] : 0);
  const choices = [...new Set([...INTERVALS, ...(present.length === 1 ? present : [])])].sort((a, b) => a - b);
  return h('fieldset', { class: 'field' }, h('legend', {}, 'Check every'),
    h('div', { class: 'choices' }, choices.map((seconds) => h('label', { class: 'choice', key: String(seconds) },
      h('input', { type: 'radio', name: 'client-interval', disabled: !form.site_ids.length, checked: chosen === seconds, onChange: () => { form.interval = seconds; update(); } }), h('span', {}, format.every(seconds))))),
    form.site_ids.length ? present.length > 1 && !form.interval ? h('span', { class: 'hint' }, 'Now the sites have different times. Choose one, and it counts for all of them.') : null
      : h('span', { class: 'hint' }, 'Choose the sites first.'));
}

function reportField(form, update) {
  const toggle = (part, shown) => { form.without = shown ? form.without.filter((other) => other !== part) : [...form.without, part]; update(); };
  return h('fieldset', { class: 'field' }, h('legend', {}, 'Monthly report'),
    h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: form.send, onChange: (event) => { form.send = event.target.checked; update(); } }), h('span', {}, 'Send it to Telegram on the 1st')),
    state.settings.reports.send ? null : h('span', { class: 'hint' }, 'Sending is off for all reports now. You turn it on under ', h('a', { href: '/reports', target: '_blank' }, 'Monthly reports'), '.'),
    h('span', { class: 'label' }, 'Uptime is always in it. What else?'),
    PARTS.map(([part, label]) => h('label', { class: 'check', key: part }, h('input', { type: 'checkbox', checked: !form.without.includes(part), onChange: (event) => toggle(part, event.target.checked) }), h('span', {}, label))));
}

async function remove(client) {
  try {
    await api.removeClient(client.id);
  } catch (error) {
    say(TROUBLE[error.code] || failure(error, 'The client was not deleted. Try again.'));
    return;
  }
  await refresh();
  say(`${client.name} is deleted. ${client.site_ids.length ? 'The sites stay.' : ''}`.trim(), {
    label: 'Undo',
    run: async () => {
      try {
        await api.createClient(inputOf(client));
        await refresh();
        say(`${client.name} is back.`);
      } catch (error) {
        say(mistake(error));
      }
    },
  });
}

// The page

export function summary(sites) {
  const count = (status) => sites.filter((row) => row.status === status).length;
  const [down, failing, unknown, fresh, paused] = ['down', 'failing', 'unknown', 'new', 'paused'].map(count);
  const of = (number) => (sites.length === 1 ? '' : `${number} of ${sites.length} `);
  const capital = (text) => (sites.length === 1 ? format.sentence(text).replace(/\.$/, '') : text);
  if (!sites.length) return null;
  const [status, text] = down ? ['down', `${of(down)}down`]
    : failing ? ['failing', `${of(failing)}failing`]
      : unknown ? ['unknown', `${of(unknown)}unknown`]
      : paused === sites.length ? ['paused', sites.length === 1 ? 'paused' : `All ${paused} paused`]
        : fresh ? ['new', `${of(fresh)}checking`]
          : ['up', sites.length === 1 ? 'up' : paused ? `${sites.length - paused} up, ${paused} paused` : `All ${sites.length} up`];
  return h('span', { class: `status status-${status}` }, icons[status](), capital(text));
}

const listed = (words) => (words.length > 1 ? `${words.slice(0, -1).join(', ')} and ${words.at(-1)}` : words[0]);

// What makes this client different, in a sentence or two.
function terms(client, sites) {
  const { reports } = state.settings;
  const rhythms = [...new Set(sites.map((row) => row.monitor.interval_seconds))];
  const without = PARTS.filter(([part]) => client.without.includes(part)).map(([, , words]) => words);
  return [
    client.language ? `Reads ${LANGUAGE_NAMES[client.language]}.` : '',
    rhythms.length === 1 ? `Checked every ${format.every(rhythms[0])}.` : rhythms.length ? 'Checked at different times.' : '',
    reports.send ? client.send ? 'The report comes on the 1st.' : 'No report on the 1st.' : '',
    without.length ? `The report leaves out ${listed(without)}.` : '',
  ].filter(Boolean).join(' ');
}

const siteLine = (row, action) => h('li', { key: row.id, class: `row-${row.status}` },
  h('span', { class: `status status-${row.status}`, title: LABELS[row.status] }, icons[row.status](), hidden(LABELS[row.status])),
  h('a', { class: 'client-site', href: `/sites/${row.id}` }, row.name),
  h('div', { class: 'client-day' }, siteDay(row.id, row.name)),
  h('span', { class: 'client-answer' }, answer(row)),
  action || h('span', { class: 'client-uptime' }, hidden('Uptime '), format.percent(row.stats)));

function clientPart(client, all) {
  const sites = all.filter((row) => client.site_ids.includes(row.id)).sort(byState);
  return h('section', { class: 'client', key: client.id, 'aria-label': client.name },
    h('div', { class: 'client-head' }, h('h2', {}, client.name), summary(sites),
      h('div', { class: 'client-actions' },
        sites.some((row) => row.stats.checks_total) ? h('a', { class: 'text-button', href: `/api/v1/reports/current/${encodeURIComponent(client.id)}`, target: '_blank', rel: 'noopener', 'aria-label': `Open this month's report of ${client.name}` }, 'Report so far') : null,
        sites.length ? h('a', { class: 'text-button', href: '/reports', 'aria-label': `Write what was done for ${client.name}` }, 'What was done') : null,
        h('button', { type: 'button', class: 'text-button', 'aria-label': `Edit ${client.name}`, onClick: () => openClient(client) }, 'Edit'))),
    sites.length ? h('ul', { class: 'client-sites' }, sites.map((row) => siteLine(row))) : h('p', { class: 'hint' }, 'No sites yet. Edit the client and choose them.'),
    h('p', { class: 'hint' }, terms(client, sites)));
}

export function clientsView() {
  if (!state.overview || (hasClients() && !state.clients)) return shell('Clients', h('p', { class: 'loading' }, state.unreachable ? '' : 'Loading your clients'));
  if (state.settings && !hasClients()) return shell('Clients', h('p', { class: 'loading' }, 'Clients work with STORAGE_TYPE=file.'));
  const all = rows();
  const free = all.filter((row) => !ownerOf(row.id)).sort(byState);
  const list = clients();
  if (!list.length) {
    return shell('Clients', h('div', { class: 'nothing' }, h('h1', { tabindex: '-1' }, 'Clients'),
      h('p', { class: 'lead' }, 'Put the sites of a client together. They get one report about all of them, in their own language, and you see at once whose site is down.'),
      h('button', { type: 'button', class: 'button', onClick: () => openClient() }, 'Add the first client')));
  }
  return shell('Clients', [
    h('div', { class: 'page-head' }, h('h1', { tabindex: '-1' }, 'Clients')),
    list.map((client) => clientPart(client, all)),
    free.length ? h('section', { class: 'client', key: 'free', 'aria-label': 'Without a client' },
      h('div', { class: 'client-head' }, h('h2', {}, 'Without a client')),
      h('ul', { class: 'client-sites' }, free.map((row) => siteLine(row,
        h('button', { type: 'button', class: 'text-button', 'aria-label': `Make a client from ${row.name}`, onClick: () => openClient(null, { name: row.name.replace(/^www\./, ''), site_ids: [row.id] }) }, 'Make a client')))),
      h('p', { class: 'hint' }, 'Each of them has a report of its own.')) : null,
  ]);
}

// The list of sites can stand by client. The choice stays in this browser.
export const groupsSites = () => clients().length > 0 && memory.get('by-client') !== '0';
export function groupSites(on) {
  memory.set('by-client', on ? '1' : '0');
  changed();
}
