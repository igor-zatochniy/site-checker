import * as format from './format.js';
import { statusOf, threshold } from './store.js';

// Text for the client, ready to paste into a chat or an email. The outage is
// one that is over; without it the note is about the site as it is now.
export function clientNote(item, outage, month) {
  const { monitor, open_incident: incident } = item;
  const status = statusOf(item);
  const name = format.siteName(monitor.url);
  if (status === 'down' || status === 'failing') {
    const noticed = format.time(incident.last_alerted_at) ? 'We noticed it right away and are working on it.' : 'We are working on it.';
    return `Your site ${name} stopped answering ${format.when(format.time(incident.first_failure_at))}. ${noticed} I will write as soon as it is back.`;
  }
  if (outage) return `Your site ${name} is working again. It went down ${format.when(outage.start)} and was back in ${format.duration(outage.end - outage.start)}. We keep watching it.`;
  const stats = month || item.stats;
  return stats?.checks_total
    ? `Your site ${name} is working. We checked it ${format.number(stats.checks_total)} times in the last ${month ? 30 : 7} days, and it answered ${format.percent(stats)} of the time.`
    : `Your site ${name} is working. We keep checking it.`;
}

export function lastOutage(incidents) {
  const latest = incidents.find((entry) => entry.failure_count >= threshold() && format.time(entry.resolved_at) > Date.now() - format.DAY);
  return latest ? { start: format.time(latest.first_failure_at), end: format.time(latest.resolved_at) } : null;
}
