// Verify the rule editor uses the catalog's output options in the condition preview.
import assert from 'node:assert/strict';
import test from 'node:test';

import { builder } from './public/src/builder.mjs';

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
    const metric = (code, options) => ({
        code, name: code, parameters: {
            output: { type: 'select', label: 'Output', options, default: options[0] },
        },
    });
    const metrics = [
        { code: 'price', name: 'Price', parameters: {} },
        metric('macd', ['macd', 'macd_signal', 'macd_hist']),
        metric('bbands', ['upper_band', 'middle_band', 'lower_band']),
    ];
    const view = document.createElement('main');
    await builder(view, { metrics: async mode => ({ metrics: mode === 'daily' ? metrics : metrics.slice(0, 1) }) });
    const control = label => nodes.findLast(n => n.tag === 'label' && n.textContent === label).children[0];
    const mode = control('Evaluation mode');
    assert.equal(mode.value, 'stream');
    assert.deepEqual(control('Left operand').children.map(option => option.value), ['price', ':value']);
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
    for (const { code, parameters: { output } } of metrics.slice(1)) {
        left.value = code;
        left.onchange();
        const selector = control('Output');
        assert.deepEqual(selector.children.map(option => option.value), output.options);
        assert.equal(selector.value, output.default);
        selector.value = output.options[2];
        view.children[0].onchange();
        const preview = nodes.find(n => n.className === 'summary');
        assert.equal(preview.textContent, code.toUpperCase() + '(1day, output=' + selector.value + ') > 0.10000000000000001');
    }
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
