# Site Checker

[![CI](https://github.com/igor-zatochniy/site-checker/actions/workflows/ci.yml/badge.svg)](https://github.com/igor-zatochniy/site-checker/actions/workflows/ci.yml)

Site Checker is a website monitoring platform written in Go. It comes with a browser panel and a REST API, schedules checks, stores history, sends alerts, exposes Prometheus-style metrics, and protects outbound HTTP checks from SSRF.

![The panel: one site has been down for 15 minutes and 5 seconds, the rest are up](docs/panel.png)

**What a client gets every month:** [an example in English](https://igor-zatochniy.github.io/site-checker/example-report-en.pdf) and [in Ukrainian](https://igor-zatochniy.github.io/site-checker/example-report-uk.pdf). The shop is made up, and the program drew the pages.

**Would you rather have it done for you?** I check the site every minute, make the fixes that we agree on, and send this report on the 1st: [what it includes](https://igor-zatochniy.github.io/site-checker/en/) or [in Ukrainian, with the price](https://igor-zatochniy.github.io/portfolio/site-support/).

## Windows

Site Checker also runs on an ordinary computer, without a server, a database, or Docker:

1. Download `site-checker-v…-windows.exe` from the [latest release](https://github.com/igor-zatochniy/site-checker/releases/latest).
2. Start it. The panel opens, and the program stays by the clock.
3. Paste your sites. To get messages in Telegram, press **Connect**: the panel finds your chat and sends the first message.

The icon by the clock is blue while everything is up and orange when a site is down. A click opens the panel. A right click shows the rest: start with Windows, keep the computer awake, quit. Until you connect Telegram, outages show up as Windows notifications.

To update, download the new file and start it: it closes the old version and takes its place. Your sites and their history stay. Versions before 0.4.0 have a black window that you close yourself.

The program is not signed yet, so Windows may show "Windows protected your PC". Press **More info**, then **Run anyway**. The checksum of the file is on the release page.

- Sites are checked while the program runs and the computer is awake. You can close the panel. The panel shows the hours when nobody looked, and so does the client report. If you like, Site Checker keeps the computer awake while it is plugged in. For round-the-clock checks, use [a server](#your-own-server).
- When the computer itself has no internet, the panel says so, and no site counts as down. To find out, the program tries to connect to Cloudflare, Google, and Microsoft when a site does not answer.
- Sites, settings, and 31 days of history are in `%AppData%\Site Checker`. To move them to another computer or to a server, see [Copies of your data](#copies-of-your-data).
- The panel is open only to this computer, so it needs no password.

To build it yourself: `GOOS=windows go build -ldflags -H=windowsgui -o site-checker.exe ./cmd/site-checker-desktop`. The same program runs on macOS and Linux, in a terminal window instead of an icon.

## Your own server

One small server is enough, and it checks your sites around the clock. Site Checker needs no database there and no Docker: it is one program that keeps everything in its own folder. From version 0.5.0 on, run this on a Linux server (Ubuntu, Debian, or another one with systemd):

```bash
curl -fLo site-checker "https://github.com/igor-zatochniy/site-checker/releases/latest/download/site-checker-linux-$(dpkg --print-architecture)"
chmod +x site-checker
sudo ./site-checker install --domain checks.example.com
```

The command shows the address of the panel and its password. The domain must already lead to the server, and the firewall must let in the ports 80 and 443: Site Checker gets a free certificate from Let's Encrypt and renews it by itself.

- **No domain?** Leave out `--domain`. The panel is then open only on the server itself, and the command shows how to open it from your computer through SSH.
- **There is nginx or another web server?** Add `--behind-proxy`. The command shows the lines for nginx.
- **A VPN or another program keeps the port 443?** Add `--https-port 8443`, and the address of the panel ends with `:8443`. The port 80 must still be free, because Let's Encrypt asks there.
- **To update,** download the new program and run `sudo ./site-checker install`. The sites, the settings, and the password stay.
- **To see the password again,** run `sudo site-checker password`. To remove the program, run `sudo site-checker uninstall`: the sites and their history stay in `/var/lib/site-checker`.
- **Settings** from the [list below](#configuration) go to `/etc/site-checker/site-checker.env`. What the program says: `journalctl -u site-checker`.
- The service runs as a user of its own, cannot change anything outside its folder, and has no rights of the administrator except to open the ports 80 and 443. Wrong passwords are answered slowly.

### Who watches the server

A server that is down cannot write to you. Press **Watch this server** at the bottom of the panel and paste the ping address of a free check at [Healthchecks.io](https://healthchecks.io), with a period of 1 minute and a grace time of 5 minutes. Site Checker calls it every minute, but only while every site gets its checks in time. If the server, its network, or the checks stop, Healthchecks.io writes to you.

### Programs that report by themselves

A bot, a backup, or a nightly export has no page that Site Checker could open. So it works the other way round: the program calls Site Checker when all is well, and you get a message when the calls stop.

1. Press **Add sites**, then **Watch it by its signals**. Give the program a name and say how often it calls: every minute, every hour, every day.
2. Copy the address and open it at the end of the program. For a job in cron, one more command is enough:

```bash
/usr/local/bin/backup.sh && curl -fsS -m 10 --retry 3 -o /dev/null https://checks.example.com/ping/your-code
```

- **You get a message** when the silence lasts longer than it should: 5 minutes for a program that calls every minute, 26 hours for a daily one. Another message comes when the signals are back.
- **A program can also say what is wrong.** Send a few words to the same address with `/fail` at the end: `curl -d "The disk is full" https://checks.example.com/ping/your-code/fail`. They come into the message, if the program does not say within 3 minutes that all is well again.
- Until the first signal, nothing is missing and nobody gets a message. The hours when Site Checker itself did not run do not count as silence, and neither does a pause.
- Whoever knows the address can send a signal, so keep it secret like a password. It can do nothing else.
- The program has to reach Site Checker, so on a server take the address with your domain. The Windows app hears only the programs on the same computer.
- Client reports are about sites and leave the programs out. With PostgreSQL there are no signals.

### Clients

Open **Clients** and put the sites of a client together. A client has a name, a language, and settings of its own:

- **One report about all sites.** Its first page shows them side by side, and each site has a page after that. A site without a client still has a report of its own.
- **Check every** sets the same time for all sites of the client.
- **What goes into the report.** Uptime is always there. The speed, the days of the month, and the list of outages can stay out.
- **Send it to Telegram on the 1st** can be off for one client, while the others get their reports.

On the first page, the sites stand by client, and those with an outage are still at the top. **By client** turns that off. **Report so far** opens the report of the present month.

Deleting a client leaves the sites and their history as they are. With PostgreSQL there are no clients.

### Monthly reports

Open **Report**, then **Set them up**. Switch on **Send them to Telegram on the 1st**, add your logo and your name, and choose a language for each client: English, Ukrainian, Russian, German, or Polish. **Open** shows the report of the present month at any time, and **Send** sends one right away.

- **What was done** comes first in the report, because the client pays for the work and not for a chart. Open **Report**, then **Open monthly reports**, and press **Write what was done** next to the client: the work of the month, one line for each thing, the SEO score before and now, and what comes next. The score comes from you, for example from [SEO Auditor](https://github.com/igor-zatochniy/seo-auditor). Without a text, the report begins with the numbers.
- On the last day of the month, at 10:00, the bot names the clients without a text, so that you can still write it. The next month begins with the last score and with what you promised.
- Each site has one page: uptime, checks, outages, the total downtime, the average and the longest answer, how much of the time the checks were running, every day of the month, and a list of the outages with their reasons.
- The reports of the last 12 months stay in the panel, also for sites that you removed. A new logo or another language works for the old ones too.
- Without the switch nothing goes out, and the reports only wait in the panel. If Telegram does not answer on the first, Site Checker tries again every 15 minutes until the 10th.
- Days and hours follow the time zone of the computer. On a server in another zone, add `TZ=Europe/Kyiv` to the settings.
- The Windows app makes the same reports when it runs. If a server sends them already, leave the switch off there.
- With PostgreSQL there are no monthly reports, only those that you make by hand.

### The first report, at the end of an audit

A report needs history, and nobody can add it later. So add the site on the first day of an audit, and the checks run while you work. When the audit is ready, open **Report**, then **Open monthly reports**, and look for **First reports**:

1. Press **Write what was done**: what you checked and found, the score, and the next steps.
2. Add **Your offer to go on**: what the client gets each month, and the price. It stands in a box of its own, and the next client gets the same text to begin with.
3. Send the PDF together with the audit. It covers every day since the site came, also across the end of a month.

A site stays in this list for 31 days, as long as the history of its checks. After that the monthly reports go on.

### Copies of your data

**Your data** at the bottom of the panel saves everything in one file: the sites, 31 days of history, incidents, the clients, the monthly reports, and the Telegram bot. The same window loads such a file on another computer or server, and the checks go on there. The file is encrypted with a password of your choice.

- A server also makes a copy every day in `/var/lib/site-checker/backups`. It keeps the last 14 and the first one of each of the last 3 months. After writing a copy, it opens it again to be sure that it works. If a copy fails, you get a message in Telegram.
- The daily copies open with the password of the panel. To use another one, set `DAILY_COPIES_PASSWORD`; to turn them off, set `DAILY_COPIES=false`.
- They lie on the same disk as the data, so fetch them to another computer now and then: `scp "root@your-server:/var/lib/site-checker/backups/*.sitechecker" .`
- They also hold the settings of the server for reference, without the password. Loading a copy leaves the domain and the password of the panel as they are.
- After you load a copy, the previous data stays in the folder `before-import` until the next time.
- One bot, one program: when you move, quit the old Site Checker or disconnect Telegram in it. Otherwise every message comes twice, and the buttons do not work.

For several copies behind a load balancer, there is the version with PostgreSQL and RabbitMQ: see [Architecture](#architecture) and [Kubernetes](#kubernetes).

## Panel

Open `http://localhost:8080` and sign in with the value of `API_KEY`. The panel is embedded in the binary: there is nothing else to install or build.

- **Sites.** The whole day on one screen. The banner says whether everything is up, or what happened: which site is down, for how long, and who is on it. See [During an outage](#during-an-outage). Below it, every site shows its last 24 hours and what happened: an outage, slow answers, a certificate or a domain that ends soon, or hours without checks. Add many addresses at once, check, pause, and undo.
- **One site.** The last 60 checks, a chart of the answer time for a day, a week, or a month, 30 days of history, incidents, the end of the certificate and of the domain, what can be behind an error and what to check first, settings, and a ready note for the client in English, Ukrainian, Russian, German, or Polish.
- **Programs.** Bots, backups, and exports without a page, watched by their own signals. See [Programs that report by themselves](#programs-that-report-by-themselves).
- **Clients.** The sites of each client with their state, language, and report. See [Clients](#clients).
- **Pause for an hour.** The checks of a site stop while you work on it and go on by themselves.
- **Incidents.** Every outage with its start, end, length, and reason, and who took care of it. Connect Telegram step by step and send a test message.
- **Report.** A client report for a week or a month in the language of the client, with an editable summary. Save it as a PDF or copy it as a message. If the checks did not run all the time, the report says so.
- **Monthly reports.** On the first of each month at 9:00, a PDF for every client comes to Telegram, and you forward it. It begins with what you did. See [Monthly reports](#monthly-reports).
- **First reports.** Everything since the first day of an audit, with your offer to go on. See [The first report](#the-first-report-at-the-end-of-an-audit).

Press **Ctrl K** to find any site or action by a few letters. The panel follows the light or dark setting of your computer.

The panel makes no requests to other hosts, runs under a strict Content Security Policy, works on a phone, and is built for keyboards and screen readers. It talks to the same API as every other client. The API key is exchanged for an `HttpOnly`, `SameSite=Strict` session cookie and is not stored in the browser. Sessions are stateless and signed with a key derived from `API_KEY`, so they work across API replicas. Signing out removes the cookie from that browser; changing `API_KEY` ends every session.

Serve the panel over HTTPS outside a local network. Behind a reverse proxy, forward `X-Forwarded-Proto` so that the session cookie becomes `Secure`, and keep the original `Host` header.

### During an outage

- **How long.** The time runs with its units, such as “15 min 05 s”, so nobody takes it for the time of day. If several sites are down, it counts from the first one and names it.
- **What is known, and what is not.** The first line is a fact: “No response within 5 s, 15 checks in a row.” A check cannot see why, so the next line names possible causes and what to check first, and offers to compare another location.
- **Who is on it.** **I am on it** stops the reminders until recovery, and one message says when the site is back. With several sites, the button says beforehand how many it takes. Afterwards the name and the time stay on the page, in Telegram, and in the history. The reminders can also be turned on again.
- **Your name.** Everybody on a server signs in with the same key, so after the first time the panel asks for a name and keeps it in that browser. In Telegram it is the first name of whoever pressed the button.
- **No fresh checks.** If nobody looked at a site for several rounds, its status is **Unknown**, not **Up**, with the time of the last check. The note for the client then speaks about that moment as well.

### What counts as healthy

A site is healthy if it answers with the expected status in time. You can ask for more, for all new sites under **Add sites → Change what counts as healthy**, and for one site under **Settings → Edit**:

- **Text on the page.** A shop can answer with status 200 and still show an empty page or an error. Enter a text that has to be there, such as the name of the shop or the button to buy, and the site counts as down without it. Tags, line breaks, and capital letters make no difference. The first 2 MB of the page are searched, as the server sends them: a text that a script adds later in the browser is not there.
- **Slow after.** The longest answer that is still fast enough, 3 seconds unless you change it. Slow answers are not an outage, but you hear about them.

### A second opinion from other countries

A site can work for everybody and still not open from one server: a firewall blocks its address, or the network between them has a problem. So before Site Checker calls a site down, it asks computers in other countries over [Globalping](https://globalping.io), a free and open network, and compares:

- **It opens from no other country.** The site is down, and the message says so: "It is the same from Kyiv, Berlin, and Warsaw."
- **It opens there, but still not from here.** That is not an outage. The uptime stays as it is, the checks come from the other countries every 5 minutes, and you get one message that only Site Checker cannot open the site.
- **It opens everywhere again.** It was a glitch, which counts as a failed check, as always.

Press **Other countries** on the page of a site to ask at any time, or type `site-checker ask example.com` on a server.

- Globalping learns the address of a site only when the site does not answer, or when you ask. Addresses in a private network and addresses with a query, which may hold a secret, never leave: for them the checks from here decide alone.
- The protection of some sites, such as the robot check of Cloudflare, turns these computers away. Such an answer does not count, because people can still open the site.
- 250 questions an hour are free, and each time takes three. If there are too many or nobody answers, the checks from here decide alone as well.
- For an address with a path, such as `example.com/shop`, Globalping is going to ask for a free key. Create one in its [dashboard](https://dash.globalping.io) and set `GLOBALPING_TOKEN`.
- `OTHER_PLACES` names the countries, and `off` turns this off. Choose those where your visitors are.
- A site with a wait of more than about 35 seconds gets no second opinion, because the check itself takes too long.

## Messages

Site Checker writes to a Telegram chat when a site goes down and when it is back. Each message has a picture in the colours of the panel with the latest checks, and buttons that open the site and the panel:

> 🔴 **kvitka-shop.example is down**
> No response since 03:12, 3 checks in a row.
> “I am on it” stops reminders until recovery.

> 🟢 **kvitka-shop.example is back up**
> It was down for 44 minutes, from 03:12 to 03:56.

Press **I am on it** under a message, and the reminders stop until recovery. The answer says which sites it took, who took them, and since when. Reminders also say how long the site has been down.

**Note for the client** writes a short text about the outage that you can send on. One tap copies it, and another one changes the language. The bot remembers the language of each site:

> Ваш сайт kvitka-shop.example знову працює. Він не відповідав 44 хвилини, сьогодні з 03:12 до 03:56. Перевірка сьогодні о 04:10 підтвердила, що він працює. Ми й далі стежимо за ним.

The note names no cause, because a check cannot tell one. Add it as soon as the host or your team confirms it.

If a whole server stops, you get one message about all its sites, not one for each of them:

> 🔴 **5 sites are down**
> No response since 02:05. They stopped within a minute of each other. A shared server is a possible cause.
> “I am on it” stops reminders about all 5 sites that are down until recovery.

You also hear about trouble before it stops a site:

> 🟡 **The certificate of kvitka-shop.example ends in 13 days**
> It is valid until 10 January 2027 and should have renewed itself by now, so ask the host why it did not. After that browsers warn visitors away.

- **Certificate:** 14, 7, 3, and 1 days before its end. A certificate for 45 days or less starts later, because it renews itself later.
- **Domain:** 30, 14, 7, 3, and 1 days before the registration ends, and when it is over. Once a day Site Checker asks the registry over [RDAP](https://about.rdap.org). Some registries do not publish the date, such as the ones of `.de` and `.eu`; then the panel says so.
- **Only Site Checker cannot open the site:** after 5 minutes, and when it can again.
- **Slow answers:** when two thirds of the answers within 15 minutes take longer than the limit of the site, and when it is fast again.

These messages do not count as outages and leave the uptime as it is. Those that can wait come without a sound.

### The bot

The bot writes in English or Ukrainian. It answers only in the connected chat, and these commands are in its menu:

| Command | What it does |
| --- | --- |
| `/status` | How all your sites are doing now, those of a client together. |
| `/sites` | Pick a site and see its state, speed, and last failures. **Check now** repeats the check at once, and **Pause for an hour** stops the checks and the messages while you work on the site. They go on by themselves. |
| `/report` | Pick a client and a month, and the report arrives as a PDF. |
| `/settings` | The language, and a message every morning. |

The morning message comes without a sound. It says how the last 24 hours went, and it lists the glitches that were too short for a message of their own. It is off until you choose a time.

If you group the sites by [client](#clients), a message about an outage also says whose site it is.

With PostgreSQL, set the language with `TELEGRAM_LANGUAGE`. There are no reports and no morning message there.

### Connect messages

Open **Incidents → Connect messages** in the panel. It explains how to create a bot, finds the chat ID, and shows the lines for `.env`:

```text
TELEGRAM_BOT_TOKEN=123456789:AAE...
TELEGRAM_CHAT_ID=-1001234567890
COMPOSE_PROFILES=alerts
```

Restart with `docker compose up --build -d`, then press **Send a test message**.

- A message goes out after `ALERT_FAILURE_THRESHOLD` failures in a row. The first reminder comes `ALERT_COOLDOWN` later, and each next pause is twice as long: an outage of eight hours makes six messages, not forty-eight.
- A message in Telegram waits for up to 75 seconds if other sites are failing at the same moment. A message about an outage of a single site never waits. The webhook gets each site by itself and at once.
- The recovery message goes out only if there was a message about the outage, so a short glitch stays silent. Pausing a site also closes its incident silently.
- Messages about one outage arrive in order. If Telegram does not answer, they wait and retry.
- If a message cannot be delivered, for example because the bot is blocked, the panel says so and explains what to do.
- Telegram shows the times in the reader's own time zone. Set `PANEL_URL` to add a button that opens the panel.
- A new bot gets the picture, the description, and the menu of Site Checker. Whatever you have set in @BotFather stays.
- If a group does not allow pictures, the message arrives as text.
- Use a bot of its own for Site Checker. If another program reads the messages of the same bot, alerts still arrive, but `/status` and the buttons do not work.

`ALERT_WEBHOOK_URL` works instead of Telegram or together with it. It receives JSON with one of these values of `event_type`:

| `event_type` | Meaning |
| --- | --- |
| `incident.failure`, `incident.recovery` | A site is down, or back up. |
| `certificate.expiring` | The certificate ends at `expires_at`. |
| `domain.expiring` | The registration of `domain` ends at `expires_at`. |
| `response.slow`, `response.recovery` | Since `started_at` the site usually answers in `latency_ms`, which is more than `slow_after_ms`, or it is fast again. |
| `access.lost`, `access.restored` | Since `started_at` the site opens in other countries, but not from here, because of `error`, or it opens from here again. |
| `test` | A test message. |

Only the first two have an `incident_id`. `elsewhere` lists how the site looks from other countries, if they were asked.

## Technology

- Go 1.26, `net/http`, `log/slog`, goroutines, channels, and `context.Context`.
- PostgreSQL with `pgxpool`, embedded SQL migrations, persisted check jobs, monitor history, incidents, and a transactional alert outbox.
- REST API with repository/service/handler separation and API key authentication.
- OpenAPI contract in [`api/openapi.yaml`](api/openapi.yaml).
- JobQueue abstraction with in-memory and RabbitMQ implementations.
- RabbitMQ durable queue, dead-letter queue, ack/nack, retry, idempotent `job_id`, prefetch, and bounded in-memory backpressure.
- Prometheus-compatible metrics on `/metrics`, health probes on `/healthz` and dependency-aware `/readyz`, optional pprof.
- Docker multi-stage build with Alpine runtime.
- GitHub Actions for tests, race detector, `go vet`, Staticcheck, govulncheck, Trivy scans, SBOM generation, integration tests, and container build.
- Persisted alerting to Telegram and a webhook with transactional decisions, cross-replica cooldown, lease recovery, retry, and idempotency keys.
- Kubernetes manifests for API, Scheduler, Worker, Alert Dispatcher, PostgreSQL, RabbitMQ, NetworkPolicy, and optional KEDA queue-based worker scaling.

## Architecture

The same binary can run as separate roles:

```text
APP_ROLE=api        browser panel, REST API, OpenAPI, health, readiness, metrics
APP_ROLE=scheduler  claims due monitors and publishes check jobs
APP_ROLE=worker     consumes jobs and stores check results
APP_ROLE=alert-dispatcher  delivers persisted alerts to Telegram and a webhook, and answers /status in Telegram
APP_ROLE=all        local all-in-one mode
```

Storage and queue backends are configurable:

```text
STORAGE_TYPE=memory|file|postgres
QUEUE_TYPE=memory|rabbitmq
```

`file` keeps everything in the folder from `DATA_DIR` and serves one process that does everything, with the in-memory queue: the Windows app and [a small server](#your-own-server) use it. Several processes need PostgreSQL, and split scheduler and worker roles additionally require RabbitMQ. The in-memory storage forgets everything and works only in `local`, `development`, or `demo` environments.

```mermaid
flowchart LR
  Client["Client"] --> API["API role x2"]
  API --> PG[("PostgreSQL")]
  Scheduler["Scheduler role x1"] --> PG
  Scheduler --> Rabbit[("RabbitMQ queue")]
  Rabbit --> Worker["Worker role x1-10"]
  Worker --> PG
  Worker --> Sites["External websites"]
  PG --> AlertDispatcher["Alert Dispatcher role x1"]
  AlertDispatcher --> Telegram["Telegram chat"]
  AlertDispatcher --> Webhook["Alert webhook"]
  API --> Metrics["/metrics /healthz /readyz"]
  Scheduler --> Metrics
  Worker --> Metrics
```

## Source layout

- `main.go` is the thin binary entrypoint and build metadata target.
- `cmd/site-checker-desktop/` is the entrypoint of the Windows app.
- `internal/sitechecker/` contains the application runtime, domain model, storage, queue, HTTP API, observability, and tests.
- `internal/sitechecker/panel/` contains the browser panel: plain JavaScript modules and CSS without a build step or dependencies. The fonts are Geologica and Onest under the SIL Open Font License; `report_fonts/` has the same ones for the PDF reports.
- `api/openapi.yaml` is the public API contract; the runtime embeds a synchronized copy under `internal/sitechecker/api/`.
- `migrations/` is the public SQL migration directory; the runtime embeds a synchronized copy under `internal/sitechecker/migrations/`.

This keeps the executable boundary separate from application code while avoiding a risky package split that would move multiple production concerns at once.

## Database upgrades

Migrations are append-only and run under a transaction-scoped PostgreSQL advisory lock. Migration `008_monitor_url_length` enforces the same 8,192-character URL limit as the API. It intentionally stops startup when an older database contains oversized monitor URLs; it never truncates or deletes operator data.

Before upgrading an existing deployment, inspect violations without selecting the URL value itself:

```sql
SELECT id, char_length(url) AS url_length
FROM monitors
WHERE char_length(url) > 8192
ORDER BY url_length DESC, id;
```

Back up the database and shorten or remove every reported monitor through an audited maintenance procedure before retrying the migration.

## REST API

- [OpenAPI YAML](api/openapi.yaml)
- [Interactive API docs](https://igor-zatochniy.github.io/site-checker/api/)

The interactive documentation loads the explicitly pinned Redoc 2.5.0 bundle.

The running service also exposes it at:

```text
GET /api/openapi.yaml
```

Main endpoints:

```text
POST   /api/v1/monitors
GET    /api/v1/monitors
GET    /api/v1/monitors/{id}
PATCH  /api/v1/monitors/{id}
DELETE /api/v1/monitors/{id}
GET    /api/v1/monitors/{id}/checks
POST   /api/v1/monitors/{id}/check
POST   /api/v1/monitors/{id}/elsewhere
GET    /api/v1/monitors/{id}/stats
GET    /api/v1/incidents
POST   /api/v1/incidents/{id}/acknowledgement
DELETE /api/v1/incidents/{id}/acknowledgement
GET    /api/v1/monitors/{id}/incidents
GET    /api/v1/monitors/{id}/note
POST   /api/v1/signals
PUT    /api/v1/signals/{id}
GET    /ping/{code}
POST   /ping/{code}/fail
GET    /api/v1/overview
GET    /api/v1/report
GET    /api/v1/clients
POST   /api/v1/clients
PUT    /api/v1/clients/{id}
DELETE /api/v1/clients/{id}
GET    /api/v1/reports
PUT    /api/v1/reports/settings
GET    /api/v1/reports/logo
PUT    /api/v1/reports/logo
DELETE /api/v1/reports/logo
GET    /api/v1/reports/{month}/{id}
POST   /api/v1/reports/{month}/{id}/send
GET    /api/v1/reports/{month}/{id}/work
PUT    /api/v1/reports/{month}/{id}/work
POST   /api/v1/data/export
POST   /api/v1/data/import
```

`/overview` and `/report` answer questions about many monitors in one request. The panel uses them, and they suit any other dashboard as well.

`POST /api/v1/monitors/{id}/check` persists an asynchronous manual job and returns `202 Accepted`. The scheduler and workers process it through the same PostgreSQL and RabbitMQ lifecycle as periodic checks; the API role does not require external HTTP egress. Only `POST /api/v1/monitors/{id}/elsewhere` does: it asks Globalping and answers `503` without it.

`expected_status` is compared with the final HTTP response after all permitted redirects. Intermediate `3xx` responses are intentionally not matched.

API-enabled roles fail at startup unless authentication is configured. Set an `API_KEY` with at least 24 characters and send either:

```text
X-API-Key: <key>
Authorization: Bearer <key>
```

Create monitor:

```bash
curl -sS -X POST http://localhost:8080/api/v1/monitors \
  -H "Content-Type: application/json" \
  -H "X-API-Key: local-site-checker-api-key" \
  -d '{"url":"https://example.com","interval_seconds":60,"timeout_seconds":5,"expected_status":200}'
```

More request and response examples are available in [`docs/demo.md`](docs/demo.md).

## Run Locally

Fast local mode:

```bash
go test ./...
APP_ENV=local AUTH_DISABLED=true go run .
```

The service starts with no seeded monitors by default. Add monitors through the REST API, provide `SEED_URLS_FILE`, or explicitly enable demo links with `SEED_DEFAULT_LINKS=true` / `APP_ENV=demo`.

Production-like local mode:

```bash
STORAGE_TYPE=postgres \
DATABASE_URL='postgres://site_checker:site_checker@localhost:5432/site_checker?sslmode=disable' \
QUEUE_TYPE=rabbitmq \
RABBITMQ_URL='amqp://site_checker:site_checker@localhost:5672/' \
RETENTION_ENABLED=true \
API_KEY='replace-with-a-random-api-key' \
go run .
```

Docker Compose mode:

```bash
cp .env.example .env
# Replace the example credentials and set the matching connection URLs first.
docker compose up --build
```

Set the raw service passwords in `POSTGRES_PASSWORD` / `RABBITMQ_PASSWORD`, and set `DATABASE_URL` / `RABBITMQ_URL` with the same credentials percent-encoded in the URL userinfo. For example, the fixture password `sample/only#pass` becomes `sample%2Fonly%23pass` in a connection URL. Encode username/password components, not the entire URL. Keep connection URLs single-quoted in `.env`. Existing `.env` files need these two URL variables too; Compose now fails with an explicit message when either is missing instead of building an invalid URL from a raw password.

In Compose, `SEED_URLS_FILE` is a host path. When it is non-empty, Compose mounts that file read-only as `/config/seed-urls.txt` inside the scheduler. An empty value disables file seeding.

Alerts are sent by a separate service from the `alerts` profile. Set a channel in `.env` as described in [Messages](#messages), and add `COMPOSE_PROFILES=alerts` or start with the profile:

```bash
docker compose --profile alerts up --build
```

RabbitMQ Management UI is exposed on:

```text
http://localhost:15672
```

The HTTP server starts on `:8080` by default:

- `GET /healthz`
- `GET /readyz`
- `GET /metrics`
- `GET /api/openapi.yaml`

## Tests

```bash
go test ./...
go test -race ./...
go vet ./...
```

Make targets:

```bash
make ci
make integration
make docker-smoke
make k8s-dry-run
```

Integration tests use testcontainers-go and require Docker:

```bash
go test -tags=integration ./...
```

Benchmarks:

```bash
go test -bench=. -benchmem
```

## pprof

pprof is disabled by default. Enable it only in trusted development or internal networks:

```bash
APP_ENV=local AUTH_DISABLED=true ENABLE_PPROF=true go run .
```

Then open:

```text
GET /debug/pprof/
```

## Run With Docker

```bash
docker build \
  --build-arg VERSION=local \
  --build-arg COMMIT="$(git rev-parse --short HEAD)" \
  --build-arg BUILD_DATE="$(date -u +%FT%TZ)" \
  -t site-checker .
```

```bash
docker run --rm \
  --name site-checker \
  --read-only \
  --cpus=0.5 \
  --memory=256m \
  -e APP_ENV=local \
  -e AUTH_DISABLED=true \
  -p 8080:8080 \
  site-checker
```

The image-level Docker `HEALTHCHECK` probes `http://127.0.0.1:8080/healthz`. Keep `HEALTH_ADDR=:8080` when relying on that check. For a headless background role or a custom listener, replace the container healthcheck or start it with `--no-healthcheck`; Kubernetes deployments use their own probes.

## Kubernetes

Manifests live in:

```text
deploy/kubernetes/
```

Create the local Secret file first:

```bash
mkdir -p deploy/kubernetes/local
cp deploy/kubernetes/secret.example.yaml deploy/kubernetes/local/secret.yaml
```

Apply the untracked Secret explicitly, then render the local-demo overlay:

```bash
kubectl apply -f deploy/kubernetes/namespace.yaml
kubectl apply -f deploy/kubernetes/local/secret.yaml
kubectl apply -k deploy/kubernetes-overlays/local-demo/
```

The local `deploy/kubernetes/local/secret.yaml` file is ignored by git. The local-demo overlay adds the bundled PostgreSQL and RabbitMQ workloads to the secret-free application base. CI can render immutable release manifests from that base, while production deployments can provide secrets through External Secrets, SOPS, Sealed Secrets, or a managed secret store.

The checked-in Kustomize base uses a fixed version tag and never uses `latest`. A previously unused `v*` Git tag publishes both the release tag and an immutable `sha-<commit>` tag to GHCR. CI captures the pushed image digest and publishes digest-pinned Kubernetes manifests, the image digest, the SBOM, and SHA-256 checksums as durable GitHub Release assets. The same files are also retained as a workflow artifact for CI diagnostics. Use the GitHub Release manifest for production deployments:

```bash
kubectl apply -f site-checker-kubernetes-vX.Y.Z.yaml
```

When alerts are enabled, apply the matching digest-pinned `site-checker-alerts-vX.Y.Z.yaml` GitHub Release asset after configuring Telegram or the webhook in the Secret.

Use a completed `v0.1.5` or newer release for new production deployments. The `v0.1.4` image does not include RabbitMQ startup-error credential protection or the empty-list API response fixes. The older `v0.1.3` bundle also predates the current Go security updates and startup probes. Follow the [startup budget and upgrade instructions](deploy/kubernetes/README.md#startup-and-migration-budget), including the scheduler stop requirement when first applying publication fencing.

The local-demo Kubernetes setup demonstrates:

- API deployment with 2 replicas.
- Scheduler deployment with 1 replica.
- Worker deployment with 3 replicas.
- Alert Dispatcher deployment with 1 replica.
- PostgreSQL and RabbitMQ demo deployments.
- Optional KEDA `ScaledObject` for RabbitMQ queue-length scaling from 1 to 10 workers.
- NetworkPolicy default-deny baseline with explicit DNS, PostgreSQL, RabbitMQ, and HTTP/HTTPS egress.
- Probes, Services, ConfigMap, Secret, resource requests/limits, rolling updates, graceful termination, and non-root security contexts.

Apply optional KEDA scaling after installing the KEDA operator:

```bash
kubectl apply -f deploy/kubernetes/keda/
kubectl -n site-checker wait --for=condition=Ready scaledobject/site-checker-worker --timeout=120s
```

The included broker ingress policy expects the KEDA operator in namespace `keda` with pod label `app.kubernetes.io/name=keda-operator`. For another installation layout or managed RabbitMQ, follow the [KEDA network requirements](deploy/kubernetes/README.md) before enabling scaling.

Scale workers manually to observe queue-processing behavior:

```bash
kubectl -n site-checker scale deployment/site-checker-worker --replicas=1
kubectl -n site-checker scale deployment/site-checker-worker --replicas=3
kubectl -n site-checker scale deployment/site-checker-worker --replicas=6
```

Expected demonstration:

- 1 worker: backlog grows.
- 3 workers: backlog stabilizes.
- 6 workers: backlog disappears faster.

### RabbitMQ queue operations

Do not purge the main `QUEUE_NAME` queue or apply message TTL/max-length drop policies without an explicit reconciliation procedure. PostgreSQL keeps confirmed jobs in `queued` state, so deleting individual ready messages while the queue still exists cannot be distinguished from a legitimate backlog.

If the main queue has already been purged or a broker policy has dropped ready messages, first remove the TTL, expiry, or overflow/drop policy that caused the loss and stop any external topology controller from recreating the queue. Then delete the main queue and do not recreate it manually:

```bash
rabbitmqctl delete_queue site_checker.checks
```

Keep the Scheduler and at least one Worker running. Their topology check detects the missing queue, transactionally returns persisted `queued` jobs and unfinished `scheduled` publication claims to the publish path, recreates the durable topology, and republishes the jobs. Recovery revokes the affected publication tokens so a delayed confirmation for the lost queue cannot mark a recovered job as queued; active processing leases are preserved. Confirm the `Recovered check jobs after RabbitMQ topology loss` log entry and verify that queue depth and completed checks resume before closing the incident.

## Engineering trade-offs

- The service keeps one binary and selects behavior through `APP_ROLE`. This keeps deployment artifacts simple while still allowing API, Scheduler, Worker, and Alert Dispatcher roles to scale independently.
- `package main` is intentionally thin. Application code lives in `internal/sitechecker`, which gives the binary a clear boundary while keeping related internals close enough to refactor safely.
- The repository and queue interfaces support both local in-memory mode and production PostgreSQL/RabbitMQ mode. In-memory mode is fast for development, but PostgreSQL and RabbitMQ are the durable path for multi-replica deployments.
- PostgreSQL `check_jobs` is the authoritative job lifecycle: `scheduled → queued → processing → completed`, with explicit `failed` retry and terminal `dead` states. Periodic and manual jobs share this pipeline. RabbitMQ transports job IDs, while database attempts and unique processing lease tokens fence stale workers from completing a newer attempt. Processing lease expiry also revokes result, retry, and terminal-write authority before recovery runs; PostgreSQL checks its own clock after acquiring row locks. Lease recovery atomically marks a final exhausted attempt `dead`, so the scheduler cannot publish an attempt above `MAX_JOB_ATTEMPTS`.
- SSRF protection is implemented in application code and reinforced by Kubernetes NetworkPolicy. Application-level checks give portable behavior; network policy adds defense in depth in clusters.
- Checks do not reuse connections, so DNS, TCP, and TLS failures are not hidden by an earlier keep-alive connection. Latency therefore always includes connection setup.
- A check result, incident transition, cooldown decision, and alert outbox insert share one PostgreSQL transaction. Disabling a monitor resolves its open incident, because no further checks would close it. Each channel has its own outbox event, so a retry in one never repeats a message in the other. Delivery is intentionally at-least-once; for webhooks, a stable `Idempotency-Key` lets receivers deduplicate the rare retry after an ambiguous network outcome. In Telegram, such a retry shows up as a second copy.
- Built-in demo URLs are opt-in. Normal deployments start with an empty monitor set to avoid sending unintended traffic to third-party websites.
- RabbitMQ publication and consumption recover from runtime connection loss with bounded exponential backoff. Confirmed `queued` jobs are not replayed by elapsed time; they are returned to the persisted publish path only after the application proves that the main queue topology was lost. When PostgreSQL is unavailable, workers put a job back by publishing a fresh copy and acknowledging the original, so a long database outage cannot exhaust the redelivery limit of a quorum queue. Delivery remains at-least-once because a connection can fail after the broker accepted a publish or acknowledgement; persisted job states, monotonic attempts, unique result job IDs, and fenced processing leases make those retry windows safe.
- PostgreSQL retention removes expired history in indexed batches owned by the scheduler. The feature is opt-in in application configuration and explicitly enabled in the supplied scheduler deployments.
- Kubernetes source manifests use a fixed readable tag for local rendering, while release CI produces a digest-pinned deployment bundle so production rollouts reference immutable image content.

## Known limitations

- The in-memory repository and queue are intended for local development and tests, not durable production use.
- External HTTP checks are at-least-once: if a worker exits after the request completes but before the result transaction commits, the persisted lease recovery can repeat that request.
- PostgreSQL retention uses bounded deletes; table partitioning and archival to long-term storage remain deployment-specific.
- Webhook receivers should honor `Idempotency-Key` because no distributed system can guarantee exactly-once delivery across a database commit and an external HTTP endpoint.
- PostgreSQL and RabbitMQ Kubernetes manifests are suitable for local or demonstration clusters. Production deployments should use managed services or hardened StatefulSets with backups, persistence, TLS, monitoring, and secret rotation.
- KEDA queue-based scaling requires the KEDA operator to be installed separately.
- The default Kubernetes egress policy permits public IPv4 HTTP/HTTPS destinations only. IPv6 monitoring requires an environment-specific CNI policy with equivalent private and special-range exclusions.
- The project exposes Prometheus-format metrics, but alert rules and dashboards are intentionally left environment-specific.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `APP_ENV` | `production` | Strict runtime environment: `production`, `local`, `development`, or `demo`. Unknown values fail startup; `demo` enables built-in demo seed links. |
| `APP_ROLE` | `all` | Runtime role: `all`, `api`, `scheduler`, `worker`, or `alert-dispatcher`. |
| `STORAGE_TYPE` | `memory` or `postgres` when `DATABASE_URL` is set | Storage backend: `memory`, `file`, or `postgres`. Production needs `file` for one process or `postgres`; split `api`/`scheduler`/`worker` roles require PostgreSQL. |
| `DATA_DIR` | empty | Folder for `STORAGE_TYPE=file` and for the certificate of `HTTPS_DOMAIN`. |
| `HTTPS_DOMAIN` | empty | Domain of the panel, such as `checks.example.com`. The program answers there itself, with a certificate from Let's Encrypt, whose [terms](https://letsencrypt.org/repository/) you accept this way. |
| `HTTPS_ADDR`, `HTTPS_REDIRECT_ADDR` | `:443`, `:80` | Where `HTTPS_DOMAIN` is served, and where plain HTTP is redirected to it. |
| `ACME_DIRECTORY_URL` | Let's Encrypt | Another certificate authority that speaks ACME. |
| `DOMAIN_LOOKUPS` | `true` | Asks the registries once a day when the domains of the sites end. The registries see the names of the domains; `false` turns this off. |
| `OTHER_PLACES` | `UA,DE,PL` | Countries that are asked about a site that does not answer, as two-letter codes, up to 10. `off` turns this off. |
| `GLOBALPING_TOKEN` | empty | Key of a free account at Globalping. It is needed for addresses with a path and doubles the number of free questions. |
| `DAILY_COPIES` | `false`, `true` on a server set up with `install` | Makes an encrypted [copy of the data](#copies-of-your-data) every day in the folder `backups` inside `DATA_DIR`. Requires `STORAGE_TYPE=file`. |
| `DAILY_COPIES_PASSWORD` | `API_KEY` | Password that opens the daily copies, at least 8 characters. |
| `DATABASE_URL` | empty | PostgreSQL connection string. Required for `STORAGE_TYPE=postgres`. |
| `DATABASE_OPERATION_TIMEOUT` | `15s` | Upper bound for each PostgreSQL runtime operation and API request business logic. The HTTP response write timeout is always configured with an additional safety margin. |
| `DATABASE_MIGRATION_TIMEOUT` | `2m` | Upper bound for PostgreSQL pool initialization and startup migrations. |
| `RUN_MIGRATIONS` | `true` | Applies embedded SQL migrations on startup. Schema compatibility is always verified, including when this is `false`. |
| `API_KEY` | empty | API key with at least 24 characters. Required for `api` and `all` roles unless local authentication is explicitly disabled. |
| `AUTH_DISABLED` | `false` | Explicitly disables API authentication. Allowed only with `APP_ENV=local`, `development`, or `demo`; rejected in production. |
| `QUEUE_TYPE` | `memory` or `rabbitmq` when `RABBITMQ_URL` is set | Job queue backend. Split `scheduler` and `worker` roles require RabbitMQ. |
| `RABBITMQ_URL` | empty | RabbitMQ AMQP URL. Required for `QUEUE_TYPE=rabbitmq`; production rejects an explicitly disabled (`heartbeat=0`) heartbeat. |
| `RABBITMQ_CONNECT_TIMEOUT` | `5s` | Timeout for one RabbitMQ TCP and protocol connection attempt. |
| `RABBITMQ_PUBLISH_TIMEOUT` | `10s` | End-to-end limit for publishing, receiving a broker confirmation, and closing an unhealthy RabbitMQ connection; socket writes use the same upper bound. |
| `RABBITMQ_RECONNECT_INITIAL_BACKOFF` | `1s` | Initial delay before retrying a failed RabbitMQ connection or consumer session. |
| `RABBITMQ_RECONNECT_MAX_BACKOFF` | `30s` | Maximum RabbitMQ reconnect delay. |
| `QUEUE_NAME` | `site_checker.checks` | Main check job queue. |
| `DEAD_LETTER_QUEUE_NAME` | `site_checker.checks.dead` | RabbitMQ dead-letter queue. Changing it requires recreating the main queue (or a broker policy); startup fails if an existing queue has incompatible dead-letter arguments. |
| `QUEUE_BUFFER_SIZE` | `1000` | In-memory queue buffer size. |
| `QUEUE_PREFETCH` | `10` | RabbitMQ consumer prefetch. |
| `MAX_JOB_ATTEMPTS` | `3` | Strict maximum processing attempts. PostgreSQL lease recovery terminalizes an expired final attempt without publishing another delivery. |
| `WORKER_COUNT` | `10` | Number of worker goroutines in each worker process. |
| `SCHEDULER_BATCH_SIZE` | `100` | Number of due monitors claimed per scheduler tick. |
| `CHECK_LEASE_TIMEOUT` | `2m` | Bounds publication claims and processing recovery leases. Confirmed queued deliveries do not expire by time. It must be at least `max(60s + DATABASE_OPERATION_TIMEOUT, RABBITMQ_PUBLISH_TIMEOUT + DATABASE_OPERATION_TIMEOUT) + 30s`; the default minimum is `105s`. |
| `CHECK_INTERVAL` | `5m` | Default interval for seeded monitors. |
| `HTTP_TIMEOUT` | `5s` | Default `timeout_seconds` for seeded monitors. Each monitor context owns its actual timeout; this value is not a global client cap. |
| `HEALTH_ADDR` | `:8080` | Address for REST, health, and metrics endpoints. Must not be empty for `api` and `all` roles. |
| `SEED_URLS_FILE` | empty | Explicit path to a newline file or JSON array with seed URLs. Only `all` and `scheduler` roles seed monitors. |
| `SEED_DEFAULT_LINKS` | `false` | Enables built-in demo seed links. Keep disabled for normal deployments. |
| `URLS_FILE` | empty | Legacy alias for `SEED_URLS_FILE` when `SEED_URLS_FILE` is unset. |
| `EXPECTED_STATUS` | `200-399` | Status policy for legacy seeded checks. Seeded monitors store the first accepted code because each monitor uses one exact expected status. |
| `MAX_REDIRECTS` | `3` | Maximum allowed redirects. |
| `MAX_BODY_BYTES` | `65536` | Maximum response body bytes to read. |
| `MAX_HEADER_BYTES` | `65536` | Maximum response header bytes. |
| `ALLOWED_PORTS` | `80,443` | Allowed outbound destination ports. |
| `ALLOW_PRIVATE_NETWORKS` | `false` | Allows private, loopback IP, and link-local addresses when explicitly enabled; `localhost` hostnames remain blocked. Kubernetes also requires an explicit trusted-CIDR egress overlay. |
| `ALLOW_PROXY_ENV` | `false` | Uses proxy settings from the environment only in the explicit `ALLOW_PRIVATE_NETWORKS=true` trust mode; proxy-side DNS resolution is outside the local SSRF boundary. |
| `TELEGRAM_BOT_TOKEN` | empty | Token of the Telegram bot that sends alerts. Requires `TELEGRAM_CHAT_ID` and PostgreSQL or file storage. Set it for the `worker`, `alert-dispatcher`, and `api` roles. |
| `TELEGRAM_CHAT_ID` | empty | Chat, group, or public channel (`@name`) that receives alerts. |
| `TELEGRAM_LANGUAGE` | `en` | Language of the bot, `en` or `uk`. With file storage, whatever you choose in the panel or in the bot counts instead. |
| `ALERT_WEBHOOK_URL` | empty | Webhook URL that receives alerts as JSON. Requires PostgreSQL or file storage. `APP_ROLE=alert-dispatcher` needs this setting, Telegram, or both. The `api` role uses the channels to show whether messages are connected and to send a test. |
| `PANEL_URL` | empty | Public address of the panel, such as `https://status.example.com`, for links in Telegram messages. |
| `ALERT_FAILURE_THRESHOLD` | `3` | Consecutive incident failures before creating an outbox event. |
| `ALERT_COOLDOWN` | `10m` | Pause before the first reminder about one incident, enforced in the database. Each next pause is twice as long, up to 24 hours. |
| `ALERT_DISPATCH_INTERVAL` | `1s` | Poll interval when no immediately available outbox batch remains. |
| `ALERT_DISPATCH_BATCH_SIZE` | `50` | Maximum outbox events claimed and delivered concurrently per batch. |
| `ALERT_LEASE_TIMEOUT` | `1m` | Reclaims abandoned alert events. Must be at least `ALERT_DELIVERY_TIMEOUT + 2 * DATABASE_OPERATION_TIMEOUT + 5s`, covering claim completion, HTTP delivery, database finalization, and scheduling slack. The default minimum is `40s`. Delivery remains at-least-once; receivers must deduplicate the stable `Idempotency-Key`. |
| `ALERT_DELIVERY_TIMEOUT` | `5s` | Timeout for one delivery attempt. |
| `ALERT_MAX_ATTEMPTS` | `8` | Delivery attempts before an outbox event is marked `dead`. |
| `ALERT_RETRY_INITIAL_BACKOFF` | `1s` | Initial persisted retry delay. |
| `ALERT_RETRY_MAX_BACKOFF` | `5m` | Maximum exponential retry backoff. A valid `Retry-After` from the webhook or Telegram may extend the persisted delay up to 24 hours. |
| `RETENTION_ENABLED` | `false` | Enables PostgreSQL history cleanup. Allowed only for `all` or `scheduler` roles, required for production `all`, and explicitly enabled by the supplied scheduler deployments. |
| `RETENTION_INTERVAL` | `1m` | Delay between bounded cleanup passes. |
| `RETENTION_BATCH_SIZE` | `10000` | Maximum rows deleted from each retained table in one pass. |
| `CHECK_RESULTS_RETENTION` | `2160h` | Retains check results for 90 days. |
| `CHECK_JOBS_RETENTION` | `720h` | Retains completed/dead jobs for 30 days. Active jobs are never deleted. |
| `ALERT_OUTBOX_RETENTION` | `720h` | Retains delivered/dead alert events for 30 days. Pending/processing events are never deleted. |
| `RESOLVED_INCIDENT_RETENTION` | `8760h` | Retains resolved incidents for 365 days and deletes them only after all related outbox rows are gone. |
| `PANEL_ENABLED` | `true` | Serves the browser panel from API-enabled roles. The API itself does not depend on it. |
| `PANEL_CONTACT_NAME` | empty | Name shown next to offers of help in the panel. |
| `PANEL_CONTACT_URL` | empty | `https://` or `mailto:` address of the person who maintains this installation. Without it, the panel shows no offers. |
| `USER_AGENT` | `site-checker` | User-Agent used for checks. |
| `ENABLE_PPROF` | `false` | Enables `/debug/pprof/` endpoints outside production. `true` is rejected when `APP_ENV=production`. |

## URL File Example

```text
# urls.example.txt
https://example.com
https://openai.com
```

Run with an external URL file:

```bash
APP_ENV=local AUTH_DISABLED=true SEED_URLS_FILE=urls.example.txt go run .
```

Run with built-in demo links:

```bash
APP_ENV=demo AUTH_DISABLED=true go run .
```

## Security Defaults

By default, Site Checker blocks private networks, loopback addresses, link-local ranges, metadata IPs such as `169.254.169.254`, unsupported schemes, userinfo in URLs, unexpected ports, unsafe redirects, and environment proxies. Enable overrides only for trusted internal deployments.

`deploy/kubernetes/secret.example.yaml` is a template only. Create the local directory with `mkdir -p deploy/kubernetes/local`, copy the template to an untracked `deploy/kubernetes/local/secret.yaml`, apply that file explicitly, and then apply the secret-free Kustomize base. For production, use External Secrets Operator, SOPS, Sealed Secrets, or a managed secret store with rotation.

## License

This project is licensed under the [MIT License](LICENSE).
