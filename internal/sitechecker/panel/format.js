const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
export const DAY = 24 * HOUR;

const LOCALE = 'en-GB';
const clockFormat = new Intl.DateTimeFormat(LOCALE, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
const dayFormat = new Intl.DateTimeFormat(LOCALE, { day: 'numeric', month: 'long' });
const fullDayFormat = new Intl.DateTimeFormat(LOCALE, { day: 'numeric', month: 'long', year: 'numeric' });
const weekdayFormat = new Intl.DateTimeFormat(LOCALE, { weekday: 'long' });
const numberFormat = new Intl.NumberFormat('en-US');

// The API writes an unset time as year 1.
export function time(value) {
  if (!value) return null;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) || date.getUTCFullYear() < 1970 ? null : date;
}

export const number = (value) => numberFormat.format(Math.round(value));
export const milliseconds = (value) => `${number(value)} ms`;
// "640 ms", "2.4 s", "3 s"
export const seconds = (value) => (value < 1000 ? milliseconds(value) : `${Number((value / 1000).toFixed(1))} s`);
export const plural = (count, one, many = `${one}s`) => `${number(count)} ${count === 1 ? one : many}`;
export const sentence = (text) => text[0].toUpperCase() + text.slice(1);
export const clock = (date) => clockFormat.format(date);
export const day = (date) => dayFormat.format(date);
export const fullDay = (date) => fullDayFormat.format(date);
// "19 to 25 December 2026"
export function period(from, to) {
  if (startOfDay(from).getTime() === startOfDay(to).getTime()) return fullDay(to);
  if (from.getFullYear() !== to.getFullYear()) return `${fullDay(from)} to ${fullDay(to)}`;
  return `${from.getMonth() === to.getMonth() ? from.getDate() : day(from)} to ${fullDay(to)}`;
}
export const weekday = (date) => weekdayFormat.format(date);

const WORDS = ['No', 'One', 'Two', 'Three', 'Four', 'Five', 'Six', 'Seven', 'Eight', 'Nine', 'Ten'];
export const word = (count) => WORDS[count] ?? number(count);

export function startOfDay(date) {
  const copy = new Date(date);
  copy.setHours(0, 0, 0, 0);
  return copy;
}

export function moment(date, now = new Date()) {
  const days = Math.round((startOfDay(now) - startOfDay(date)) / DAY);
  if (days === 0) return `Today, ${clock(date)}`;
  if (days === 1) return `Yesterday, ${clock(date)}`;
  const withYear = date.getFullYear() !== now.getFullYear();
  return `${withYear ? fullDay(date) : day(date)}, ${clock(date)}`;
}

export function since(date, now = new Date()) {
  return startOfDay(date).getTime() === startOfDay(now).getTime() ? clock(date) : moment(date, now).replace(/^Y/, 'y');
}

// For the middle of a sentence: "today at 09:41", "on 15 December at 03:12".
export function when(date, now = new Date()) {
  const [dayText, clockText] = moment(date, now).split(', ');
  return /^(Today|Yesterday)$/.test(dayText) ? `${dayText.toLowerCase()} at ${clockText}` : `on ${dayText} at ${clockText}`;
}

export function duration(span) {
  if (span < MINUTE) return 'less than a minute';
  const minutes = Math.round(span / MINUTE);
  if (minutes < 60) return plural(minutes, 'minute');
  if (span < 2 * DAY) {
    const hours = Math.floor(minutes / 60);
    const rest = minutes % 60;
    return rest ? `${hours} h ${rest} min` : plural(hours, 'hour');
  }
  return plural(Math.round(span / DAY), 'day');
}

// How long something lasts already. It counts full minutes only, so the words
// and the running clock never disagree.
export const soFar = (span) => duration(span - (span % MINUTE));

// "15 min 05 s", "1 h 02 min", "3 days": how long an outage lasts right now.
// Each number comes with its unit, so nobody takes it for the time of day.
export function stopwatch(span) {
  const seconds = Math.max(0, Math.floor(span / 1000));
  const pad = (value) => String(value).padStart(2, '0');
  const [hours, minutes, rest] = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60];
  if (hours >= 48) return [[String(Math.floor(hours / 24)), 'days'], [String(hours % 24), 'h']];
  if (hours) return [[String(hours), 'h'], [pad(minutes), 'min']];
  return minutes ? [[String(minutes), 'min'], [pad(rest), 's']] : [[String(rest), 's']];
}

// "Today, 11:12 to 11:27", "Yesterday, 23:50 to today, 00:10"
export function stretch(start, end) {
  return `${moment(start)} to ${startOfDay(start).getTime() === startOfDay(end).getTime() ? clock(end) : moment(end).replace(/^[TY]/, (letter) => letter.toLowerCase())}`;
}

export function ago(date, now = new Date()) {
  const seconds = Math.max(0, Math.round((now - date) / 1000));
  if (seconds < 5) return 'just now';
  if (seconds < 60) return `${seconds} seconds ago`;
  return `${duration(now - date)} ago`;
}

// Rounds down, so that 100% always means that not one check failed.
export function percent(stats) {
  if (!stats || !stats.checks_total) return 'No data';
  if (!stats.failed_checks) return '100%';
  return `${(Math.floor(Math.min(stats.uptime_percent, 99.99) * 100) / 100).toFixed(2)}%`;
}

export function every(seconds) {
  if (seconds % 86400 === 0) return seconds === 86400 ? '1 day' : `${seconds / 86400} days`;
  if (seconds % 3600 === 0) return `${seconds / 3600} h`;
  if (seconds % 60 === 0) return `${seconds / 60} min`;
  return `${seconds} s`;
}

