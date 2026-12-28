import { h } from './dom.js';
import { api } from './api.js';
import * as format from './format.js';
import { state, changed } from './store.js';
import { closeButton, contactLink, contactName, copy, openDialog, say } from './parts.js';

const NAMES = { telegram: 'Telegram', webhook: 'your webhook' };
const START = 'docker compose --profile alerts up --build -d';

export const connected = () => Boolean(state.settings?.alerts.enabled);
export const trouble = () => state.overview?.alert_trouble || null;

// Without a server there is no .env file: the panel keeps the settings itself.
const editable = () => Boolean(state.settings?.alerts.editable);

const places = () => (state.settings?.alerts.channels || []).map((channel) => NAMES[channel] || channel).join(' and ');

export function rule() {
  const alerts = state.settings?.alerts;
  if (!alerts) return '';
  const failures = format.plural(alerts.failure_threshold, 'failure');
  if (!alerts.enabled) return `A site counts as down after ${failures} in a row. Messages are not connected yet.`;
  const repeat = alerts.cooldown_seconds ? ` A reminder follows after ${format.duration(alerts.cooldown_seconds * 1000)}, and then less and less often, until the site is back or somebody is on it.` : '';
  return `A message goes to ${places()} after ${failures} in a row, and one more when the site is back.${repeat}`;
}

// What a person can do about a message that did not arrive.
const REMEDIES = [
  [/blocked by the user/i, 'The bot is blocked. Open it in Telegram and press Start.'],
  [/kicked|not a member/i, 'The bot is not in the group any more. Add it again.'],
  [/chat not found/i, 'Telegram does not know this chat. Write something to the bot, then check TELEGRAM_CHAT_ID on the server.', 'Telegram does not know this chat. Write something to the bot, then connect it again.'],
  [/unauthorized|status 404: not found/i, 'Telegram does not accept the token. Check TELEGRAM_BOT_TOKEN on the server.', 'Telegram does not accept the token any more. Connect the bot again.'],
  [/reach telegram/i, 'The server cannot reach Telegram.', 'This computer cannot reach Telegram.'],
];

export function remedy(error) {
  if (!error && editable()) return 'They are waiting to be sent.';
  if (!error) return `The service that sends them is not running. Start it on the server: “${START}”.`;
  const known = REMEDIES.find(([pattern]) => pattern.test(error));
  return known ? (editable() && known[2]) || known[1] : `The answer was: ${error.replace(/^alert \w+ returned (status \d+)(: )?/, (_, status, more) => (more ? '' : status))}.`;
}

export function alertsNotice() {
  const stuck = trouble();
  if (!stuck) return null;
  return h('div', { class: 'notice', role: 'alert' }, h('div', { class: 'wrap' },
    `${stuck.count === 1 ? 'A message about an outage has' : `${stuck.count} messages about outages have`} not reached you. ${remedy(stuck.last_error)} `,
    h('button', { type: 'button', class: 'link on-color', onClick: openAlerts }, 'Check messages')));
}

export function openAlerts() {
  if (document.querySelector('dialog[open]')) return;
  const form = { token: '', error: '', searching: false, bot: '', chats: null, chat: '', copied: '', wasConnected: connected(), testing: false, results: null };
  // The settings change after a restart, so the window waits for it.
  const timer = setInterval(async () => {
    if (connected()) return;
    const settings = await api.settings().catch(() => null);
    if (!settings) return;
    state.settings = settings;
    changed();
    if (connected()) controls.update();
  }, 4000);
  const controls = openDialog((self) => (connected() ? connectedView(self, form) : setupView(self, form)),
    { label: 'alerts-title', onClose: () => clearInterval(timer) });
}

