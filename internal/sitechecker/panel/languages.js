import { h } from './dom.js';
import * as format from './format.js';
import { memory } from './store.js';
import { share } from './day.js';

// The languages of the texts that a client reads: reports and notes. The panel
// itself speaks English.

const MINUTE = 60_000;

// Slavic languages have three forms: 1 перевірка, 2 перевірки, 5 перевірок.
const forms = (locale) => {
  const rules = new Intl.PluralRules(locale);
  return (count, one, few, many = few) => ({ one, few }[rules.select(count)] ?? many);
};

function language(code, name, locale, texts) {
  const numbers = new Intl.NumberFormat(code === 'en' ? 'en-US' : locale, { useGrouping: 'always' });
  const clocks = new Intl.DateTimeFormat(locale, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
  const days = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'long' });
  const weekdays = new Intl.DateTimeFormat(locale, { weekday: 'long' });
  const shortWeekdays = new Intl.DateTimeFormat(locale, { weekday: 'short' });
  const fullDays = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'long', year: 'numeric' });
  const tools = {
    form: forms(locale),
    // A narrow space keeps the number in one piece.
    number: (value) => numbers.format(Math.round(value)).replace(/\s/g, '\u202f'),
    clock: (date) => clocks.format(date),
    day: (date) => days.format(date),
    weekday: (date) => weekdays.format(date),
    shortWeekday: (date) => format.sentence(shortWeekdays.format(date).replace('.', '')),
    period: (from, to) => (code === 'en' ? format.period(from, to) : fullDays.formatRange(from, to)),
    count(count, ...words) {
      return `${tools.number(count)} ${tools.form(count, ...words)}`;
    },
    duration(span) {
      if (span < MINUTE) return text.lessThanMinute;
      const minutes = Math.round(span / MINUTE);
      if (minutes < 60) return tools.count(minutes, ...text.minute);
      if (span < 2 * format.DAY) {
        const hours = Math.floor(minutes / 60);
        return minutes % 60 ? text.hoursAndMinutes(hours, minutes % 60) : tools.count(hours, ...text.hour);
      }
      return tools.count(Math.round(span / format.DAY), ...text.dayWord);
    },
    when: (date) => text.moment(tools.day(date), tools.clock(date)),
    percent: (stats) => (stats?.checks_total ? text.written(format.percent(stats)) : text.noData),
    share: (part) => text.written(share(part)),
    milliseconds: (value) => `${tools.number(value)} ${text.ms}`,
  };
  const text = texts(tools);
  return { code, name, ...tools, ...text };
}

const comma = (value) => value.replace('.', ',');