export function siteName(url) {
  // A program that reports by itself has a name instead of an address.
  if (url.startsWith('signal:')) return url.slice('signal:'.length);
  return url.replace(/^https?:\/\//i, '').replace(/\/$/, '');
}

const REASONS = [
  { kind: 'signal', pattern: /^no signal$/, short: () => 'No signal' },
  { kind: 'text', pattern: /^expected text is not on the page/, short: () => 'Text not found' },
  { kind: 'robot', pattern: /^a robot check of the site/, short: () => 'Robot check' },
  { kind: 'timeout', pattern: /deadline exceeded|timeout|timed out/i, short: (_, wait) => (wait ? `No response within ${wait} s` : 'No response') },
  { kind: 'domain', pattern: /no such host|server misbehaving|lookup /i, short: () => 'Domain not found' },
  { kind: 'certificate', pattern: /x509|certificate|tls:/i, short: () => 'Certificate problem' },
  { kind: 'refused', pattern: /connection refused/i, short: () => 'Connection refused' },
  { kind: 'dropped', pattern: /connection reset|\bEOF\b|broken pipe/i, short: () => 'Connection dropped' },
  { kind: 'redirect', pattern: /stopped after \d+ redirects/i, short: () => 'Too many redirects' },
  { kind: 'blocked', pattern: /not allowed|blocked/i, short: () => 'Address not allowed' },
];

// Turns a technical error into a cause that a client manager understands.
export function reason(error, statusCode, waitSeconds) {
  const [, problem] = /^reported: (.+)$/s.exec(error || '') || [];
  if (problem) return { kind: 'reported', short: sentence(problem) };
  const status = Number(/unexpected status(?: code)? (\d{3})/i.exec(error || '')?.[1] || (error ? 0 : statusCode)) || 0;
  if (status) return { kind: statusKind(status), status, short: `Status ${status}`, name: STATUS_NAMES[statusKind(status)] };
  const known = REASONS.find(({ pattern }) => pattern.test(error || ''));
  if (known) return { kind: known.kind, wait: waitSeconds, short: known.short(error, waitSeconds) };
  return { kind: 'unknown', short: 'Request failed' };
}

const STATUS_NAMES = {
  denied: 'Access refused', missing: 'Page not found', busy: 'Server is busy', broken: 'Site error', unexpected: 'Unexpected status',
};

function statusKind(status) {
  if (status === 401 || status === 403 || status === 429) return 'denied';
  if (status === 404 || status === 410) return 'missing';
  if (status === 502 || status === 503 || status === 504) return 'busy';
  if (status >= 500) return 'broken';
  return 'unexpected';
}

// A check sees what happened, not why. So each text names possible causes and
// the first thing to look at, and none of them is a diagnosis.
const MEANINGS = {
  signal: 'Possible causes include a program that stopped or hangs, or a network that keeps it from Site Checker. See whether it runs, and look into its log.',
  reported: 'The program still runs, and these are its own words. Look into its log for more.',
  text: 'The site answers, but the text that you wait for is not on the page. Visitors may see an empty page or an error, so open it and look.',
  robot: 'The protection of the site, such as Cloudflare, lets only people in, so visitors can probably still open it. Ask the owner to allow the address of Site Checker.',
  timeout: 'Possible causes include server load or a slow page. Check hosting metrics.',
  domain: 'Possible causes include an expired domain or changed DNS records. Check both at the domain registrar.',
  certificate: 'Possible causes include an expired certificate or one for another domain. Browsers warn visitors about both, so look at the certificate first.',
  refused: 'Possible causes include a stopped web server or a firewall. Ask the host to look at both.',
  dropped: 'The connection ended before the whole answer came. Possible causes include a restart or a limit on the server. Look into its log.',
  redirect: 'The page went on redirecting and never opened. Possible causes include a recent change of the redirects or of HTTPS. Look at those settings first.',
  blocked: 'The page redirects to an address that Site Checker must not open, such as a private network.',
  denied: 'The site turned the check away. Possible causes include a firewall or bot protection, so visitors may still get in.',
  missing: 'Possible causes include a removed or a moved page. Restore it or add a redirect.',
  busy: 'Possible causes include server load or maintenance. Check hosting metrics.',
  broken: 'The site answered with an error of its own. Possible causes include a recent update. Look at the error log, and undo the update if the error began with it.',
  unexpected: 'The site answers, but with another status than you expect. Check the page or change the healthy status in Settings.',
  unknown: 'The request failed before the site could answer. The technical text below says more.',
};
export const meaning = (kind) => MEANINGS[kind] || MEANINGS.unknown;

export function parseAddresses(text, existingUrls) {
  const known = new Set(existingUrls.map(addressKey));
  const urls = [];
  const problems = [];
  for (const raw of text.split(/[\s,;]+/).filter(Boolean)) {
    const candidate = /^[a-z][a-z0-9+.-]*:\/\//i.test(raw) ? raw : `https://${raw}`;
    const parsed = URL.canParse(candidate) ? new URL(candidate) : null;
    const isSite = parsed && /^https?:$/.test(parsed.protocol) && /[^.]\.[^.]/.test(parsed.hostname) && !parsed.username;
    if (!isSite) {
      problems.push({ raw, text: `“${raw}” is not a site address. Write it like example.com.` });
      continue;
    }
    const key = addressKey(candidate);
    if (known.has(key)) {
      if (!urls.some((url) => addressKey(url) === key)) problems.push({ raw, text: `${siteName(candidate)} is already on your list.` });
      continue;
    }
    known.add(key);
    urls.push(candidate);
  }
  return { urls, problems };
}

function addressKey(url) {
  const parsed = URL.canParse(url) ? new URL(url) : null;
  return parsed ? `${parsed.protocol}//${parsed.host}${parsed.pathname.replace(/\/$/, '')}${parsed.search}` : url;
}
