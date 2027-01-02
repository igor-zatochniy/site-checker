import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { closeButton, icons, openDialog } from './parts.js';
import { state } from './store.js';

// How a site looks from other countries.

const countries = new Intl.DisplayNames(['en'], { type: 'region', fallback: 'code' });
const countryOf = (code) => (/^[A-Z]{2}$/.test(code) ? countries.of(code) : code);

const list = (words) => (words.length < 3 ? words.join(' and ') : `${words.slice(0, -1).join(', ')}, and ${words.at(-1)}`);

// "It is the same from Kyiv, Berlin, and Warsaw."
export function fromElsewhere(places) {
  const names = (ok) => (places || []).filter((place) => place.ok === ok).map((place) => place.city || countryOf(place.country));
  const [fine, broken] = [names(true), names(false)];
  if (!broken.length) return '';
  return fine.length ? `It works from ${list(fine)}, but not from ${list(broken)}.` : `It is the same from ${list(broken)}.`;
}

// What a person can look at first. The fact stands above it on its own. While
// nobody compared other places, the text offers to do it.
const COMPARED = new Set(['timeout', 'refused', 'dropped', 'domain']);
export function explain(monitor, incident, { kind }) {
  const known = fromElsewhere(incident?.elsewhere);
  const text = format.meaning(kind);
  if (known || !COMPARED.has(kind)) return [text, known ? ` ${known}` : ''];
  return [`${text.slice(0, -1)} and `, state.settings?.other_places ? h('button', { type: 'button', class: 'link on-color', onClick: () => openPlaces(monitor) }, 'compare another location') : 'compare another location', '.'];
}

const TROUBLES = {
  other_places_private: 'This address is private or has a question mark in it, so Site Checker does not tell it to anyone.',
  other_places_busy: 'There were too many questions in this hour. Try again later.',
  other_places_need_key: 'For an address with a path the service wants a free key. The README explains GLOBALPING_TOKEN.',
};

export function openPlaces(monitor) {
  const name = format.siteName(monitor.url);
  const answer = { places: null, trouble: '' };

  // A place that the protection of the site turned away says nothing about it.
  const summary = () => {
    const told = answer.places.filter((place) => !place.refused);
    const fine = told.filter((place) => place.ok).length;
    if (!told.length) return `The protection of ${name} lets only people in, so other countries cannot check it. The checks from here decide alone.`;
    if (fine === told.length) return fine === answer.places.length ? `${name} opens from everywhere.` : `${name} opens. Its protection turned some places away.`;
    return fine ? `${name} opens from some places only.` : `${name} does not open from other countries either.`;
  };
  const shown = (place) => (place.ok ? { status: 'up', icon: icons.up(), text: 'Opens' } : place.refused ? { status: 'paused', icon: icons.paused(), text: 'Turned away' }
    : { status: 'down', icon: icons.down(), text: format.reason(place.error, place.status_code).short });

  const controls = openDialog((self) => {
    return [
      h('div', { class: 'dialog-head' }, h('h2', { id: 'places-title' }, 'From other countries'), closeButton(self)),
      h('p', { role: 'status' }, answer.trouble || (!answer.places ? `Computers in other countries open ${name} now. This takes up to 15 seconds.` : summary())),
      answer.places ? h('table', { class: 'plain places' }, h('tbody', {}, answer.places.map((place) => h('tr', { class: place.ok || place.refused ? null : 'is-bad' },
        h('th', { scope: 'row' }, place.city, h('span', { class: 'hint' }, countryOf(place.country))),
        h('td', {}, h('span', { class: `status status-${shown(place).status}` }, shown(place).icon, shown(place).text)),
        h('td', { class: 'right' }, place.latency_ms ? format.milliseconds(place.latency_ms) : ''))))) : null,
      h('div', { class: 'dialog-actions' },
        h('button', { type: 'button', class: 'button', disabled: !answer.places && !answer.trouble, onClick: ask }, 'Ask again')),
    ];
  }, { label: 'places-title' });

  async function ask() {
    Object.assign(answer, { places: null, trouble: '' });
    controls.update();
    try {
      answer.places = (await api.elsewhere(monitor.id)).places;
    } catch (error) {
      answer.trouble = TROUBLES[error.code] || 'Nobody answered in time. Try again in a minute.';
    }
    controls.update();
  }

  ask();
}
