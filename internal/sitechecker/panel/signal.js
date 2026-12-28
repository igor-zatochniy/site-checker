import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed, refresh, onDesktop } from './store.js';
import { closeButton, copy, openDialog, say } from './parts.js';

// A bot, a backup, or another program without an address on the internet. It
// calls Site Checker by itself, and people get a message when it stays silent.

const RHYTHMS = [
  [5 * 60, 'Every minute'], [15 * 60, 'Every 5 minutes'], [2 * 3600, 'Every hour'], [26 * 3600, 'Every day'], [8 * 86400, 'Every week'],
];
export const hasSignals = () => Boolean(state.settings?.signals);
export const waitOf = (monitor) => format.duration(monitor.signal.wait_seconds * 1000);
export const lastSignal = (monitor) => format.time(monitor.signal.last_at);
const addressOf = (monitor) => `${location.origin}/ping/${monitor.signal.code}`;

// The words for a silent or a broken program: "No signal since 12:03".
export function silence(monitor, incident) {
  const { short } = format.reason(monitor.last_error || incident.last_error, 0);
  return `${short} since ${format.since(format.time(incident.first_failure_at))}`;
}

const MISTAKES = {
  monitor_exists: 'There is something with this name already.',
  invalid_monitor: 'The name can have up to 60 characters.',
  unreachable: 'Site Checker does not answer. Try again.',
};

// openSignal adds a program, or changes the one that is there.
export function openSignal(monitor = null) {
  if (document.querySelector('dialog[open]')) return;
  const form = { name: monitor ? format.siteName(monitor.url) : '', wait: monitor?.signal.wait_seconds || RHYTHMS[0][0], error: '', busy: false, added: null };
  const rhythms = RHYTHMS.some(([wait]) => wait === form.wait) ? RHYTHMS : [...RHYTHMS, [form.wait, 'Another time']];

  async function save(controls) {
    if (form.busy) return;
    form.error = form.name.trim() ? '' : 'Write the name of the program.';
    if (!form.error) {
      form.busy = true;
      controls.update();
      try {
        const input = { name: form.name.trim(), wait_seconds: form.wait };
        const saved = await (monitor ? api.changeSignal(monitor.id, input) : api.createSignal(input));
        await refresh();
        if (monitor) {
          controls.close();
          say('Settings are saved.');
          return;
        }
        form.added = saved;
      } catch (error) {
        form.error = MISTAKES[error.code] || 'This was not saved. Try again.';
      }
      form.busy = false;
    }
    controls.update();
    if (form.error) document.getElementById('signal-name')?.focus();
  }

  const wish = (self) => [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'signal-title' }, monitor ? 'Signals of this program' : 'Watch a program by its signals'), closeButton(self)),
    monitor ? null : h('p', {}, 'A bot, a backup, or a nightly export has no page that Site Checker could open. So it calls Site Checker itself, and you get a message when the calls stop.'),
    h('form', { class: 'note-form', novalidate: true, onSubmit: (event) => { event.preventDefault(); save(self); } },
      h('div', { class: 'field' }, h('label', { for: 'signal-name' }, 'Name of the program'),
        h('input', { id: 'signal-name', value: form.name, maxlength: 60, autocomplete: 'off', autofocus: true, placeholder: 'Night backup', 'aria-invalid': form.error ? 'true' : null, 'aria-describedby': 'signal-error',
          onInput: (event) => { Object.assign(form, { name: event.target.value, error: '' }); self.update(); } }),
        h('span', { id: 'signal-error', class: 'error', role: 'alert' }, form.error)),
      h('fieldset', { class: 'field' }, h('legend', {}, 'How often does it call?'),
        h('div', { class: 'choices is-three' }, rhythms.map(([wait, label]) => h('label', { class: 'choice', key: String(wait) },
          h('input', { type: 'radio', name: 'rhythm', checked: form.wait === wait, onChange: () => { form.wait = wait; self.update(); } }), h('span', {}, label)))),
        h('span', { class: 'hint' }, `You get a message when nothing comes for ${format.duration(form.wait * 1000)}.`)),
      h('div', { class: 'dialog-actions' }, h('button', { type: 'submit', class: 'button big' }, form.busy ? 'Saving' : monitor ? 'Save' : 'Get the address'))),
  ];

  const address = (self) => {
    const here = state.overview?.items.find((item) => item.monitor.id === form.added.id)?.monitor;
    return [
      h('div', { class: 'dialog-head' }, h('h2', { id: 'signal-title', tabindex: '-1' }, `The address for ${form.name.trim()}`), closeButton(self)),
      howToCall(form.added, () => self.update()),
      here && lastSignal(here) ? h('p', { class: 'result', role: 'status' }, h('strong', {}, `The first signal came at ${format.clock(lastSignal(here))}`), 'Everything works.')
        : h('p', { class: 'result', role: 'status' }, h('strong', {}, 'Waiting for the first signal'), 'It appears here by itself. Until then nobody gets a message.'),
      h('div', { class: 'dialog-actions' }, h('button', { type: 'button', class: 'button big', onClick: self.close }, 'Done')),
    ];
  };

  let looking = null;
  openDialog((self) => {
    if (form.added && !looking) looking = setInterval(async () => { await refresh(); self.update(); }, 3000);
    return form.added ? address(self) : wish(self);
  }, { label: 'signal-title', onClose: () => { clearInterval(looking); changed(); } });
}

let copied = '';
// howToCall is all that somebody needs to connect a program.
export function howToCall(monitor, update = changed) {
  const address = addressOf(monitor);
  const code = (text) => h('div', { class: 'code' }, h('code', {}, text),
    h('button', { type: 'button', 'aria-label': `Copy: ${text}`, onClick: async () => { copied = await copy(text) ? text : ''; update(); } }, copied === text ? 'Copied' : 'Copy'));
  return h('div', { class: 'calls', key: 'calls' },
    h('p', {}, 'The program opens this address each time when all is well. Whoever knows the address can do that, so keep it secret.'),
    code(address),
    h('details', { class: 'other-ways' }, h('summary', {}, 'In a script'),
      h('p', { class: 'hint' }, 'After the job, only if it went well:'),
      code(`./backup.sh && curl -fsS -m 10 --retry 3 -o /dev/null "${address}"`),
      h('p', { class: 'hint' }, 'If something is wrong, the program can say what. You read these words in the message:'),
      code(`curl -fsS -m 10 --retry 3 -o /dev/null --data "The disk is full" "${address}/fail"`)),
    onDesktop() ? h('p', { class: 'hint' }, 'Only programs on this computer reach the address. For the others, run Site Checker on a server.') : null);
}
