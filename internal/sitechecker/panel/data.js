import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed, onDesktop, refresh } from './store.js';
import { closeButton, openDialog, say } from './parts.js';

// Copies of the data, and another service that watches this server.

export const hasCopies = () => Boolean(state.settings?.copies);
export const canBeWatched = () => Boolean(state.settings?.heartbeat);

const SHORTEST_PASSWORD = 8;
const EXTENSION = '.sitechecker';

const TROUBLE = {
  unreachable: 'Site Checker did not answer. Try again.',
  copy_busy: 'Another copy is being made at the moment. Try again in a minute.',
  not_a_copy: `This is not a copy of Site Checker. Its name ends with ${EXTENSION}.`,
  wrong_password: 'The password does not open this copy.',
  newer_copy: 'A newer version of Site Checker made this copy. Install that version here first.',
  damaged_copy: 'The file is damaged or not complete. Take another copy.',
  copy_too_large: 'The file is larger than any copy of Site Checker.',
};
const explain = (error, fallback) => TROUBLE[error.code] || fallback;

// The settings may have changed since the page was opened.
async function lookAgain(controls) {
  const settings = await api.settings().catch(() => null);
  if (!settings) return;
  state.settings = settings;
  changed();
  controls.update();
}

function passwordField(id, label, form, update, { hint, complete }) {
  return h('div', { class: 'field' }, h('label', { for: id }, label),
    h('div', { class: 'with-button' },
      h('input', { id, type: form.visible ? 'text' : 'password', autocomplete: complete, autocapitalize: 'off', spellcheck: 'false', value: form.password,
        'aria-invalid': form.passwordError ? 'true' : null, 'aria-describedby': `${id}-hint ${id}-error`,
        onInput: (event) => { Object.assign(form, { password: event.target.value, passwordError: '' }); update(); } }),
      h('button', { type: 'button', 'aria-pressed': String(form.visible), 'aria-label': 'Show the password', onClick: () => { form.visible = !form.visible; update(); } }, form.visible ? 'Hide' : 'Show')),
    h('span', { id: `${id}-hint`, class: 'hint' }, hint),
    h('span', { id: `${id}-error`, class: 'error', role: 'alert' }, form.passwordError));
}

function dailyCopies() {
  const daily = state.settings.copies.daily;
  if (!daily) return null;
  const last = format.time(daily.last_at);
  if (daily.error) return h('p', { class: 'result result-bad' }, h('strong', {}, 'Today’s copy was not saved'), `The server said: ${daily.error}. It keeps trying.`);
  return h('p', { class: 'result' }, h('strong', {}, last ? `The last daily copy: ${format.when(last)}` : 'The first daily copy comes in a few minutes'),
    last ? `${daily.count === 1 ? 'One copy is on this server. It opens' : `${daily.count} copies are on this server. They open`} with the password of the panel. Keep them on another computer as well.`
      : 'The server makes one every day. It opens with the password of the panel.');
}

