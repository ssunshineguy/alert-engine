// Check that catalog requests and rule creation use the same evaluation mode.
import assert from 'node:assert/strict';
import test from 'node:test';

import { client } from './public/src/api.mjs';
import { Decimal } from './public/src/decimal.mjs';

for (const mode of ['daily', 'stream']) {
    test(mode + ' editor requests scoped catalogs and saves an explicit mode', async t => {
        const fetch = t.mock.method(globalThis, 'fetch', async () => new Response('{}'));
        const api = client('alice', new AbortController().signal);
        await api.metrics(mode);
        await api.instruments(mode, 'EUR/USD', new AbortController().signal);
        const condition = { left: { price: {} }, op: 'gt', right: { value: new Decimal('0.10000000000000001') } };
        await api.create({ name: 'threshold', mode, symbols: ['EUR/USD'], condition });
        const [metrics, instruments, create] = fetch.mock.calls.map(call => call.arguments);
        assert.equal(metrics[0], '/metrics?mode=' + mode);
        assert.equal(instruments[0], '/instruments?mode=' + mode + '&limit=30&q=EUR%2FUSD');
        assert.equal(create[0], '/users/alice/rules');
        assert.equal(create[1].method, 'POST');
        assert.equal(JSON.parse(create[1].body).mode, mode);
        assert.match(create[1].body, /"value":0\.10000000000000001/);
    });
}
