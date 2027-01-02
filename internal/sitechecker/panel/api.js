const REQUEST_TIMEOUT = 20_000;
// A copy of the data can take a while over a slow connection.
const TRANSFER_TIMEOUT = 10 * 60_000;
const PAGE_SIZE = 100;

export class ApiError extends Error {
  constructor(status, code, message) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

let onSignedOut = () => {};
export function whenSignedOut(callback) {
  onSignedOut = callback;
}

async function send(method, path, body, timeout) {
  // The browser itself names the type of a file.
  const form = body instanceof FormData || body instanceof Blob;
  try {
    return await fetch(`/api/v1${path}`, {
      method,
      headers: body === undefined || form ? {} : { 'Content-Type': 'application/json' },
      body: body === undefined || form ? body : JSON.stringify(body),
      signal: AbortSignal.timeout(timeout),
    });
  } catch {
    throw new ApiError(0, 'unreachable', 'The server did not answer.');
  }
}

async function request(method, path, body, timeout = REQUEST_TIMEOUT) {
  const response = await send(method, path, body, timeout);
  if (response.status === 204) return null;
  const payload = await response.json().catch(() => ({}));
  if (response.ok) return payload;
  throw problem(response, payload, path);
}

function problem(response, payload, path) {
  const error = new ApiError(response.status, payload.error?.code || 'unknown', payload.error?.message || '');
  if (error.status === 401 && path !== '/session') onSignedOut();
  return error;
}

async function download(path, body) {
  const response = await send('POST', path, body, TRANSFER_TIMEOUT);
  if (!response.ok) throw problem(response, await response.json().catch(() => ({})), path);
  const name = /filename="([^"]+)"/.exec(response.headers.get('Content-Disposition') || '')?.[1] || 'site-checker.sitechecker';
  try {
    return { name, content: await response.blob() };
  } catch {
    throw new ApiError(0, 'unreachable', 'The connection was lost.');
  }
}

const segment = encodeURIComponent;

export const api = {
  session: () => request('GET', '/session'),
  signIn: (key, remember) => request('POST', '/session', { api_key: key, remember }),
  signOut: () => request('DELETE', '/session'),
  settings: () => request('GET', '/settings'),
  testAlert: () => request('POST', '/alerts/test'),
  connectTelegram: (token, chat) => request('PUT', '/alerts/telegram', { token, chat_id: chat }),
  disconnectTelegram: () => request('DELETE', '/alerts/telegram'),
  telegramChats: (token) => request('POST', '/alerts/telegram/chats', { token }),
  async overview() {
    const first = await request('GET', `/overview?limit=${PAGE_SIZE}`);
    const items = first.items;
    while (items.length < first.total) {
      const page = await request('GET', `/overview?limit=${PAGE_SIZE}&offset=${items.length}`);
      if (!page.items.length) break;
      items.push(...page.items);
    }
    return { ...first, items };
  },
  monitor: (id) => request('GET', `/monitors/${segment(id)}`),
  create: (input) => request('POST', '/monitors', input),
  change: (id, patch) => request('PATCH', `/monitors/${segment(id)}`, patch),
  remove: (id) => request('DELETE', `/monitors/${segment(id)}`),
  checkNow: (id) => request('POST', `/monitors/${segment(id)}/check`),
  elsewhere: (id) => request('POST', `/monitors/${segment(id)}/elsewhere`, undefined, 25_000),
  checks: (id, limit, offset = 0) => request('GET', `/monitors/${segment(id)}/checks?limit=${limit}&offset=${offset}`),
  note: (id, language, zone) => request('GET', `/monitors/${segment(id)}/note?${new URLSearchParams({ language, time_zone: zone })}`),
  siteIncidents: (id, limit) => request('GET', `/monitors/${segment(id)}/incidents?limit=${limit}`),
  acknowledge: (id, person) => request('POST', `/incidents/${segment(id)}/acknowledgement`, person ? { acknowledged_by: person } : undefined),
  unacknowledge: (id) => request('DELETE', `/incidents/${segment(id)}/acknowledgement`),
  changeBot: (input) => request('PUT', '/alerts/telegram/settings', input),
  keepAwake: (enabled) => request('PUT', '/settings/keep-awake', { enabled }),
  startWithComputer: (enabled) => request('PUT', '/settings/start-with-computer', { enabled }),
  connectHeartbeat: (url) => request('PUT', '/settings/heartbeat', { url }),
  disconnectHeartbeat: () => request('DELETE', '/settings/heartbeat'),
  exportData: (password) => download('/data/export', { password }),
  importData(file, password) {
    const form = new FormData();
    form.append('password', password);
    form.append('file', file);
    return request('POST', '/data/import', form, TRANSFER_TIMEOUT);
  },
  incidents: (status, limit, offset = 0) =>
    request('GET', `/incidents?limit=${limit}&offset=${offset}${status ? `&status=${status}` : ''}`),
  createSignal: (input) => request('POST', '/signals', input),
  changeSignal: (id, input) => request('PUT', `/signals/${segment(id)}`, input),
  clients: () => request('GET', '/clients'),
  createClient: (input) => request('POST', '/clients', input),
  changeClient: (id, input) => request('PUT', `/clients/${segment(id)}`, input),
  removeClient: (id) => request('DELETE', `/clients/${segment(id)}`),
  reports: () => request('GET', '/reports'),
  changeReports: (choice) => request('PUT', '/reports/settings', choice),
  putReportLogo: (file) => request('PUT', '/reports/logo', file, 60_000),
  removeReportLogo: () => request('DELETE', '/reports/logo'),
  sendReport: (month, id) => request('POST', `/reports/${segment(month)}/${segment(id)}/send`, undefined, 60_000),
  work: (month, id) => request('GET', `/reports/${segment(month)}/${segment(id)}/work`),
  saveWork: (month, id, input) => request('PUT', `/reports/${segment(month)}/${segment(id)}/work`, input),
  report({ from, to, buckets, ids = [] }) {
    const query = new URLSearchParams({ from: from.toISOString(), to: to.toISOString(), buckets });
    for (const id of ids) query.append('monitor_id', id);
    return request('GET', `/report?${query}`);
  },
};
