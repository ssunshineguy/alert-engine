// Verify daily backtest availability and decimal handling at the browser API boundary.
import assert from 'node:assert/strict';
import test from 'node:test';

import { client } from './public/src/api.mjs';
import { canBacktest } from './public/src/conditions.mjs';

test('daily backtests accept price rules in both modes and reject incompatible subgroups', () => {
    const price = { left: { price: {} }, op: 'gt', right: { value: '100' } };
    const daily = { ...price, right: { indicator: { name: 'sma', interval: '1day' } } };
    const rule = { symbols: ['AAPL'], condition: price };
    for (const mode of ['stream', 'daily']) {
        assert.equal(canBacktest({ ...rule, mode }), true);
    }
    assert.equal(canBacktest({ ...rule, symbols: ['AAPL', 'EVAL:B'] }), false);
    assert.equal(canBacktest({ ...rule, condition: { all: [daily, price] } }), true);
    const earnings = { ...price, left: { field: 'earnings.earnings.0.eps_actual' } };
    assert.equal(canBacktest({ ...rule, condition: { all: [daily, earnings] } }), true);
    for (const node of [
        { news: {} },
        { ...price, right: { indicator: { name: 'sma', interval: '5min' } } },
    ]) {
        assert.equal(canBacktest({ ...rule, condition: { all: [price, { any: [daily, node] }] } }), false);
    }
});

test('backtest sends the selected rule and preserves dates and exact numeric tokens', async t => {
    const fetch = t.mock.method(globalThis, 'fetch', async () => new Response(
        '{"alerts":[{"symbol":"AAPL","triggered_at":"2026-12-11","values":{"price":0.10000000000000001,"sma":0}}]}',
    ));
    const api = client('first/user', new AbortController().signal);
    const { alerts } = await api.backtest('daily', '30');
    const [url, options] = fetch.mock.calls[0].arguments;
    assert.equal(url, '/users/first%2Fuser/rules/daily/backtest?days=30');
    assert.equal(options.method, 'GET');
    assert.equal(alerts[0].triggered_at, '2026-12-11');
    assert.deepEqual(alerts[0].values, { price: '0.10000000000000001', sma: '0' });
});
