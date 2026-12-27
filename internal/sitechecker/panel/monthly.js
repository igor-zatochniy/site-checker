import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { changed, state } from './store.js';
import { icons, say, shell } from './parts.js';
import { openAlerts, remedy } from './alerts.js';
import { LANGUAGE_NAMES, LANGUAGES } from './languages.js';

// Reports that send themselves: one PDF for each site on the first of a month.

const LARGEST_LOGO = 5 * 1024 * 1024;

const monthly = {
  data: null, failed: false, version: 0,
  // What a person typed as a name and did not save yet.
  name: null, nameError: '', logoError: '', logoBusy: false,
  sending: new Set(), // "month/site"
};

export const hasReports = () => Boolean(state.settings?.reports);

export async function load() {
  const version = ++monthly.version;
  try {
    const data = await api.reports();
    if (version !== monthly.version) return;
    take(data);
  } catch {
    if (version !== monthly.version) return;
    monthly.failed = true;
  }
  changed();
}

// The report that a person makes by hand shows the same name and logo.
function take(data) {
  Object.assign(monthly, { data, failed: false });
  if (state.settings?.reports) state.settings.reports = { send: data.send, name: data.name, logo: data.logo };
}

const TROUBLE = {
  unreachable: 'Site Checker did not answer. Try again.',
  invalid_logo: 'This is not a PNG or JPEG picture.',
  invisible_logo: 'The logo is white, and so is the page. Choose the dark version of it.',
  logo_too_large: 'The picture is too large. Use one of at most 5 MB.',
  telegram_not_connected: 'Connect Telegram first.',
  no_report: 'This report is not here any more. Reload the page.',
};
const explain = (error, fallback) => TROUBLE[error.code] || fallback;

const nameMistake = (error) => {
  if (error.code !== 'invalid_name') return '';
  const [, letters] = /characters: (.+)$/.exec(error.message) || [];
  return letters ? `The report cannot show ${letters}. Leave it out.` : 'The name is too long. Use at most 60 characters.';
};

async function choose(change) {
  const { send, language, name, signed } = { ...monthly.data, ...change };
  monthly.version++;
  // The switch moves at once and moves back if the server refuses.
  const before = monthly.data;
  monthly.data = { ...before, ...change };
  monthly.nameError = '';
  changed();
  try {
    take(await api.changeReports({ send, language, name, signed }));
    if ('name' in change) monthly.name = null;
    say('Saved.');
  } catch (error) {
    monthly.data = before;
    monthly.nameError = nameMistake(error);
    if (!monthly.nameError) say(explain(error, 'The choice was not saved. Try again.'));
  }
  changed();
}

async function changeLogo(file) {
  if (monthly.logoBusy) return;
  Object.assign(monthly, { logoError: file?.size > LARGEST_LOGO ? TROUBLE.logo_too_large : '', logoBusy: true });
  changed();
  if (!monthly.logoError) {
    try {
      monthly.version++;
      take(await (file ? api.putReportLogo(file) : api.removeReportLogo()));
    } catch (error) {
      monthly.logoError = explain(error, 'The logo was not saved. Try again.');
    }
  }
  monthly.logoBusy = false;
  changed();
}

async function sendNow(month, site) {
  const key = `${month}/${site.id}`;
  if (monthly.sending.has(key)) return;
  monthly.sending.add(key);
  changed();
  try {
    const data = await api.sendReport(month, site.id);
    monthly.version++;
    take(data);
    say(`The report of ${format.siteName(site.url)} is in Telegram.`);
  } catch (error) {
    say(error.code === 'report_not_sent' ? `The report did not arrive. ${remedy(error.message)}` : explain(error, 'The report was not sent. Try again.'));
  }
  monthly.sending.delete(key);
  changed();
}

async function speak(site, code) {
  try {
    await api.change(site.id, { client_language: code });
    say(`The reports of ${format.siteName(site.url)} are in ${LANGUAGE_NAMES[code]} now.`);
  } catch {
    say('The language was not saved. Try again.');
  }
  await load();
}

// Settings

const nextTime = (data) => `${format.day(new Date(data.next_at))} at ${format.clock(new Date(data.next_at))}`;

