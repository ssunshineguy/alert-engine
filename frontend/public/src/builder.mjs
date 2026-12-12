import { box, button, element, field, input, select, status, failure } from './dom.mjs';
import { operators, describe, parameter } from './conditions.mjs';

function symbolPicker(api, mode, update) {
    const picker = element('details', 'picker');
    const trigger = element('summary', '', 'Choose instruments');
    const chosen = new Set();
    const search = input('Search by symbol or name');
    search.type = 'search';
    const chips = box('line');
    const results = box('choices');
    const message = status();
    const retry = button('Retry search', '', load);
    let instruments = [];
    let pending;
    let timer;

    function render() {
        chips.replaceChildren(...Array.from(chosen, symbol => {
            const chip = button(symbol + ' ×', 'chip', () => {
                chosen.delete(symbol);
                render();
                trigger.focus();
                update();
            });
            chip.setAttribute('aria-label', 'Remove ' + symbol);
            return chip;
        }));
        const matches = instruments.filter(item => !chosen.has(item.symbol));
        results.replaceChildren(...matches.map(({ symbol, name, type }) => {
            const item = button('', 'instrument', () => {
                chosen.add(symbol);
                render();
                picker.open = false;
                trigger.focus();
                update();
            });
            item.append(element('b', '', symbol), element('span', 'muted', name), element('small', '', type));
            return item;
        }));
        if (instruments.length) {
            message.textContent = matches.length
                ? 'Showing up to 30 matches. Refine your search to narrow the list.'
                : 'All displayed symbols selected. Try another search.';
        }
    }

    async function load() {
        const current = new AbortController();
        pending = current;
        retry.hidden = true;
        message.className = 'muted';
        message.textContent = 'Searching…';
        try {
            const data = await api.instruments(mode, search.value.trim(), current.signal);
            if (current.signal.aborted) return;
            instruments = data.instruments;
            if (!instruments.length) message.textContent = 'No instruments found. Try another symbol or name.';
            render();
        } catch (error) {
            if (current.signal.aborted) return;
            failure(message, error);
            retry.hidden = false;
        }
    }

    picker.append(trigger, box('stack', field('Search instruments', search), message, retry, results));
    picker.ontoggle = () => {
        pending?.abort();
        clearTimeout(timer);
        search.value = '';
        instruments = [];
        results.replaceChildren();
        if (picker.open) {
            search.focus();
            load();
        }
    };
    picker.onkeydown = event => {
        if (event.key === 'Escape') {
            event.preventDefault();
            picker.open = false;
            trigger.focus();
        }
    };
    search.oninput = () => {
        pending?.abort();
        clearTimeout(timer);
        retry.hidden = true;
        instruments = [];
        results.replaceChildren();
        message.className = 'muted';
        message.textContent = 'Searching…';
        timer = setTimeout(load, 250);
    };
    search.onkeydown = event => {
        if (event.key === 'Enter') {
            event.preventDefault();
            results.querySelector('button')?.click();
        }
    };
    return { node: box('stack', chips, picker), chosen };
}

function operand(metrics, side) {
    const choices = metrics.map(m => [m.code, m.code === 'price' ? m.name : m.code.toUpperCase() + ' · ' + m.name]);
    choices.push([':value', 'Number']);
    const kind = select(choices, side === 'Right' ? ':value' : metrics.find(m => m.code === 'price')?.code);
    const params = box('params');
    let read;
    function configure() {
        params.replaceChildren();
        const code = kind.value;
        if (code === 'price') {
            read = () => ({ price: {} });
            return;
        }
        if (code === ':value') {
            const amount = input('e.g. 100.25');
            params.append(field('Value', amount));
            read = () => ({ value: parameter(amount.value.trim(), { type: 'number', required: true }, 'a value') });
            return;
        }
        const { parameters } = metrics.find(m => m.code === code);
        const values = [];
        for (const [key, spec] of Object.entries(parameters)) {
            if (key === 'interval' || key === 'name') continue;
            const label = spec.label || key.replaceAll('_', ' ');
            const options = spec.type === 'boolean' ? ['true', 'false'] : spec.options;
            const initial = String(spec.default ?? '');
            const choices = options?.map(v => [v, v]);
            if (choices && (key !== 'output' || !options.includes(initial))) choices.unshift(['', 'Choose…']);
            const control = choices
                ? select(choices, initial)
                : input(spec.required ? 'Required' : 'Optional', initial);
            params.append(field(label, control));
            values.push(() => [key, parameter(control.value.trim(), spec, label)]);
        }
        read = () => {
            const args = Object.fromEntries(values.map(get => get()).filter(([, v]) => v !== undefined));
            return { indicator: { name: code, interval: '1day', ...args } };
        };
    }
    kind.onchange = configure;
    configure();
    return { node: box('stack', field(side + ' operand', kind), params), read: () => read() };
}