export function openData() {
  if (document.querySelector('dialog[open]') || !hasCopies()) return;
  const save = { password: '', visible: false, passwordError: '', error: '', busy: false, saved: '' };
  const load = { file: null, password: '', visible: false, passwordError: '', fileError: '', error: '', busy: false, sure: false };
  const controls = openDialog((self) => {
    const update = () => self.update();
    const here = state.overview?.items.length || 0;
    return [
      h('div', { class: 'dialog-head' }, h('h2', { id: 'data-title' }, 'Your data'), closeButton(self)),
      h('p', {}, `The sites, their history, and Telegram are kept on ${onDesktop() ? 'this computer' : 'this server'}. A copy holds all of it in one file.`),
      dailyCopies(),
      h('form', { class: 'dialog-part', novalidate: true, onSubmit: (event) => { event.preventDefault(); download(save, update); } },
        h('h3', {}, 'Save a copy'),
        passwordField('save-password', 'Password for the copy', save, update, { complete: 'new-password', hint: 'The file opens only with this password. A lost password cannot be recovered.' }),
        h('div', {}, h('button', { type: 'submit', class: 'button' }, save.busy ? 'Making the copy' : 'Download the copy')),
        h('div', { role: 'status' }, save.error ? h('p', { class: 'result result-bad' }, save.error)
          : save.saved ? h('p', { class: 'result' }, h('strong', {}, 'The copy is in your downloads'), save.saved) : null)),
      h('form', { class: 'dialog-part', novalidate: true, onSubmit: (event) => { event.preventDefault(); put(self, load, here); } },
        h('h3', {}, 'Load a copy'),
        h('div', { class: 'field' }, h('label', { for: 'load-file' }, 'File'),
          h('input', { id: 'load-file', type: 'file', accept: EXTENSION, 'aria-invalid': load.fileError ? 'true' : null, 'aria-describedby': 'load-file-error',
            onChange: (event) => { Object.assign(load, { file: event.target.files[0] || null, fileError: '', error: '', sure: false }); update(); } }),
          h('span', { id: 'load-file-error', class: 'error', role: 'alert' }, load.fileError)),
        passwordField('load-password', 'Password of the copy', load, update, { complete: 'off', hint: 'For a daily copy of a server it is the password of its panel.' }),
        load.sure ? h('p', { class: 'result result-bad' }, h('strong', {}, `The copy replaces ${here === 1 ? 'the site' : `the ${here} sites`} here`), 'Their history goes too. The checks go on with the sites from the copy.') : null,
        h('div', { class: 'row' },
          h('button', { type: 'submit', class: load.sure ? 'button dark' : 'button quiet' }, load.busy ? 'Loading' : load.sure ? 'Replace them' : 'Load the copy'),
          load.sure ? h('button', { type: 'button', class: 'button ghost', onClick: () => { load.sure = false; update(); } }, 'Keep them') : null),
        h('div', { role: 'status' }, load.error ? h('p', { class: 'result result-bad' }, h('strong', {}, 'The sites are the same as before'), load.error) : null)),
    ];
  }, { label: 'data-title' });
  lookAgain(controls);
}

async function download(form, update) {
  if (form.busy) return;
  Object.assign(form, { error: '', saved: '' });
  if (form.password.trim().length < SHORTEST_PASSWORD) {
    form.passwordError = `Use at least ${SHORTEST_PASSWORD} characters.`;
    update();
    document.getElementById('save-password').focus();
    return;
  }
  form.busy = true;
  update();
  try {
    const { content, name } = await api.exportData(form.password);
    const address = URL.createObjectURL(content);
    const link = h('a', { href: address, download: name });
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(address), 60_000);
    form.saved = name;
  } catch (error) {
    form.error = explain(error, 'The copy was not made. Try again.');
  }
  form.busy = false;
  update();
}

async function put(controls, form, here) {
  if (form.busy) return;
  Object.assign(form, {
    error: '',
    fileError: form.file ? '' : `Choose the file. Its name ends with ${EXTENSION}.`,
    passwordError: form.password.trim() ? '' : 'Type the password of the copy.',
  });
  if (form.fileError || form.passwordError) {
    controls.update();
    document.getElementById(form.fileError ? 'load-file' : 'load-password').focus();
    return;
  }
  // The first press only tells what is going to be lost.
  if (here && !form.sure) {
    form.sure = true;
    controls.update();
    document.querySelector('.dialog-part .dark')?.scrollIntoView({ block: 'nearest' });
    return;
  }
  form.busy = true;
  controls.update();
  try {
    const about = await api.importData(form.file, form.password);
    state.settings = await api.settings().catch(() => state.settings);
    await refresh();
    controls.close();
    say(`${format.plural(about.sites, 'site')} from the copy of ${format.fullDay(format.time(about.created_at))} ${about.sites === 1 ? 'is' : 'are'} in place. If another Site Checker still uses the same Telegram bot, quit it there.`);
    return;
  } catch (error) {
    form.error = explain(error, 'The copy was not loaded. Try again.');
    if (error.code === 'wrong_password') form.passwordError = 'Check the password.';
  }
  Object.assign(form, { busy: false, sure: false });
  controls.update();
  document.querySelector('.dialog-part .result-bad')?.scrollIntoView({ block: 'nearest' });
}

