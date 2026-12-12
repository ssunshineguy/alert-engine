export function element(tag, classes = '', text) {
    const node = document.createElement(tag);
    if (classes) {
        node.className = classes;
    }
    if (text !== undefined) {
        node.textContent = text;
    }
    return node;
}

export function button(text, classes, onClick) {
    const node = element('button', classes, text);
    node.type = 'button';
    node.addEventListener('click', onClick);
    return node;
}

export function setOptions(select, values) {
    const selected = select.value;
    select.replaceChildren(...values.map(([value, name]) => {
        const option = element('option', '', name);
        option.value = value;
        return option;
    }));
    if (values.some(([value]) => value === selected)) {
        select.value = selected;
    }
}

export function box(classes, ...nodes) {
    const node = element('div', classes);
    node.append(...nodes);
    return node;
}

export function field(text, control) {
    const label = element('label', '', text);
    label.append(control);
    return label;
}

export function select(options, initial) {
    const control = element('select');
    setOptions(control, options);
    if (initial !== undefined) control.value = initial;
    return control;
}

export function input(placeholder, value = '') {
    const control = element('input');
    control.placeholder = placeholder;
    control.value = value;
    return control;
}

export function status(message = '') {
    const node = element('p', 'muted', message);
    node.setAttribute('role', 'status');
    return node;
}

export function failure(node, error) {
    node.className = 'error';
    node.textContent = error.message;
}