function comparison(metrics) {
    const left = operand(metrics, 'Left');
    const right = operand(metrics, 'Right');
    const operator = select(Object.entries(operators));
    const hint = element('small', 'muted');
    operator.onchange = () => {
        hint.textContent = ({
            crosses_above: 'Previous ≤, now >',
            crosses_below: 'Previous ≥, now <',
        })[operator.value] || '';
    };
    return {
        node: box('comparison', left.node, box('stack', field('Comparison', operator), hint), right.node),
        read: () => ({ left: left.read(), op: operator.value, right: right.read() }),
    };
}

function group(metrics, update) {
    const mode = select([['all', 'All conditions (AND)'], ['any', 'Any condition (OR)']]);
    const rows = box('stack');
    const children = new Set();
    function add(child) {
        const remove = button('×', 'remove', () => {
            children.delete(child);
            row.remove();
            update();
        });
        remove.setAttribute('aria-label', 'Remove condition or group');
        const row = box('row', child.node, remove);
        children.add(child);
        rows.append(row);
    }
    add(comparison(metrics));
    const actions = box('line',
        button('+ Condition', '', () => { add(comparison(metrics)); update(); }),
        button('+ Group', '', () => { add(group(metrics, update)); update(); }));
    return {
        node: box('group stack', field('Match', mode), rows, actions),
        read() {
            if (!children.size) throw new Error('Add a condition to each group or remove the empty group.');
            return { [mode.value]: Array.from(children, child => child.read()) };
        },
    };
}

export function builder(view, api, saved, cancel, busy) {
    const form = element('form', 'panel stack');
    const fields = element('fieldset', 'stack');
    const name = input('e.g. Price crosses 100');
    const mode = select([
        ['stream', 'Realtime · Every tick'],
        ['daily', 'Daily · Closed candles'],
    ]);
    const hint = element('p', 'muted');
    const editor = box('stack');
    const preview = element('div', 'summary');
    const message = status();
    const submit = element('button', 'primary', 'Save rule');
    const drafts = new Map();

    function update() {
        const draft = drafts.get(mode.value);
        if (!draft) return;
        try {
            const instruments = [...draft.symbols.chosen].join(', ');
            preview.textContent = (instruments ? instruments + ' · ' : '') + describe(draft.root.read());
        } catch (error) {
            preview.textContent = error.message;
        }
    }

    async function showMode() {
        const selected = mode.value;
        hint.textContent = selected === 'daily'
            ? 'Price is the daily close. Indicators use closed 1day candles.'
            : 'Price is the latest tick. Each new tick checks the rule.';
        message.textContent = '';
        preview.textContent = '';
        submit.disabled = true;
        if (!drafts.has(selected)) {
            const loading = status('Loading metrics…');
            editor.replaceChildren(loading);
            try {
                const { metrics } = await api.metrics(selected);
                if (loading.parentNode !== editor) return;
                if (!metrics.length) throw new Error('No metrics available for this mode.');
                const symbols = symbolPicker(api, selected, update);
                const root = group(metrics, update);
                root.node.prepend(symbols.node);
                drafts.set(selected, { symbols, root });
            } catch (error) {
                if (loading.parentNode !== editor) return;
                failure(loading, error);
                loading.after(button('Retry', '', showMode));
                return;
            }
        }
        editor.replaceChildren(drafts.get(selected).root.node);
        submit.disabled = false;
        update();
    }

    mode.onchange = showMode;
    form.oninput = form.onchange = update;
    fields.append(element('h1', '', 'New rule'), field('Rule name', name),
        field('Evaluation mode', mode), hint, element('h2', '', 'Conditions'),
        editor, element('b', '', 'Preview'), preview,
        box('line end', button('Cancel', '', cancel), submit));
    form.append(fields, message);
    form.onsubmit = async event => {
        event.preventDefault();
        if (fields.disabled || submit.disabled) return;
        const { symbols, root } = drafts.get(mode.value);
        try {
            if (!name.value.trim()) throw new Error('Enter a rule name.');
            if (!symbols.chosen.size) throw new Error('Select at least one instrument.');
            const rule = { mode: mode.value, name: name.value.trim(), symbols: [...symbols.chosen], condition: root.read() };
            fields.disabled = true;
            busy(true);
            message.className = 'muted';
            message.textContent = 'Saving rule…';
            await api.create(rule);
            saved();
        } catch (error) {
            failure(message, error);
        } finally {
            busy(false);
            fields.disabled = false;
        }
    };
    view.replaceChildren(form);
    showMode();
    name.focus();
}
