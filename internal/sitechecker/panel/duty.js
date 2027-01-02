import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed, refresh, inParallel, memory, onDesktop, personOf, takenBy, tookHere } from './store.js';
import { closeButton, icons, openDialog, say } from './parts.js';
import { connected } from './alerts.js';
import { failure } from './sites.js';

// Who takes care of an outage. The button says beforehand what it does and how
// many sites it takes. Afterwards the person and the time stay on the page.

const ME = 'person';
const me = () => (onDesktop() ? '' : memory.get(ME) || '');

const reminds = () => Boolean(state.settings?.alerts.cooldown_seconds);
export const effect = () => (reminds() ? 'Stops reminders until recovery' : 'Shows who takes care of it');
export const isFree = (row) => row.status === 'down' && connected() && !takenBy(row.open_incident);

// "I am on it", "I am on it: 3 sites", "I am on it: 2 of 3 sites"
const scope = (free, down) => (down === 1 ? '' : free === down ? `: ${down} sites` : `: ${free} of ${down} sites`);

export function dutyButton(down, reload) {
  const free = down.filter(isFree);
  return free.length ? h('button', { type: 'button', class: 'button dark has-effect', onClick: () => take(free, reload) },
    h('span', {}, `I am on it${scope(free.length, down.length)}`), h('small', {}, effect())) : null;
}

// One entry for every person, the first one first.
function people(taken) {
  const found = new Map();
  for (const { open_incident: incident } of taken) {
    const name = personOf(incident);
    const since = format.time(incident.acknowledged_at);
    const known = found.get(name);
    if (known) Object.assign(known, { count: known.count + 1, since: since < known.since ? since : known.since });
    else found.set(name, { name, since, count: 1 });
  }
  return [...found.values()].sort((a, b) => a.since - b.since);
}

const is = (name) => (name === 'You' ? 'are' : 'is');

// "Igor is on it since 11:20", "Igor is on 2 of 3 since 11:20"
function whoIsOnIt(taken, total) {
  if (total === 1) {
    const [{ name, since }] = people(taken);
    return `${name} ${is(name)} on it since ${format.since(since)}`;
  }
  return people(taken).map(({ name, since, count }) => `${name} ${is(name)} on ${count === total ? `all ${total}` : `${count} of ${total}`} since ${format.since(since)}`).join(', ');
}

// The line under the facts of an outage: who is on it, and what happens next.
export function duty(down, reload = refresh) {
  const taken = down.filter((row) => takenBy(row.open_incident));
  const left = down.length - taken.length;
  if (!taken.length) return connected() ? h('p', { class: 'duty' }, icons.person(), h('span', {}, h('strong', {}, `Nobody is on ${down.length === 1 ? 'it' : 'them'} yet.`))) : null;
  const nameless = !onDesktop() && taken.some((row) => !row.open_incident.acknowledged_by);
  const mine = me() && taken.some((row) => row.open_incident.acknowledged_by === me());
  return h('p', { class: 'duty' }, icons.person(), h('span', {},
    h('strong', {}, `${whoIsOnIt(taken, down.length)}.`),
    connected() ? `${reminds() ? ` Reminders ${!left ? '' : taken.length === 1 ? 'about it ' : 'about them '}are off.` : ''} One message comes on recovery.` : '',
    left ? ` Nobody is on the other ${left === 1 ? 'one' : left} yet.` : '',
    h('span', { class: 'duty-links' },
      nameless ? h('button', { type: 'button', class: 'link on-color', onClick: () => openName(taken, reload) }, 'Add your name')
        : mine ? h('button', { type: 'button', class: 'link on-color', onClick: () => openName(taken, reload) }, 'Change the name') : null,
      h('button', { type: 'button', class: 'link on-color', onClick: () => giveBack(taken, reload) }, reminds() ? 'Turn the reminders on again' : 'I am not on it any more'))));
}

export async function take(targets, reload = refresh) {
  const results = await inParallel(targets, (row) => api.acknowledge(row.open_incident.id, me()));
  const done = targets.filter((_, index) => !results[index].error);
  tookHere(results.filter(({ value }) => value && !value.acknowledged_by).map(({ value }) => value));
  await reload();
  if (!done.length) return say(failure(results[0].error, 'This was not saved. Try again.'));
  const many = done.length > 1;
  return say(`You are on ${many ? `${done.length} sites` : 'it'}. ${reminds() ? 'Reminders stop until recovery.' : `One message comes when ${many ? 'they are' : 'it is'} back.`}`, {
    label: 'Undo', run: () => giveBack(done, reload),
  });
}

async function giveBack(taken, reload) {
  const results = await inParallel(taken, (row) => api.unacknowledge(row.open_incident.id));
  await reload();
  const failed = results.find(({ error }) => error);
  say(failed ? failure(failed.error, 'This was not saved. Try again.') : reminds() ? 'The reminders go on.' : 'Nobody is on it now.');
}

// Everybody on a server signs in with the same key, so the panel asks for a
// name. It never stands between a person and the button.
function openName(taken, reload) {
  const form = { name: me(), error: '' };
  const save = async (controls) => {
    const before = me();
    const name = form.name.trim();
    form.error = name ? '' : 'Write your name.';
    if (!form.error) {
      const own = taken.filter(({ open_incident: incident }) => !incident.acknowledged_by || incident.acknowledged_by === before);
      const results = await inParallel(own, async ({ open_incident: incident }) => {
        if (incident.acknowledged_by && incident.acknowledged_by !== name) await api.unacknowledge(incident.id);
        return api.acknowledge(incident.id, name);
      });
      const failed = results.find(({ error }) => error);
      if (!failed) {
        memory.set(ME, name);
        controls.close();
        await reload();
        changed();
        return;
      }
      form.error = failure(failed.error, 'The name was not saved. Try again.');
    }
    controls.update();
    document.getElementById('person')?.focus();
  };
  openDialog((controls) => h('form', { class: 'note-form', novalidate: true, onSubmit: (event) => { event.preventDefault(); save(controls); } },
    h('div', { class: 'dialog-head' }, h('h2', { id: 'person-title' }, 'Who is on it?'), closeButton(controls)),
    h('div', { class: 'field' }, h('label', { for: 'person' }, 'Your name'),
      h('input', {
        id: 'person', maxlength: 60, autocomplete: 'given-name', autofocus: true, value: form.name, 'aria-invalid': form.error ? 'true' : null, 'aria-describedby': 'person-hint person-error',
        onInput: (event) => { form.name = event.target.value; form.error = ''; controls.update(); },
      }),
      h('span', { id: 'person-hint', class: 'hint' }, 'The others see it here and in Telegram. This browser remembers it for the next outage.'),
      h('span', { id: 'person-error', class: 'error', role: 'alert' }, form.error)),
    h('div', { class: 'dialog-actions' }, h('button', { type: 'submit', class: 'button big' }, 'Save the name'))), { label: 'person-title' });
}
