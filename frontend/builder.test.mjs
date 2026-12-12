// Verify the rule editor uses the catalog's output options in the condition preview.
import assert from 'node:assert/strict';
import test from 'node:test';

import { builder } from './public/src/builder.mjs';

test('indicator output follows the selected metric and preserves the chosen line', async t => {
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
                setAttribute() {}, addEventListener() {}, focus() {},
            };
            nodes.push(node);
            return node;
        },
    };
    t.after(() => { delete globalThis.document; });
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
    const left = control('Left operand');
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
