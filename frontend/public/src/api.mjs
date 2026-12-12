import { decode, encode } from './decimal.mjs';

function segment(id) {
    if (!id || id === '.' || id === '..') throw new Error('Choose a valid identifier.');
    return encodeURIComponent(id);
}

async function request(path, signal, method = 'GET', body) {
    let response;
    try {
        response = await fetch(path, {
            method, signal, credentials: 'omit', redirect: 'error',
            headers: body ? { 'Content-Type': 'application/json' } : {},
            body: body && encode(body),
        });
    } catch (error) {
        if (signal.aborted) throw error;
        throw new Error('Unable to reach the frontend server. Check your connection.');
    }
    if (response.status === 204) return;
    let data;
    try {
        data = decode(await response.text());
    } catch {
        throw new Error('Unreadable API response (HTTP ' + response.status + ').');
    }
    if (!response.ok) throw new Error(data.error || data.detail || 'Request failed (HTTP ' + response.status + ').');
    return data;
}

export function login(login, signal) {
    segment(login);
    return request('/login', signal, 'POST', { login });
}

export function client(user, signal) {
    const base = '/users/' + segment(user);
    const rules = base + '/rules';
    return {
        instruments: (mode, q, searchSignal) => {
            const query = new URLSearchParams({ mode, limit: '30' });
            if (q) query.set('q', q);
            return request('/instruments?' + query, AbortSignal.any([signal, searchSignal]));
        },
        metrics: mode => request('/metrics?' + new URLSearchParams({ mode }), signal),
        rules: () => request(rules, signal),
        create: rule => request(rules, signal, 'POST', rule),
        remove: id => request(rules + '/' + segment(id), signal, 'DELETE'),
        backtest: (id, days) => request(rules + '/' + segment(id) + '/backtest?' + new URLSearchParams({ days }), signal),
        alerts: since => request(base + '/alerts?' + new URLSearchParams({ since }), signal),
    };
}
