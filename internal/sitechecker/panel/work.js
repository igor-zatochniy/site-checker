import { h } from './dom.js';
import { api } from './api.js';
import { closeButton, copyAndSay, openDialog, say } from './parts.js';
import { LANGUAGE_NAMES } from './languages.js';

// What a person writes for a client: the work of a month, or of the first days.
// It opens the report, before the numbers.

const TROUBLE = {
  unreachable: 'Site Checker did not answer. Your text is still here, try again.',
  no_report: 'This report is not here any more. Reload the page.',
};

function mistake(error) {
  if (error.code !== 'invalid_work') return TROUBLE[error.code] || 'The text was not saved. Try again.';
  const [, letters] = /characters: (.+)$/.exec(error.message) || [];
  if (letters) return `The report cannot show ${letters}. Leave it out.`;
  return /^done can have/.test(error.message) ? 'The text is too long. Keep what matters most to the client.' : 'A score is a number from 0 to 100.';
}

// A dialog closes with one wrong click. The text stays until it is saved.
const drafts = new Map();

const typed = (value) => (value === null || value === undefined ? '' : String(value));
const scoreOf = (text) => (text.trim() === '' ? null : Number(text.trim()));
const isScore = (score) => score === null || (Number.isInteger(score) && score >= 0 && score <= 100);

export const reportAddress = (month, id) => `/api/v1/reports/${month}/${encodeURIComponent(id)}`;

// openWork takes { month, title, id, name, language } and calls saved with the
// new list of reports.
export async function openWork(report, saved) {
  if (document.querySelector('dialog[open]')) return;
  const key = `${report.month}/${report.id}`;
  let work;
  try {
    work = await api.work(report.month, report.id);
  } catch (error) {
    say(TROUBLE[error.code] || 'The text did not load. Try again.');
    return;
  }
  const first = report.month === 'first';
  const form = drafts.get(key) || {
    done: work.done, next: work.next, offer: work.offer || (first ? work.usual_offer : ''),
    // The month begins with the score that the last one ended with.
    before: typed(work.score_before ?? (work.score_after === null ? work.before.score_after : null)), after: typed(work.score_after),
  };
  Object.assign(form, { error: '', busy: false });

  async function save(controls) {
    if (form.busy) return;
    const before = scoreOf(form.before);
    const after = scoreOf(form.after);
    form.error = isScore(before) && isScore(after) ? '' : 'A score is a number from 0 to 100.';
    if (!form.error) {
      form.busy = true;
      controls.update();
      try {
        // The score from before says nothing without a new one.
        saved(await api.saveWork(report.month, report.id, { done: form.done, next: form.next, offer: form.offer, score_before: after === null ? null : before, score_after: after }));
        drafts.delete(key);
        controls.close();
        say('Saved. It opens the report.', { label: 'See the PDF', run: () => window.open(reportAddress(report.month, report.id), '_blank', 'noopener') });
        return;
      } catch (error) {
        form.error = mistake(error);
      }
      form.busy = false;
    }
    controls.update();
  }

  openDialog((controls) => {
    const change = (name) => (event) => { form[name] = event.target.value; form.error = ''; drafts.set(key, form); controls.update(); };
    const area = (name, label, rows, placeholder, hint) => h('div', { class: 'field' }, h('label', { for: `work-${name}` }, label),
      h('textarea', { id: `work-${name}`, rows, lang: report.language, value: form[name], placeholder, autofocus: name === 'done', 'aria-describedby': hint ? `work-${name}-hint` : null, onInput: change(name) }),
      hint ? h('span', { id: `work-${name}-hint`, class: 'hint' }, hint) : null);
    const score = (name, label) => h('div', { class: 'field' }, h('label', { for: `work-${name}` }, label),
      h('input', { id: `work-${name}`, type: 'text', inputmode: 'numeric', maxlength: '3', autocomplete: 'off', value: form[name], onInput: change(name) }));
    return h('form', { novalidate: true, onSubmit: (event) => { event.preventDefault(); save(controls); } },
      h('div', { class: 'dialog-head' }, h('h2', { id: 'work-title' }, report.name), closeButton(controls)),
      h('p', { class: 'hint' }, `${report.title}. This comes first in the report, and the numbers follow.${report.language ? ` The client reads ${LANGUAGE_NAMES[report.language]}.` : ''}`),
      work.before.next ? h('section', { class: 'promised' }, h('strong', {}, 'Last time you promised'), h('p', {}, work.before.next),
        h('button', { type: 'button', class: 'link', onClick: () => copyAndSay(work.before.next, 'Copied. Paste what is done by now.') }, 'Copy it')) : null,
      area('done', 'What was done', 7, '14 products are back in search\nCanonicals are fixed on 38 pages', 'Each line is one point. Say what the client gets from it.'),
      h('fieldset', { class: 'field' }, h('legend', {}, 'SEO score, 0 to 100'), h('div', { class: 'scores' }, score('before', 'Before'), score('after', 'Now')),
        h('span', { class: 'hint' }, 'The change becomes the headline. Without a score, the work does.')),
      area('next', 'What comes next', 4, 'Product markup for Google'),
      first ? area('offer', 'Your offer to go on', 4, 'Every month: 10 fixes, a watch around the clock, and a report like this one', 'What the client gets each month, and the price. It stands in a box of its own, and the next client gets the same text to begin with.') : null,
      h('span', { class: 'error', role: 'alert' }, form.error),
      h('div', { class: 'dialog-actions' }, h('button', { type: 'submit', class: 'button big' }, form.busy ? 'Saving' : 'Save')));
  }, { drawer: true, label: 'work-title' });
}