const REFUSED = {
  unreachable: 'Site Checker did not answer. Try again.',
  invalid_heartbeat: 'This is not an address that the server can call. Copy the ping address again.',
};

export function openWatch() {
  if (document.querySelector('dialog[open]') || !canBeWatched()) return;
  const form = { address: '', error: '', busy: false };
  const controls = openDialog((self) => (state.settings.heartbeat.service ? watchedView(self) : unwatchedView(self, form)), { label: 'watch-title' });
  lookAgain(controls);
}

function watchedView(controls) {
  const { service, sent_at: sentAt, error } = state.settings.heartbeat;
  const last = format.time(sentAt);
  return [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'watch-title' }, 'This server is watched'), closeButton(controls)),
    h('p', {}, `Every minute ${service} gets a signal that the checks run. If the signals stop, it writes to you.`),
    error ? h('p', { class: 'result result-bad' }, h('strong', {}, 'The last signal did not go out'), format.sentence(`${error}.`))
      : h('p', { class: 'result' }, h('strong', {}, last ? `The last signal: ${format.when(last)}` : 'The first signal goes out in a moment')),
    h('div', { class: 'dialog-actions' },
      h('button', { type: 'button', class: 'button big quiet', onClick: async () => {
        try {
          state.settings = await api.disconnectHeartbeat();
        } catch {
          say('The signals still go out. Try again.');
          return;
        }
        controls.close();
        changed();
        say(`${service} gets no signals now. Pause its check there, or it reports an outage.`);
      } }, 'Stop the signals')),
  ];
}

function unwatchedView(controls, form) {
  const connect = async (event) => {
    event.preventDefault();
    if (form.busy) return;
    form.error = form.address.trim() ? '' : 'Paste the ping address first.';
    if (!form.error) {
      form.busy = true;
      controls.update();
      try {
        state.settings = await api.connectHeartbeat(form.address.trim());
        changed();
      } catch (error) {
        form.error = REFUSED[error.code] || `The first signal did not arrive: ${error.message}.`;
      }
      form.busy = false;
    }
    controls.update();
    if (form.error) document.getElementById('watch-address')?.focus();
  };
  return [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'watch-title' }, 'Know when this server stops'), closeButton(controls)),
    h('p', {}, 'A server that is down cannot write to you. Another service can: it waits for a signal every minute and raises the alarm when none comes.'),
    h('form', { novalidate: true, onSubmit: connect }, h('ol', { class: 'steps' },
      h('li', {}, 'Open ', h('a', { href: 'https://healthchecks.io', target: '_blank', rel: 'noopener' }, 'healthchecks.io'), ' and sign up. The free plan is enough.'),
      h('li', {}, 'Create a check with a period of 1 minute and a grace time of 5 minutes, and choose where it writes to you.'),
      h('li', {}, 'Copy its ping address and paste it here.',
        h('div', { class: 'field' }, h('label', { for: 'watch-address' }, 'Ping address'),
          h('input', { id: 'watch-address', value: form.address, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: 'https://hc-ping.com/…', 'aria-invalid': form.error ? 'true' : null, 'aria-describedby': 'watch-error',
            onInput: (event) => { Object.assign(form, { address: event.target.value, error: '' }); controls.update(); } }),
          h('span', { id: 'watch-error', class: 'error', role: 'alert' }, form.error)),
        h('div', { class: 'step-action' }, h('button', { type: 'submit', class: 'button' }, form.busy ? 'Sending the first signal' : 'Connect'))))),
  ];
}
