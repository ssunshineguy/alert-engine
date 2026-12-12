import { Decimal, compare } from './decimal.mjs';

export const operators = {
    gt: '>', gte: '≥', lt: '<', lte: '≤',
    crosses_above: 'crosses above', crosses_below: 'crosses below',
};

export function describeValue(value) {
    if (value instanceof Decimal) return value.text;
    return typeof value === 'object' ? JSON.stringify(value) : String(value);
}

function operandText(operand) {
    if ('price' in operand) return 'Price';
    if ('field' in operand) return operand.field;
    if ('value' in operand) return String(operand.value);
    const { name, interval, ...params } = operand.indicator;
    const args = Object.entries(params).map(([k, v]) => k + '=' + describeValue(v));
    return name.toUpperCase() + '(' + [interval, ...args].join(', ') + ')';
}

export function describe(node) {
    if (node.news) return 'Fresh news';
    const children = node.all || node.any;
    if (!children) return [operandText(node.left), operators[node.op], operandText(node.right)].join(' ');
    if (children.length === 1) return describe(children[0]);
    return '(' + children.map(describe).join(node.all ? ' AND ' : ' OR ') + ')';
}

export function parameter(value, spec, label) {
    if (!value) {
        if (spec.required) throw new Error('Enter ' + label + '.');
        return undefined;
    }
    if (spec.type === 'boolean') return value === 'true';
    if (!['integer', 'number'].includes(spec.type)) return value;
    if (spec.type === 'integer' && !/^-?(0|[1-9]\d*)$/.test(value)) {
        throw new Error(label + ' must be a whole number.');
    }
    const decimal = new Decimal(value);
    if (spec.min != null && compare(decimal, spec.min) < 0) throw new Error(label + ' must be at least ' + spec.min + '.');
    if (spec.max != null && compare(decimal, spec.max) > 0) throw new Error(label + ' must be at most ' + spec.max + '.');
    return decimal;
}

export function canBacktest(rule) {
    function supported(node) {
        const children = node.all || node.any;
        if (children) return children.every(supported);
        if (node.news) return false;
        return [node.left, node.right].every(operand =>
            'price' in operand || 'value' in operand || 'field' in operand || operand.indicator?.interval === '1day');
    }
    return !rule.symbols.some(symbol => symbol.startsWith('EVAL:')) && supported(rule.condition);
}
