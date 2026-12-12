// Verify the editor uses the catalog's interval and output in previews and saved rules.
import assert from 'node:assert/strict';
import test from 'node:test';

import { builder } from './public/src/builder.mjs';
import { encode } from './public/src/decimal.mjs';

function installDOM(t) {
    const nodes = [];
    globalThis.document = {
        createElement(tag) {
            const node = {
                tag, children: [],
                append(...items) { this.children.push(...items); },
                prepend(...items) { this.children.unshift(...items); },
                replaceChildren(...items) {
                    for (const child of this.children) child.parentNode = null;
                    this.children = items;
                    for (const child of items) child.parentNode = this;
                    if (tag === 'select') this.value = items[0]?.value;
                },
                setAttribute() {}, addEventListener(event, handler) { this['on' + event] = handler; }, focus() {},
            };
            nodes.push(node);
            return node;
        },
    };
    t.after(() => { delete globalThis.document; });
    return nodes;
}

test('indicator output follows the selected metric and preserves the chosen line', async t => {
    const nodes = installDOM(t);
    const metric = (code, options, intervals) => ({
        code, name: code, parameters: {
            interval: { type: 'select', label: 'Interval', options: intervals, default: intervals[0], required: true },
            output: { type: 'select', label: 'Output', options, default: options[0] },
        },
    });
    const metrics = intervals => [
        { code: 'price', name: 'Price', parameters: {} },
        metric('macd', ['macd', 'macd_signal', 'macd_hist'], intervals),
        metric('bbands', ['upper_band', 'middle_band', 'lower_band'], intervals),
    ];
    const daily = metrics(['1day']);
    const stream = metrics(['1min', '5min', '1h']);
    stream[1].parameters.fast_period = { type: 'integer', label: 'Fast period', min: '1', max: '1000', default: '12', required: true };
    const view = document.createElement('main');
    const saved = [];
    await builder(view, {
        metrics: async mode => ({ metrics: mode === 'daily' ? daily : stream }),
        instruments: async () => ({ instruments: [{ symbol: 'EUR/USD', name: 'Euro', type: 'Forex' }] }),
        create: async rule => saved.push(rule),
    }, () => {}, () => {}, () => {});
    const control = label => nodes.findLast(n => n.tag === 'label' && n.textContent === label).children[0];
    const mode = control('Evaluation mode');
    assert.equal(mode.value, 'stream');
    const streamLeft = control('Left operand');
    assert.deepEqual(streamLeft.children.map(option => option.value), ['price', 'macd', 'bbands', ':value']);
    streamLeft.value = 'macd';
    streamLeft.onchange();
    const interval = control('Interval');
    assert.deepEqual(interval.children.map(option => option.value), ['1min', '5min', '1h']);
    assert.equal(interval.value, '1min');
    interval.value = '5min';
    control('Output').value = 'macd_signal';
    control('Value').value = '0.10000000000000001';
    control('Fast period').value = '1001';
    const form = view.children[0];
    const preview = nodes.find(n => n.className === 'summary');
    form.onchange();
    assert.match(preview.textContent, /Fast period must be at most 1000/);
    control('Fast period').value = '8';
    form.onchange();
    assert.equal(preview.textContent, 'MACD(5min, output=macd_signal, fast_period=8) > 0.10000000000000001');
    control('Rule name').value = 'Momentum';
    const picker = nodes.find(n => n.tag === 'details');
    picker.open = true;
    await picker.ontoggle();
    nodes.find(n => n.className === 'instrument').onclick();
    await form.onsubmit({ preventDefault() {} });
    assert.equal(saved.length, 1);
    assert.equal(saved[0].mode, 'stream');
    assert.equal(encode(saved[0].condition.all[0].left.indicator),
        '{"name":"macd","interval":"5min","output":"macd_signal","fast_period":8}');
    mode.value = 'daily';
    await mode.onchange();
    mode.value = 'news';
    await mode.onchange();
    assert.equal(nodes.find(n => n.className === 'summary').textContent, 'Fresh news');
    mode.value = 'daily';
    await mode.onchange();
    const left = control('Left operand');
    left.value = ':field';
    left.onchange();
    const preset = control('Fundamental metric');
    assert.equal(preset.value, 'statistics.valuations_metrics.trailing_pe');
    preset.value = '';
    preset.onchange();
    control('Field path').value = 'earnings.earnings.0.surprise_prc';
    control('Value').value = '10';
    view.children[0].onchange();
    assert.equal(nodes.find(n => n.className === 'summary').textContent, 'earnings.earnings.0.surprise_prc > 10');
    control('Value').value = '0.10000000000000001';
    for (const { code, parameters: { output } } of daily.slice(1)) {
        left.value = code;
        left.onchange();
        const selector = control('Output');
        assert.deepEqual(selector.children.map(option => option.value), output.options);
        assert.equal(selector.value, output.default);
        selector.value = output.options[2];
        view.children[0].onchange();
        assert.equal(preview.textContent, code.toUpperCase() + '(1day, output=' + selector.value + ') > 0.10000000000000001');
    }
    mode.value = 'stream';
    await mode.onchange();
    assert.match(preview.textContent, /EUR\/USD · MACD\(5min, output=macd_signal, fast_period=8\)/);
});

test('news rule can be saved without seeded metrics or instruments', async t => {
    const nodes = installDOM(t);
    let request;
    const api = {
        metrics: async () => ({ metrics: [] }),
        instruments: async mode => {
            assert.equal(mode, 'news');
            return { instruments: [] };
        },
        create: async rule => { request = rule; },
    };
    const view = document.createElement('main');
    builder(view, api, () => {}, () => {}, () => {});
    const mode = nodes.find(n => n.tag === 'select');
    mode.value = 'news';
    await mode.onchange();
    nodes.find(n => n.tag === 'input').value = 'Latest releases';
    const picker = nodes.find(n => n.tag === 'details');
    picker.open = true;
    picker.ontoggle();
    nodes.find(n => n.type === 'search').value = 'aapl';
    await Promise.resolve();
    await Promise.resolve();
    nodes.find(n => n.className === 'instrument').onclick();
    await view.children[0].onsubmit({ preventDefault() {} });
    assert.deepEqual(request, { mode: 'news', name: 'Latest releases', symbols: ['AAPL'], condition: { news: {} } });
});