export const LANGUAGES = [
  language('en', 'English', 'en-GB', (t) => {
    const some = (count) => (count <= 10 ? format.word(count).toLowerCase() : t.number(count));
    return {
      minute: ['minute', 'minutes'], hour: ['hour', 'hours'], dayWord: ['day', 'days'], lessThanMinute: 'less than a minute',
      hoursAndMinutes: (hours, minutes) => `${hours} h ${minutes} min`,
      moment: (day, clock) => `on ${day} at ${clock}`,
      written: (value) => value, noData: 'No data', ms: 'ms',
      title: 'Website report', site: 'Site', uptime: 'Uptime', average: 'Average', averageAnswer: 'Average answer',
      slowest: 'The slowest on average', fastest: 'The fastest on average',
      next: 'What I would do next', signature: 'Checked with Site Checker',
      stayedUp: (total) => (total === 1 ? 'Your site stayed up' : `All ${some(total)} of your sites stayed up`),
      upWhenChecked: 'There were no outages during the checks',
      siteDown: (span) => `Your site was down for ${span}`,
      sitesDown: (fell, total) => (fell === total ? 'Every one of your sites went down' : `${format.word(fell)} of your ${some(total)} sites went down`),
      noFailures: (checks) => `${t.count(checks, 'check', 'checks')} and not one failure.`,
      someFailures: (checks, failures) => `${t.count(checks, 'check', 'checks')}. ${failures === 1 ? 'One failed, and the site was back right away.' : `${t.number(failures)} failed, and each time the site was back right away.`}`,
      speed: (total, slow) => (total === 1 ? `The site ${slow ? 'is slow enough to fix now' : 'also answered fast'}.` : slow ? 'One site is slow enough to fix now.' : 'Every site also answered fast.'),
      oneOutage: (began) => `It happened ${began}. The other checks went well.`,
      outages: (span, began) => `${format.sentence(span)} in total. The longest outage began ${began}.`,
      atNight: (when) => `at night, ${when}`,
      covered: (part) => `The checks were running ${part} of the time.`,
      times: (weekday, day, from, to) => `${weekday}, ${day}, ${from}${to ? ` to ${to}` : ', not over yet'}`,
      inTotal: (count) => `${t.count(count, 'outage', 'outages')} in total`,
      checksIn: (checks, period) => `${t.count(checks, 'check', 'checks')}, ${period}.`,
      line: (name, span, uptime) => `${name}: down for ${span}, uptime ${uptime}`,
      reasons: { text: 'Text not found', robot: 'Robot check', status: (code) => `Status ${code}`, timeout: (_, wait) => (wait ? `No response within ${wait} s` : 'No response'), domain: 'Domain not found', certificate: 'Certificate problem', refused: 'Connection refused', dropped: 'Connection dropped', redirect: 'Too many redirects', blocked: 'Address not allowed', unknown: 'Request failed' },
      advice: {
        busy: (name, when, reason) => `Check the hosting limits of ${name}. Possible causes of “${reason}” include server load or maintenance.`,
        broken: (name, when, reason) => `Look at the error log of ${name} for what happened ${when}. ${reason} is an error in the site itself.`,
        robot: (name) => `Allow the monitoring in the protection of ${name}, so that the checks see the page.`,
        text: (name, when) => `Look at ${name}: a part of the page was missing ${when}.`,
        missing: (name) => `Restore the page ${name} or redirect it to a new address.`,
        denied: (name) => `Check the firewall of ${name}. It turned the checks away and could do the same to visitors.`,
        certificate: (name) => `Renew the HTTPS certificate of ${name} and turn on automatic renewal.`,
        domain: (name) => `Check when the domain of ${name} expires and who manages its DNS.`,
        other: (name, when) => `Ask the host of ${name} whether a backup or an update ran ${when}.`,
        slow: (name, answer) => `Speed up ${name}. It takes ${answer} to answer on average.`,
        nothing: 'Nothing urgent. Keep the checks running: a quiet period says little about the next one.',
      },
    };
  }),
  language('uk', 'Українська', 'uk-UA', (t) => ({
    minute: ['хвилину', 'хвилини', 'хвилин'], hour: ['годину', 'години', 'годин'], dayWord: ['день', 'дні', 'днів'], lessThanMinute: 'менше хвилини',
    hoursAndMinutes: (hours, minutes) => `${hours} год ${minutes} хв`,
    moment: (day, clock) => `${day} ${clock.startsWith('11') ? 'об' : 'о'} ${clock}`,
    written: comma, noData: 'Немає даних', ms: 'мс',
    title: 'Звіт про сайти', site: 'Сайт', uptime: 'Доступність', average: 'Відповідь', averageAnswer: 'Середній час відповіді',
    slowest: 'Найповільніший у середньому', fastest: 'Найшвидший у середньому',
    next: 'Що варто зробити далі', signature: 'Перевірено в Site Checker',
    stayedUp: (total) => (total === 1 ? 'Ваш сайт працював без збоїв' : 'Усі ваші сайти працювали без збоїв'),
    upWhenChecked: 'Під час перевірок збоїв не було',
    siteDown: (span) => `Ваш сайт не працював ${span}`,
    sitesDown: (fell, total) => (fell === total ? 'Збої були на кожному вашому сайті' : `Збої були на ${fell} із ${total} ваших сайтів`),
    noFailures: (checks) => `${t.count(checks, 'перевірка', 'перевірки', 'перевірок')} і жодної невдалої.`,
    someFailures: (checks, failures) => `${t.count(checks, 'перевірка', 'перевірки', 'перевірок')}. ${failures === 1 ? 'Одна була невдалою, і сайт одразу відновився.' : `Невдалих – ${t.number(failures)}, і щоразу сайт одразу відновлювався.`}`,
    speed: (total, slow) => (total === 1 ? (slow ? 'Але сайт відповідає повільно, це варто виправити.' : 'Сайт також відповідав швидко.') : slow ? 'Один із сайтів відповідає повільно, це варто виправити.' : 'Усі сайти відповідали швидко.'),
    oneOutage: (began) => `Це сталося ${began}. Інші перевірки пройшли добре.`,
    outages: (span, began) => `Разом ${span}. Найдовший збій почався ${began}.`,
    atNight: (when) => `${when}, вночі`,
    covered: (part) => `Перевірки працювали ${part} часу.`,
    times: (weekday, day, from, to) => `${weekday}, ${day}, ${from}${to ? `–${to}` : ', ще триває'}`,
    inTotal: (count) => `Усього ${t.count(count, 'збій', 'збої', 'збоїв')}`,
    checksIn: (checks, period) => `${t.count(checks, 'перевірка', 'перевірки', 'перевірок')}, ${period}`,
    line: (name, span, uptime) => `${name}: не працював ${span}, доступність ${uptime}`,
    reasons: { text: 'Немає потрібного тексту', robot: 'Перевірка на робота', status: (code) => `Статус ${code}`, timeout: (_, wait) => (wait ? `Немає відповіді ${wait} с` : 'Немає відповіді'), domain: 'Домен не знайдено', certificate: 'Проблема із сертифікатом', refused: 'З’єднання відхилено', dropped: 'З’єднання обірвалося', redirect: 'Забагато перенаправлень', blocked: 'Адреса не дозволена', unknown: 'Запит не вдався' },
    advice: {
      busy: (name, when, reason) => `Перевірити ліміти хостингу для ${name}. Можливі причини «${reason}» – навантаження на сервер або його обслуговування.`,
      broken: (name, when, reason) => `Переглянути, що було в журналі помилок ${name} ${when}. ${reason} – це помилка самого сайту.`,
      robot: (name) => `Дозволити моніторинг у захисті ${name}, щоб перевірки бачили сторінку.`,
      text: (name, when) => `Переглянути ${name}: ${when} на сторінці не було частини вмісту.`,
      missing: (name) => `Відновити сторінку ${name} або перенаправити її на нову адресу.`,
      denied: (name) => `Перевірити фаєрвол ${name}. Він відхиляв перевірки й міг так само не пускати відвідувачів.`,
      certificate: (name) => `Поновити HTTPS-сертифікат ${name} і ввімкнути автоматичне поновлення.`,
      domain: (name) => `Перевірити, коли закінчується термін дії домену ${name} і хто керує його DNS.`,
      other: (name, when) => `Запитати хостинг ${name}, чи не запускалися ${when} резервне копіювання або оновлення.`,
      slow: (name, answer) => `Прискорити ${name}. У середньому він відповідає за ${answer}.`,
      nothing: 'Нічого термінового. Не вимикати перевірки: спокійний період мало говорить про наступний.',
    },
  })),
  language('ru', 'Русский', 'ru-RU', (t) => ({
    minute: ['минуту', 'минуты', 'минут'], hour: ['час', 'часа', 'часов'], dayWord: ['день', 'дня', 'дней'], lessThanMinute: 'меньше минуты',
    hoursAndMinutes: (hours, minutes) => `${hours} ч ${minutes} мин`,
    moment: (day, clock) => `${day} в ${clock}`,
    written: comma, noData: 'Нет данных', ms: 'мс',
    title: 'Отчёт о сайтах', site: 'Сайт', uptime: 'Доступность', average: 'Ответ', averageAnswer: 'Среднее время ответа',
    slowest: 'Самый медленный в среднем', fastest: 'Самый быстрый в среднем',
    next: 'Что стоит сделать дальше', signature: 'Проверено в Site Checker',
    stayedUp: (total) => (total === 1 ? 'Ваш сайт работал без сбоев' : 'Все ваши сайты работали без сбоев'),
    upWhenChecked: 'Во время проверок сбоев не было',
    siteDown: (span) => `Ваш сайт не работал ${span}`,
    sitesDown: (fell, total) => (fell === total ? 'Сбои были на каждом вашем сайте' : `Сбои были на ${fell} из ${total} ваших сайтов`),
    noFailures: (checks) => `${t.count(checks, 'проверка', 'проверки', 'проверок')} и ни одной неудачной.`,
    someFailures: (checks, failures) => `${t.count(checks, 'проверка', 'проверки', 'проверок')}. ${failures === 1 ? 'Одна была неудачной, и сайт сразу восстановился.' : `Неудачных – ${t.number(failures)}, и каждый раз сайт сразу восстанавливался.`}`,
    speed: (total, slow) => (total === 1 ? (slow ? 'Но сайт отвечает медленно, это стоит исправить.' : 'Сайт также отвечал быстро.') : slow ? 'Один из сайтов отвечает медленно, это стоит исправить.' : 'Все сайты отвечали быстро.'),
    oneOutage: (began) => `Это случилось ${began}. Остальные проверки прошли хорошо.`,
    outages: (span, began) => `Всего ${span}. Самый долгий сбой начался ${began}.`,
    atNight: (when) => `${when}, ночью`,
    covered: (part) => `Проверки работали ${part} времени.`,
    times: (weekday, day, from, to) => `${weekday}, ${day}, ${from}${to ? `–${to}` : ', ещё не закончился'}`,
    inTotal: (count) => `Всего ${t.count(count, 'сбой', 'сбоя', 'сбоев')}`,
    checksIn: (checks, period) => `${t.count(checks, 'проверка', 'проверки', 'проверок')}, ${period}`,
    line: (name, span, uptime) => `${name}: не работал ${span}, доступность ${uptime}`,
    reasons: { text: 'Нет нужного текста', robot: 'Проверка на робота', status: (code) => `Статус ${code}`, timeout: (_, wait) => (wait ? `Нет ответа ${wait} с` : 'Нет ответа'), domain: 'Домен не найден', certificate: 'Проблема с сертификатом', refused: 'Соединение отклонено', dropped: 'Соединение оборвалось', redirect: 'Слишком много перенаправлений', blocked: 'Адрес не разрешён', unknown: 'Запрос не удался' },
    advice: {
      busy: (name, when, reason) => `Проверить лимиты хостинга для ${name}. Возможные причины «${reason}» – нагрузка на сервер или его обслуживание.`,
      broken: (name, when, reason) => `Посмотреть, что было в журнале ошибок ${name} ${when}. ${reason} – это ошибка самого сайта.`,
      robot: (name) => `Разрешить мониторинг в защите ${name}, чтобы проверки видели страницу.`,
      text: (name, when) => `Посмотреть ${name}: ${when} на странице не было части содержимого.`,
      missing: (name) => `Восстановить страницу ${name} или перенаправить её на новый адрес.`,
      denied: (name) => `Проверить файрвол ${name}. Он отклонял проверки и мог так же не пускать посетителей.`,
      certificate: (name) => `Обновить HTTPS-сертификат ${name} и включить автоматическое продление.`,
      domain: (name) => `Проверить, когда истекает срок домена ${name} и кто управляет его DNS.`,
      other: (name, when) => `Спросить хостинг ${name}, не запускались ли ${when} резервное копирование или обновление.`,
      slow: (name, answer) => `Ускорить ${name}. В среднем он отвечает за ${answer}.`,
      nothing: 'Ничего срочного. Не выключать проверки: спокойный период мало говорит о следующем.',
    },
  })),
  language('de', 'Deutsch', 'de-DE', (t) => ({
    minute: ['Minute', 'Minuten'], hour: ['Stunde', 'Stunden'], dayWord: ['Tag', 'Tage'], lessThanMinute: 'weniger als eine Minute',
    hoursAndMinutes: (hours, minutes) => `${hours} Std. ${minutes} Min.`,
    moment: (day, clock) => `am ${day} um ${clock} Uhr`,
    written: (value) => comma(value).replace('%', '\u00a0%'), noData: 'Keine Daten', ms: 'ms',
    title: 'Website-Bericht', site: 'Website', uptime: 'Verfügbarkeit', average: 'Antwortzeit', averageAnswer: 'Durchschnittliche Antwortzeit',
    slowest: 'Im Schnitt am langsamsten', fastest: 'Im Schnitt am schnellsten',
    next: 'Was ich als Nächstes tun würde', signature: 'Geprüft mit Site Checker',
    stayedUp: (total) => (total === 1 ? 'Ihre Website war durchgehend erreichbar' : 'Alle Ihre Websites waren durchgehend erreichbar'),
    upWhenChecked: 'Bei den Prüfungen gab es keine Ausfälle',
    siteDown: (span) => `Ihre Website war ${span} nicht erreichbar`,
    sitesDown: (fell, total) => (fell === total ? 'Jede Ihrer Websites ist ausgefallen' : fell === 1 ? `Eine Ihrer ${total} Websites ist ausgefallen` : `${fell} Ihrer ${total} Websites sind ausgefallen`),
    noFailures: (checks) => `${t.count(checks, 'Prüfung', 'Prüfungen')} und kein einziger Fehler.`,
    someFailures: (checks, failures) => `${t.count(checks, 'Prüfung', 'Prüfungen')}. ${failures === 1 ? 'Eine schlug fehl, danach war die Website sofort wieder da.' : `${t.number(failures)} schlugen fehl, und jedes Mal war die Website sofort wieder da.`}`,
    speed: (total, slow) => (total === 1 ? (slow ? 'Die Website antwortet aber langsam, das sollte man beheben.' : 'Die Website hat auch schnell geantwortet.') : slow ? 'Eine der Websites antwortet langsam, das sollte man beheben.' : 'Alle Websites haben auch schnell geantwortet.'),
    oneOutage: (began) => `Das war ${began}. Die anderen Prüfungen waren in Ordnung.`,
    outages: (span, began) => `Insgesamt ${span}. Der längste Ausfall begann ${began}.`,
    atNight: (when) => `${when}, in der Nacht`,
    covered: (part) => `Die Prüfungen liefen ${part} der Zeit.`,
    times: (weekday, day, from, to) => `${weekday}, ${day}, ${from}${to ? `–${to}` : ''} Uhr${to ? '' : ', dauert noch an'}`,
    inTotal: (count) => `Insgesamt ${t.count(count, 'Ausfall', 'Ausfälle')}`,
    checksIn: (checks, period) => `${t.count(checks, 'Prüfung', 'Prüfungen')}, ${period}.`,
    line: (name, span, uptime) => `${name}: ${span} nicht erreichbar, Verfügbarkeit ${uptime}`,
    reasons: { text: 'Text fehlt', robot: 'Roboterprüfung', status: (code) => `Status ${code}`, timeout: (_, wait) => (wait ? `Keine Antwort in ${wait} s` : 'Keine Antwort'), domain: 'Domain nicht gefunden', certificate: 'Zertifikatsproblem', refused: 'Verbindung abgelehnt', dropped: 'Verbindung abgebrochen', redirect: 'Zu viele Weiterleitungen', blocked: 'Adresse nicht erlaubt', unknown: 'Anfrage fehlgeschlagen' },
    advice: {
      busy: (name, when, reason) => `Die Hosting-Limits von ${name} prüfen. Mögliche Ursachen für „${reason}“ sind eine hohe Serverlast oder Wartungsarbeiten.`,
      broken: (name, when, reason) => `Im Fehlerprotokoll von ${name} nachsehen, was ${when} passiert ist. ${reason} ist ein Fehler der Website selbst.`,
      robot: (name) => `Die Überwachung im Schutz von ${name} zulassen, damit die Prüfungen die Seite sehen.`,
      text: (name, when) => `${name} ansehen: ${when} fehlte ein Teil der Seite.`,
      missing: (name) => `Die Seite ${name} wiederherstellen oder auf eine neue Adresse weiterleiten.`,
      denied: (name) => `Die Firewall von ${name} prüfen. Sie hat die Prüfungen abgewiesen und könnte auch Besucher abweisen.`,
      certificate: (name) => `Das HTTPS-Zertifikat von ${name} erneuern und die automatische Erneuerung einschalten.`,
      domain: (name) => `Prüfen, wann die Domain ${name} abläuft und wer ihr DNS verwaltet.`,
      other: (name, when) => `Den Hoster von ${name} fragen, ob ${when} ein Backup oder ein Update lief.`,
      slow: (name, answer) => `${name} beschleunigen. Die Antwort dauert im Schnitt ${answer}.`,
      nothing: 'Nichts Dringendes. Die Prüfungen weiterlaufen lassen: Ein ruhiger Zeitraum sagt wenig über den nächsten.',
    },
  })),
  language('pl', 'Polski', 'pl-PL', (t) => ({
    minute: ['minutę', 'minuty', 'minut'], hour: ['godzinę', 'godziny', 'godzin'], dayWord: ['dzień', 'dni', 'dni'], lessThanMinute: 'mniej niż minutę',
    hoursAndMinutes: (hours, minutes) => `${hours} godz. ${minutes} min`,
    moment: (day, clock) => `${day} o ${clock}`,
    written: comma, noData: 'Brak danych', ms: 'ms',
    title: 'Raport o stronach', site: 'Strona', uptime: 'Dostępność', average: 'Odpowiedź', averageAnswer: 'Średni czas odpowiedzi',
    slowest: 'Średnio najwolniejsza', fastest: 'Średnio najszybsza',
    next: 'Co warto zrobić dalej', signature: 'Sprawdzono w Site Checker',
    stayedUp: (total) => (total === 1 ? 'Państwa strona działała bez awarii' : 'Wszystkie Państwa strony działały bez awarii'),
    upWhenChecked: 'Podczas kontroli nie było awarii',
    siteDown: (span) => `Strona nie działała przez ${span}`,
    sitesDown: (fell, total) => (fell === total ? 'Każda z Państwa stron miała awarię' : fell === 1 ? `Jedna z ${total} Państwa stron miała awarię` : `Awarie wystąpiły na ${fell} z ${total} Państwa stron`),
    noFailures: (checks) => `${t.count(checks, 'kontrola', 'kontrole', 'kontroli')}, ani jednej nieudanej.`,
    someFailures: (checks, failures) => `${t.count(checks, 'kontrola', 'kontrole', 'kontroli')}. ${failures === 1 ? 'Jedna była nieudana, a strona od razu znów działała.' : `Nieudanych: ${t.number(failures)}, a strona za każdym razem od razu znów działała.`}`,
    speed: (total, slow) => (total === 1 ? (slow ? 'Strona odpowiada jednak wolno, warto to poprawić.' : 'Do tego strona odpowiadała szybko.') : slow ? 'Jedna ze stron odpowiada wolno, warto to poprawić.' : 'Do tego wszystkie strony odpowiadały szybko.'),
    oneOutage: (began) => `Stało się to ${began}. Pozostałe kontrole przebiegły dobrze.`,
    outages: (span, began) => `Łącznie ${span}. Najdłuższa awaria zaczęła się ${began}.`,
    atNight: (when) => `${when}, w nocy`,
    covered: (part) => `Kontrole działały przez ${part} czasu.`,
    times: (weekday, day, from, to) => `${weekday}, ${day}, ${from}${to ? `–${to}` : ', jeszcze trwa'}`,
    inTotal: (count) => `Łącznie ${t.count(count, 'awaria', 'awarie', 'awarii')}`,
    checksIn: (checks, period) => `${t.count(checks, 'kontrola', 'kontrole', 'kontroli')}, ${period}.`,
    line: (name, span, uptime) => `${name}: brak działania przez ${span}, dostępność ${uptime}`,
    reasons: { text: 'Brak szukanego tekstu', robot: 'Weryfikacja antybotowa', status: (code) => `Status ${code}`, timeout: (_, wait) => (wait ? `Brak odpowiedzi przez ${wait} s` : 'Brak odpowiedzi'), domain: 'Nie znaleziono domeny', certificate: 'Problem z certyfikatem', refused: 'Połączenie odrzucone', dropped: 'Połączenie przerwane', redirect: 'Zbyt wiele przekierowań', blocked: 'Adres niedozwolony', unknown: 'Zapytanie nie powiodło się' },
    advice: {
      busy: (name, when, reason) => `Sprawdzić limity hostingu dla ${name}. Możliwe przyczyny „${reason}” to obciążenie serwera albo prace serwisowe.`,
      broken: (name, when, reason) => `Sprawdzić, co było w dzienniku błędów ${name} ${when}. ${reason} to błąd samej strony.`,
      robot: (name) => `Zezwolić na monitoring w zabezpieczeniach ${name}, żeby kontrole widziały stronę.`,
      text: (name, when) => `Obejrzeć ${name}: ${when} na stronie brakowało części treści.`,
      missing: (name) => `Przywrócić stronę ${name} albo przekierować ją na nowy adres.`,
      denied: (name) => `Sprawdzić zaporę ${name}. Odrzucała kontrole i mogła tak samo nie wpuszczać odwiedzających.`,
      certificate: (name) => `Odnowić certyfikat HTTPS dla ${name} i włączyć automatyczne odnawianie.`,
      domain: (name) => `Sprawdzić, kiedy wygasa domena ${name} i kto zarządza jej DNS.`,
      other: (name, when) => `Zapytać hosting ${name}, czy ${when} nie uruchomiono kopii zapasowej albo aktualizacji.`,
      slow: (name, answer) => `Przyspieszyć ${name}. Odpowiedź trwa średnio ${answer}.`,
      nothing: 'Nic pilnego. Nie wyłączać kontroli: spokojny okres niewiele mówi o następnym.',
    },
  })),
];

