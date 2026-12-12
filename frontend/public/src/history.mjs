import { box, button, element, field, input, status, failure } from './dom.mjs';
import { describeValue } from './conditions.mjs';

function timestamp(value) {
    return value.replace('T', ' ').replace(/Z$/, ' UTC');
}

function observations(alerts, live) {
    const list = box('records');
    for (const alert of alerts) {
        const times = live
            ? ['Detected ' + timestamp(alert.detected_at), 'Triggered ' + timestamp(alert.triggered_at)]
            : ['Candle date ' + alert.triggered_at];
        const values = alert.values.news_id
            ? [box('stack', element('strong', '', alert.values.title), element('small', 'muted', alert.values.source))]
            : Object.entries(alert.values).map(([k, v]) => element('code', '', k + ' = ' + describeValue(v)));
        const item = box('record', element('strong', '', alert.symbol),
            box('stack', ...times.map(time => element('small', 'muted', time))), box('line', ...values));
        if (live) item.append(element('small', 'muted', 'Rule ' + alert.rule_id));
        list.append(item);
    }
    return list;
}

export function history(api, rule) {
    const live = !rule;
    const filter = input('', live ? new Date(Date.now() - 86400000).toISOString().slice(0, 16) : '30');
    if (live) {
        filter.type = 'datetime-local';
        filter.step = '1';
    } else {
        filter.inputMode = 'numeric';
        filter.pattern = '[1-9][0-9]{0,2}|[1-4][0-9]{3}';
        filter.title = 'Enter 1 to 4999 trading days.';
    }
    filter.required = true;
    const form = element('form', 'line endfield');
    const run = element('button', 'primary', live ? 'Refresh' : 'Run backtest');
    form.append(field(live ? 'Detected since (UTC)' : 'Trading days per symbol', filter), run);
    const message = status();
    const results = box('');
    const panel = box('stack', form, message, results);
    let version = 0;
    filter.oninput = () => {
        version++;
        message.textContent = '';
        results.replaceChildren();
        run.disabled = false;
    };
    async function load() {
        if (run.disabled) return;
        const current = ++version;
        run.disabled = true;
        results.replaceChildren();
        message.className = 'muted';
        message.textContent = live ? 'Loading alerts…' : 'Evaluating closed daily candles…';
        try {
            const { alerts } = live
                ? await api.alerts(new Date(filter.value + 'Z').toISOString())
                : await api.backtest(rule.rule_id, filter.value);
            if (version !== current) return;
            const rows = live ? [...new Map(alerts.map(a => [a.alert_id, a])).values()].reverse() : alerts;
            message.textContent = rows.length
                ? rows.length + (rows.length === 1 ? ' firing' : ' firings') + (live ? ' · Latest first' : '')
                : 'No alerts in this window.';
            results.replaceChildren(observations(rows, live));
        } catch (error) {
            if (version === current) failure(message, error);
        } finally {
            if (version === current) run.disabled = false;
        }
    }
    form.onsubmit = event => { event.preventDefault(); load(); };
    if (live) load();
    return panel;
}
