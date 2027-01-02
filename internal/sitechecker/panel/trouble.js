import * as format from './format.js';

// What needs attention before it stops a site. The rules are those of the
// messages, so that the panel and Telegram never disagree.

const CERTIFICATE_DAYS = [14, 7, 3, 1];
const DOMAIN_DAYS = 30;

const HOUR = format.DAY / 24;
const until = (left) => (left <= HOUR ? 'within an hour' : left < 2 * format.DAY ? `in ${format.plural(Math.floor(left / HOUR), 'hour')}` : `in ${format.plural(Math.floor(left / format.DAY), 'day')}`);

function certificateEnds(monitor, now) {
  const [issued, expires] = [format.time(monitor.certificate_issued_at), format.time(monitor.certificate_expires_at)];
  if (!expires || expires <= now) return null;
  const lifetime = issued ? expires - issued : Infinity;
  const first = CERTIFICATE_DAYS.find((days) => days * format.DAY <= lifetime / 4);
  return first && expires - now <= first * format.DAY ? expires : null;
}

export function troubles(monitor, now = Date.now()) {
  if (!monitor.enabled) return [];
  const found = [];
  const domain = format.time(monitor.domain_expires_at);
  if (domain && domain - now <= DOMAIN_DAYS * format.DAY) {
    found.push(domain <= now ? {
      kind: 'domain', short: 'The registration of the domain is over', title: `The registration of ${monitor.domain} is over`,
      text: `It ended on ${format.fullDay(domain)}. Renew it at the registrar now: the site and its mail can stop at any moment.`,
    } : {
      kind: 'domain', short: `The domain ends ${until(domain - now)}`, title: `The registration of ${monitor.domain} ends ${until(domain - now)}`,
      text: `It is paid until ${format.fullDay(domain)}. Renew it at the registrar, or the site and its mail stop.`,
    });
  }
  const certificate = certificateEnds(monitor, now);
  if (certificate) {
    found.push({
      kind: 'certificate', short: `The certificate ends ${until(certificate - now)}`, title: `The certificate ends ${until(certificate - now)}`,
      text: `It is valid until ${format.fullDay(certificate)} and should have renewed itself by now, so ask the host why it did not. After that browsers warn visitors away.`,
    });
  }
  const here = format.time(monitor.only_here_since);
  if (here && now - here >= 5 * 60_000) {
    const { short } = format.reason(monitor.only_here_error, 0, monitor.timeout_seconds);
    found.push({
      kind: 'here', short: `Only Site Checker cannot open it, since ${format.since(here)}`, title: `Only Site Checker cannot open this site, since ${format.since(here)}`,
      text: `${short} here, but the site works from other countries, so visitors can use it. The host may block the address of Site Checker, or the network between them has a problem. Meanwhile the checks come from other countries.`,
    });
  }
  const slow = format.time(monitor.slow_since);
  if (slow) {
    found.push({
      kind: 'slow', short: `Slow since ${format.since(slow)}`, title: `Slow since ${format.since(slow)}`,
      text: `Most answers take more than ${format.seconds(monitor.slow_after_ms)}. Possible causes include server load or a page that became heavy. Check hosting metrics first.`,
    });
  }
  return found;
}