function connectedView(controls, form) {
  const test = async () => {
    if (form.testing) return;
    Object.assign(form, { testing: true, results: null });
    controls.update();
    try {
      form.results = (await api.testAlert()).results;
    } catch (error) {
      form.results = [{ channel: '', error: error.message || 'The server did not answer.' }];
    }
    form.testing = false;
    controls.update();
  };
  const stuck = trouble();
  return [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'alerts-title' }, form.wasConnected ? 'Messages about outages' : 'Messages are connected'), closeButton(controls)),
    h('p', {}, rule()),
    stuck ? h('p', { class: 'result result-bad' }, h('strong', {}, `${format.plural(stuck.count, 'message')} did not arrive since ${format.since(format.time(stuck.since))}`), remedy(stuck.last_error)) : null,
    h('div', { class: 'dialog-actions' },
      h('button', { type: 'button', class: 'button big', onClick: test }, form.testing ? 'Sending' : 'Send a test message'),
      editable() ? h('button', { type: 'button', class: 'button big quiet', onClick: () => disconnect(controls) }, 'Disconnect') : null),
    state.settings.bot?.editable ? botFields(controls) : null,
    h('div', { role: 'status' }, (form.results || []).map((result) => h('p', { class: result.delivered ? 'result' : 'result result-bad' },
      h('strong', {}, result.delivered ? `Sent to ${NAMES[result.channel]}` : `Not sent${result.channel ? ` to ${NAMES[result.channel]}` : ''}`),
      result.delivered ? (result.channel === 'telegram' ? 'Look at the chat: the message is there.' : 'The address accepted the event.') : remedy(result.error)))),
  ];
}

const BOT_LANGUAGES = [['en', 'English'], ['uk', 'Українська']];
const MORNINGS = ['07:00', '08:00', '09:00', '10:00'];

// How the bot talks, and whether it writes every morning.
function botFields(controls) {
  const { language, morning } = state.settings.bot;
  const choose = async (change) => {
    try {
      state.settings = await api.changeBot({ language, morning, ...change });
      say('Saved. The menu of the bot follows within a minute.');
    } catch (error) {
      say(error.message || 'This was not saved. Try again.');
    }
    changed();
    controls.update();
  };
  const times = [...new Set([...MORNINGS, ...(morning ? [morning] : [])])].sort();
  return h('div', { class: 'bot-settings' },
    h('fieldset', { class: 'field' }, h('legend', {}, 'The bot writes in'),
      h('div', { class: 'choices' }, BOT_LANGUAGES.map(([code, name]) => h('label', { class: 'choice', key: code },
        h('input', { type: 'radio', name: 'bot-language', checked: language === code, onChange: () => choose({ language: code }) }), h('span', { lang: code }, name))))),
    h('div', { class: 'field' }, h('label', { for: 'bot-morning' }, 'Every morning, without a sound'),
      h('select', { id: 'bot-morning', onChange: (event) => choose({ morning: event.target.value }) },
        h('option', { value: '', selected: !morning }, 'No message'),
        times.map((time) => h('option', { value: time, selected: morning === time }, `How the last 24 hours went, at ${time}`))),
      h('span', { class: 'hint' }, 'It also tells about glitches that were too short for a message.')));
}

async function disconnect(controls) {
  try {
    state.settings = await api.disconnectTelegram();
  } catch (error) {
    say(error.message || 'Telegram is still connected. Try again.');
    return;
  }
  controls.close();
  changed();
  say('Telegram is disconnected. Nobody gets messages about outages now.', { label: 'Connect again', run: openAlerts });
}

const FIND_ERRORS = {
  invalid_token: 'Telegram does not know this token. Copy it again from @BotFather.',
  telegram_unreachable: 'Telegram does not answer. Check the internet connection and try again.',
  unreachable: 'Site Checker did not answer. Try again.',
};

const chatName = (chat) => (chat.type === 'private' ? `${chat.name || 'You'}, private chat` : chat.name || chat.id);