function sending(data) {
  return h('div', { class: 'field' },
    h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: data.send, onChange: (event) => choose({ send: event.target.checked }) }),
      h('strong', {}, 'Send them to Telegram on the 1st')),
    h('span', { class: 'hint' }, data.send ? `The next ones come on ${nextTime(data)}. Forward each file to its client.` : 'Until then they only wait here. Nothing goes out by itself.'),
    data.send && !data.telegram ? h('p', { class: 'result result-bad' }, h('strong', {}, 'Telegram is not connected'), h('button', { type: 'button', class: 'link on-color', onClick: openAlerts }, 'Connect it')) : null,
    data.send && data.telegram && data.error ? h('p', { class: 'result result-bad' }, h('strong', {}, 'The reports did not arrive'), `${remedy(data.error)} The server tries again every 15 minutes.`) : null);
}

function logoField(data) {
  return h('div', { class: 'field' }, h('label', { for: 'logo' }, 'Your logo'),
    data.logo ? h('div', { class: 'logo-box' }, h('img', { src: data.logo, alt: 'Your logo' })) : null,
    h('input', { id: 'logo', type: 'file', accept: 'image/png,image/jpeg', 'aria-invalid': monthly.logoError ? 'true' : null, 'aria-describedby': 'logo-hint logo-error',
      onChange: (event) => { const [file] = event.target.files; if (file) changeLogo(file); event.target.value = ''; } }),
    h('span', { id: 'logo-hint', class: 'hint' }, monthly.logoBusy ? 'Saving the logo' : 'PNG or JPEG for a white page.'),
    h('span', { id: 'logo-error', class: 'error', role: 'alert' }, monthly.logoError),
    data.logo ? h('div', {}, h('button', { type: 'button', class: 'link', onClick: () => changeLogo(null) }, 'Remove the logo')) : null);
}

function nameField(data) {
  const value = monthly.name ?? data.name;
  const save = () => { if (value.trim() !== data.name) choose({ name: value }); };
  return h('form', { class: 'field', novalidate: true, onSubmit: (event) => { event.preventDefault(); save(); } }, h('label', { for: 'report-name' }, 'Your name or agency'),
    h('input', { id: 'report-name', value, placeholder: 'Bright Agency', autocomplete: 'organization', 'aria-invalid': monthly.nameError ? 'true' : null, 'aria-describedby': 'report-name-error',
      onInput: (event) => { Object.assign(monthly, { name: event.target.value, nameError: '' }); changed(); }, onChange: save }),
    h('span', { id: 'report-name-error', class: 'error', role: 'alert' }, monthly.nameError));
}

function languageField(data) {
  return h('fieldset', { class: 'field' }, h('legend', {}, 'Usual language'),
    h('div', { class: 'choices is-languages' }, LANGUAGES.map(({ code, name }) => h('label', { class: 'choice', key: code },
      h('input', { type: 'radio', name: 'usual-language', checked: data.language === code, onChange: () => choose({ language: code }) }), h('span', { lang: code }, name)))),
    h('span', { class: 'hint' }, 'In the list you choose another one for a site.'));
}

const settings = (data) => h('aside', { class: 'panel report-controls is-long', 'aria-label': 'Settings of the reports' },
  h('h1', { tabindex: '-1' }, 'Monthly reports'),
  sending(data), logoField(data), nameField(data), languageField(data),
  h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: data.signed, onChange: (event) => choose({ signed: event.target.checked }) }), h('span', {}, 'Mention Site Checker at the bottom')));

// The archive

const monthDate = (month, later = 0) => new Date(Number(month.slice(0, 4)), Number(month.slice(5)) - 1 + later, 1);
const monthName = (month) => format.fullDay(monthDate(month)).replace(/^\d+ /, '');

function languagePicker(site) {
  return h('select', { 'aria-label': `Language for the client of ${format.siteName(site.url)}`, onChange: (event) => speak(site, event.target.value) },
    LANGUAGES.map(({ code, name }) => h('option', { value: code, lang: code, selected: site.language === code }, name)));
}