// How the panel itself calls them.
export const LANGUAGE_NAMES = { en: 'English', uk: 'Ukrainian', ru: 'Russian', de: 'German', pl: 'Polish' };

export const languageOf = (code) => LANGUAGES.find((language) => language.code === code);

// The language that the client is likely to read: the one chosen for the site,
// the last one chosen for any site, or the one of this browser.
export function likelyLanguage(...chosen) {
  const own = (navigator.languages || []).map((locale) => locale.slice(0, 2).toLowerCase());
  return [...chosen, memory.get('language'), ...own].map(languageOf).find(Boolean) || LANGUAGES[0];
}

export const languageChoice = (chosen, choose) => h('fieldset', { class: 'field' }, h('legend', {}, 'Language of the client'),
  h('div', { class: 'choices is-languages' }, LANGUAGES.map(({ code, name }) => h('label', { class: 'choice', key: code },
    h('input', { type: 'radio', name: 'language', checked: chosen === code, onChange: () => { memory.set('language', code); choose(code); } }), h('span', { lang: code }, name)))));

// The reason of an outage in the words of the client.
export function reasonIn(language, reason) {
  const { reasons } = language;
  if (reason.status) return reasons.status(reason.status);
  const text = reasons[reason.kind] ?? reasons.unknown;
  return typeof text === 'function' ? text(null, reason.wait) : text;
}
