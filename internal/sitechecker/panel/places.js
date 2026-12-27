import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { closeButton, icons, openDialog } from './parts.js';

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

const TROUBLES = {
  other_places_private: 'This address is private or has a question mark in it, so Site Checker does not tell it to anyone.',
  other_places_busy: 'There were too many questions in this hour. Try again later.',
  other_places_need_key: 'For an address with a path the service wants a free key. The README explains GLOBALPING_TOKEN.',
};

export function openPlaces(monitor) {
  const name = format.siteName(monitor.url);
  const state = { places: null, trouble: '' };

  const controls = openDialog((self) => {
    const fine = state.places?.filter((place) => place.ok).length;
    return [
      h('div', { class: 'dialog-head' }, h('h2', { id: 'places-title' }, 'From other countries'), closeButton(self)),
      h('p', { role: 'status' }, state.trouble || (!state.places ? `Computers in other countries open ${name} now. This takes up to 15 seconds.`
        : fine === state.places.length ? `${name} opens from everywhere.` : fine ? `${name} opens from some places only.` : `${name} does not open from other countries either.`)),
      state.places ? h('table', { class: 'plain places' }, h('tbody', {}, state.places.map((place) => h('tr', { class: place.ok ? null : 'is-bad' },
        h('th', { scope: 'row' }, place.city, h('span', { class: 'hint' }, countryOf(place.country))),
        h('td', {}, h('span', { class: `status status-${place.ok ? 'up' : 'down'}` }, place.ok ? icons.up() : icons.down(),
          place.ok ? 'Opens' : format.reason(place.error, place.status_code).short)),
        h('td', { class: 'right' }, place.latency_ms ? format.milliseconds(place.latency_ms) : ''))))) : null,
      h('div', { class: 'dialog-actions' },
        h('button', { type: 'button', class: 'button', disabled: !state.places && !state.trouble, onClick: ask }, 'Ask again')),
    ];
  }, { label: 'places-title' });

  async function ask() {
    Object.assign(state, { places: null, trouble: '' });
    controls.update();
    try {
      state.places = (await api.elsewhere(monitor.id)).places;
    } catch (error) {
      state.trouble = TROUBLES[error.code] || 'Nobody answered in time. Try again in a minute.';
    }
    controls.update();
  }

  ask();
}