function siteRow(data, month, site, current) {
  const name = format.siteName(site.url);
  const busy = monthly.sending.has(`${month}/${site.id}`);
  const uptime = format.percent({ checks_total: site.checks, failed_checks: site.failed, uptime_percent: site.uptime_percent });
  const sentAt = format.time(site.sent_at);
  return h('tr', { key: site.id },
    h('th', { scope: 'row', class: 'm-site' }, name),
    h('td', { class: 'm-language' }, site.known && current ? languagePicker(site) : LANGUAGES.find(({ code }) => code === site.language)?.name),
    h('td', { class: 'm-uptime' }, `${uptime}${site.outages ? `, ${format.plural(site.outages, 'outage')}` : ''}`),
    h('td', { class: 'm-act' },
      h('a', { class: 'text-button', href: `/api/v1/reports/${month}/${encodeURIComponent(site.id)}`, target: '_blank', rel: 'noopener', 'aria-label': `Open the PDF of ${name}` }, 'Open'),
      data.telegram ? h('button', { type: 'button', class: 'text-button', disabled: busy, 'aria-label': `Send the report of ${name} to Telegram`, title: sentAt ? `Sent ${format.when(sentAt)}` : null, onClick: () => sendNow(month, site) },
        busy ? 'Sending' : sentAt ? [icons.done(), ' Send again'] : 'Send') : null));
}

const table = (data, { month, sites, current }) => h('table', { class: 'plain monthly' },
  h('thead', {}, h('tr', {}, h('th', { scope: 'col' }, 'Site'), h('th', { scope: 'col' }, 'Language'), h('th', { scope: 'col' }, 'Uptime'), h('th', { scope: 'col' }, h('span', { class: 'visually-hidden' }, 'Report')))),
  h('tbody', {}, sites.map((site) => siteRow(data, month, site, current))));

function sentNote(data, { sites }) {
  const sent = sites.filter((site) => site.sent_at).length;
  if (sent === sites.length) return `All of them went to Telegram ${format.when(format.time(sites.map((site) => site.sent_at).sort().at(-1)))}.`;
  if (sent) return `${sent} of ${sites.length} went to Telegram.`;
  return 'They did not go to Telegram.';
}

function archive(data) {
  const [present, ...rest] = data.months[0]?.current ? data.months : [null, ...data.months];
  const [last, ...older] = rest;
  return h('div', {},
    present ? h('section', { class: 'month-part' }, h('h2', {}, `${monthName(present.month)} so far`),
      h('p', { class: 'hint' }, `This is how the reports look today. The finished ones are ready on ${format.day(monthDate(present.month, 1))}.`), table(data, present)) : null,
    last ? h('section', { class: 'month-part' }, h('h2', {}, monthName(last.month)), h('p', { class: 'hint' }, sentNote(data, last)), table(data, last)) : null,
    older.map((month) => h('details', { class: 'month-part', key: month.month }, h('summary', {}, monthName(month.month)), h('p', { class: 'hint' }, sentNote(data, month)), table(data, month))),
    h('p', { class: 'hint month-part' }, 'The reports of a year stay here. For a week, for several sites in one report, or with your own words, ', h('a', { href: '/report' }, 'make a report by hand'), '.'));
}

export function monthlyView() {
  const { data } = monthly;
  if (!data) {
    return shell('Report', h('p', { class: 'loading' }, !hasReports() && state.settings ? 'Monthly reports work with STORAGE_TYPE=file.' : monthly.failed ? 'The reports did not load. The page keeps trying.' : 'Looking for the reports'));
  }
  return shell('Report', h('div', { class: 'report' }, settings(data),
    data.months.length ? archive(data)
      : h('div', { class: 'nothing' }, h('p', {}, 'Add your first site. Its report appears here after the first check.'), h('a', { class: 'button', href: '/' }, 'Go to the sites'))));
}

// Leads from the report by hand to those that send themselves.
export function monthlyHint() {
  if (!hasReports()) return null;
  const { send } = state.settings.reports;
  return h('aside', { class: 'offer', 'aria-label': 'Monthly reports' },
    h('div', {}, h('strong', {}, send ? 'The monthly reports send themselves' : 'Reports that send themselves'),
      h('p', {}, send ? 'On the 1st, a PDF about every site comes to Telegram. The reports of a year are in the archive.' : 'On the 1st of each month, a PDF about every site comes to Telegram, with your logo and in the language of the client.')),
    h('div', { class: 'offer-actions' }, h('a', { class: 'button', href: '/reports' }, send ? 'Open the archive' : 'Set them up')));
}
