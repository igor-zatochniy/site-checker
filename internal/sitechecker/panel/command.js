import { h } from './dom.js';
import { icons, hidden, openDialog } from './parts.js';
import { check, LABELS, openAdd, pauseForAnHour, rows, setEnabled } from './sites.js';
import { effect, isFree, take } from './duty.js';
import { connected, openAlerts } from './alerts.js';
import { canBeWatched, hasCopies, openData, openWatch } from './data.js';
import { openNote } from './note.js';
import { hasSignals, openSignal } from './signal.js';
import { hasReports } from './monthly.js';
import { clients, hasClients, openClient } from './clients.js';

// Ctrl K: every page and every action, found by typing a few letters.

const SHOWN = 8;
const ORDER = ['down', 'failing', 'unknown', 'new', 'up', 'paused'];

// "лмшелф" is "kvitka" typed in the wrong keyboard layout.
const CYRILLIC = 'йцукенгшщзхїъфывіапролджєэячсмитьбюё';
const LATIN = "qwertyuiop[]]assdfghjkl;''zxcvbnm,.`";
const inLatin = (text) => text.replace(/[а-яёіїє]/g, (letter) => LATIN[CYRILLIC.indexOf(letter)] ?? letter);

function found(query, all) {
  const words = [query, inLatin(query)].map((text) => text.toLowerCase().split(/\s+/).filter(Boolean));
  const fits = (text) => words.some((list) => list.every((word) => text.toLowerCase().includes(word)));
  return { fits, sites: all.filter((row) => fits(row.name)) };
}

function siteActions(row, go) {
  const paused = row.status === 'paused';
  const site = !row.monitor.signal;
  return [
    { text: site ? 'Open the site page' : 'Open its page', run: () => go(`/sites/${row.id}`) },
    isFree(row) ? { text: `I am on it. ${effect()}`, run: () => take([row]) } : null,
    paused || !site ? null : { text: 'Check it now', run: () => check([row]) },
    site ? { text: 'Write a note for the client', run: () => openNote(row.monitor) } : null,
    site ? { text: 'Open the client report', run: () => go(`/report?sites=${row.id}`) } : null,
    paused ? null : { text: 'Pause for an hour', run: () => pauseForAnHour(row) },
    { text: paused ? 'Resume the checks' : 'Pause the checks', run: () => setEnabled([row], paused) },
  ].filter(Boolean);
}

function general(all, go) {
  const active = all.filter((row) => row.status !== 'paused' && !row.monitor.signal);
  const free = all.filter(isFree);
  return [
    free.length ? { text: `I am on it: ${free.length === 1 ? free[0].name : `${free.length} sites`}. ${effect()}`, run: () => take(free) } : null,
    active.length ? { text: `Check ${active.length === 1 ? 'the site' : `all ${active.length} sites`} now`, run: () => check(active) } : null,
    { text: 'Add sites', run: openAdd },
    hasSignals() ? { text: 'Watch a bot or a backup by its signals', run: () => openSignal() } : null,
    hasClients() ? { text: 'Open the clients', run: () => go('/clients') } : null,
    hasClients() ? { text: 'Add a client', run: () => openClient() } : null,
    { text: 'Open the incidents', run: () => go('/incidents') },
    { text: 'Open the client report', run: () => go('/report') },
    hasReports() ? { text: 'Open the monthly reports', run: () => go('/reports') } : null,
    { text: connected() ? 'Check the messages in Telegram' : 'Connect messages in Telegram', run: openAlerts },
    hasCopies() ? { text: 'Save or load a copy of the data', run: openData } : null,
    canBeWatched() ? { text: 'Watch this server from outside', run: openWatch } : null,
  ].filter(Boolean);
}

export function openCommands(go) {
  const search = { query: '', chosen: 0 };

  function groups() {
    const all = rows().sort((a, b) => ORDER.indexOf(a.status) - ORDER.indexOf(b.status) || a.name.localeCompare(b.name));
    const page = (row) => ({ text: row.name, row, run: () => go(`/sites/${row.id}`) });
    if (!search.query.trim()) return [{ name: 'Actions', items: general(all, go) }, { name: 'Sites', items: all.slice(0, SHOWN).map(page) }];
    const { fits, sites } = found(search.query, all);
    return [
      sites.length ? { name: sites[0].name, row: sites[0], items: siteActions(sites[0], go) } : null,
      { name: 'Other sites', items: sites.slice(1, SHOWN).map(page) },
      { name: 'Clients', items: clients().filter(({ name }) => fits(name)).slice(0, SHOWN).map((client) => ({ text: client.name, run: () => openClient(client) })) },
      { name: 'Actions', items: general(all, go).filter(({ text }) => fits(text)) },
    ].filter((group) => group?.items.length);
  }

  const run = (self, item) => {
    if (!item) return;
    self.close();
    item.run();
  };

  function onKey(event, self, items) {
    const step = { ArrowDown: 1, ArrowUp: -1 }[event.key];
    if (step && items.length) {
      event.preventDefault();
      search.chosen = (search.chosen + step + items.length) % items.length;
      self.update();
      document.getElementById(`command-${search.chosen}`)?.scrollIntoView({ block: 'nearest' });
    } else if (event.key === 'Enter') {
      event.preventDefault();
      run(self, items[search.chosen]);
    }
  }

  openDialog((self) => {
    const shown = groups();
    const items = shown.flatMap((group) => group.items);
    search.chosen = Math.min(search.chosen, Math.max(0, items.length - 1));
    let index = 0;
    return [
      h('h2', { id: 'command-title', class: 'visually-hidden' }, 'Search'),
      h('input', {
        id: 'command', type: 'text', class: 'command-input', placeholder: 'A site or an action', autocomplete: 'off', spellcheck: 'false', autofocus: true, value: search.query,
        role: 'combobox', 'aria-label': 'A site or an action', 'aria-expanded': 'true', 'aria-controls': 'command-list', 'aria-activedescendant': items.length ? `command-${search.chosen}` : null,
        onInput: (event) => { Object.assign(search, { query: event.target.value, chosen: 0 }); self.update(); },
        onKeydown: (event) => onKey(event, self, items),
      }),
      h('div', { id: 'command-list', class: 'command-list', role: 'listbox', 'aria-label': 'What you can do' },
        shown.map((group) => h('div', { role: 'group', 'aria-label': group.name, key: group.name },
          h('div', { class: 'command-group', 'aria-hidden': 'true' }, group.name, group.row ? ` · ${LABELS[group.row.status]}` : ''),
          group.items.map((item) => {
            const at = index++;
            return h('div', {
              id: `command-${at}`, role: 'option', class: 'command-item', 'aria-selected': String(at === search.chosen),
              onMousemove: () => { if (search.chosen !== at) { search.chosen = at; self.update(); } }, onClick: () => run(self, item),
            }, item.row ? h('span', { class: `status status-${item.row.status}` }, icons[item.row.status](), hidden(`${LABELS[item.row.status]}: `)) : null, h('span', {}, item.text));
          }))),
        ),
      items.length ? null : h('p', { class: 'command-none', role: 'status' }, 'Nothing fits. Try a part of the address.'),
      h('p', { class: 'command-keys', 'aria-hidden': 'true' }, h('span', {}, 'Up and Down to choose'), h('span', {}, 'Enter to run'), h('span', {}, 'Esc to close')),
    ];
  }, { label: 'command-title', name: 'command' });
}