function setupView(controls, form) {
  const update = () => controls.update();
  const code = (text, ready = true) => h('div', { class: 'code' }, h('code', {}, text), ready
    ? h('button', { type: 'button', onClick: async () => { form.copied = await copy(text) ? text : ''; update(); } }, form.copied === text ? 'Copied' : 'Copy') : null);
  const link = (href, text) => h('a', { href, target: '_blank', rel: 'noopener' }, text);

  const find = async (event) => {
    event.preventDefault();
    if (form.searching) return;
    Object.assign(form, { error: form.token.trim() ? '' : 'Paste the token from @BotFather first.', chats: null, chat: '' });
    if (form.error) {
      update();
      document.getElementById('bot-token').focus();
      return;
    }
    form.searching = true;
    update();
    try {
      const { bot, chats } = await api.telegramChats(form.token.trim());
      Object.assign(form, { bot, chats, chat: chats[0]?.id || '' });
    } catch (error) {
      form.error = FIND_ERRORS[error.code] || `Telegram did not answer the question. ${error.message}`;
    }
    form.searching = false;
    update();
  };

  const connect = async () => {
    if (form.connecting) return;
    Object.assign(form, { connecting: true, connectError: '' });
    update();
    try {
      state.settings = await api.connectTelegram(form.token.trim(), form.chat);
      form.results = [{ channel: 'telegram', delivered: true }];
      changed();
    } catch (error) {
      form.connectError = error.code === 'unreachable' ? FIND_ERRORS.unreachable : remedy(error.message);
    }
    form.connecting = false;
    update();
  };

  const ready = Boolean(form.chat);
  const lines = `TELEGRAM_BOT_TOKEN=${ready ? form.token.trim() : '…'}\nTELEGRAM_CHAT_ID=${ready ? form.chat : '…'}\nCOMPOSE_PROFILES=alerts`;
  return [
    h('div', { class: 'dialog-head' }, h('h2', { id: 'alerts-title' }, 'Get a message when a site goes down'), closeButton(controls)),
    h('p', {}, 'Telegram writes to you when a site goes down and when it is back. You need your own bot, which is free.'),
    h('form', { novalidate: true, onSubmit: find }, h('ol', { class: 'steps' },
      h('li', {}, 'In Telegram, open ', link('https://t.me/BotFather', '@BotFather'), ', send /newbot and choose a name. It answers with a token.',
        h('div', { class: 'field' }, h('label', { for: 'bot-token' }, 'Token'),
          h('input', { id: 'bot-token', value: form.token, autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', placeholder: '123456789:AAE…', 'aria-invalid': form.error ? 'true' : null, 'aria-describedby': 'bot-token-error',
            onInput: (event) => { Object.assign(form, { token: event.target.value, error: '', chats: null, chat: '' }); update(); } }),
          h('span', { id: 'bot-token-error', class: 'error', role: 'alert' }, form.error))),
      h('li', {}, 'Open your new bot and press Start. For a team, add the bot to your group instead.',
        h('div', { class: 'step-action' }, h('button', { type: 'submit', class: form.chats?.length ? 'button quiet' : 'button' }, form.searching ? 'Looking' : form.chats ? 'Look again' : 'Find my chat')),
        h('div', { role: 'status' }, !form.chats ? null : form.chats.length
          ? h('fieldset', { class: 'field' }, h('legend', {}, 'Send messages to'),
            h('div', { class: 'choices is-list' }, form.chats.map((chat) => h('label', { class: 'choice', key: chat.id },
              h('input', { type: 'radio', name: 'chat', checked: form.chat === chat.id, onChange: () => { form.chat = chat.id; update(); } }), h('span', {}, chatName(chat))))))
          : h('p', { class: 'result result-bad' }, h('strong', {}, 'Nobody has written to the bot yet'), 'Open ', link(`https://t.me/${form.bot}`, `@${form.bot}`), ', press Start, then look again.'))),
      editable()
        ? h('li', {}, 'Connect it. The first message arrives in the chat right away.',
          ready ? h('div', { class: 'step-action' }, h('button', { type: 'button', class: 'button', onClick: connect }, form.connecting ? 'Connecting' : 'Connect Telegram')) : null,
          h('div', { role: 'status' }, form.connectError ? h('p', { class: 'result result-bad' }, h('strong', {}, 'Telegram is not connected'), form.connectError) : null))
        : [h('li', {}, 'On the server, add these lines to the end of the .env file:', code(lines, ready)),
          h('li', {}, 'Restart Site Checker there. This window will show when Telegram is connected.', code('docker compose up --build -d'))])),
    editable() ? null : h('details', { class: 'other-ways' }, h('summary', {}, 'Slack, email or your own system'),
      h('p', { class: 'hint' }, 'Site Checker can send each event to a webhook, for example in n8n or Make. Add these lines instead and restart:'),
      code("ALERT_WEBHOOK_URL='https://your-webhook-address'\nCOMPOSE_PROFILES=alerts")),
    state.settings?.contact && !editable() ? h('div', { class: 'offer' },
      h('div', {}, h('strong', {}, 'Rather not touch the server?'), h('p', {}, `${contactName()} connects Telegram, Slack or email for you.`)),
      h('div', { class: 'offer-actions' }, h('a', { class: 'button', target: '_blank', rel: 'noopener', href: contactLink('Hello! Please connect Site Checker messages for me. I want them in: ') }, `Ask ${contactName()}`))) : null,
  ];
}
