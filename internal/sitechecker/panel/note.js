import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { findSite, refresh, statusOf } from './store.js';
import { closeButton, copy, openDialog, say } from './parts.js';
import { LANGUAGE_NAMES, languageChoice, likelyLanguage } from './languages.js';

// A note for the client, ready to paste into a chat or an email. A person sees
// it before copying, in the language of the client, and may change the words.
export async function openNote(monitor) {
  const name = format.siteName(monitor.url);
  const note = { language: likelyLanguage(monitor.client_language).code, text: '', failed: false };
  const site = findSite(monitor.id);
  const down = Boolean(site) && statusOf(site) === 'down';
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;

  const controls = openDialog((self) => [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'note-title' }, 'Note for the client'), closeButton(self)),
    h('form', { class: 'note-form', onSubmit: (event) => { event.preventDefault(); take(self); } },
      languageChoice(note.language, choose),
      h('div', { class: 'field' }, h('label', { for: 'note-text' }, `About ${name}`),
        h('textarea', { id: 'note-text', rows: 5, lang: note.language, value: note.text, onInput: (event) => { note.text = event.target.value; } }),
        down ? h('span', { class: 'hint' }, 'It names no cause, because no check can tell one. Add the cause as soon as the host or your team confirms it.') : null,
        h('span', { class: 'error', role: 'alert' }, note.failed ? 'The note was not written. Choose the language again.' : '')),
      h('div', { class: 'dialog-actions' }, h('button', { type: 'submit', class: 'button big', autofocus: true }, 'Copy the note'))),
  ], { label: 'note-title' });

  async function write() {
    const { language } = note;
    try {
      const { text } = await api.note(monitor.id, language, zone);
      if (note.language !== language) return;
      Object.assign(note, { text, failed: false });
    } catch {
      note.failed = true;
    }
    controls.update();
  }

  // The next note and report about this site come in this language.
  function choose(code) {
    note.language = code;
    write();
    api.change(monitor.id, { client_language: code }).then(refresh, () => {});
  }

  async function take(self) {
    if (!note.text) return;
    if (await copy(note.text)) {
      self.close();
      say(`The note in ${LANGUAGE_NAMES[note.language]} is copied. Paste it into a chat or an email.`);
    } else document.getElementById('note-text').select();
  }

  await write();
}
