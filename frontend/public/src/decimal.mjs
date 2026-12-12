const numeric = /^(-?)(0|[1-9]\d*)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/;

export class Decimal {
    constructor(text) {
        if (typeof text !== 'string' || !numeric.test(text)) {
            throw new Error('Enter a decimal number, for example 0.1 or -2.');
        }
        this.text = text;
        Object.freeze(this);
    }

    toString() {
        return this.text;
    }
}

function parts(text) {
    const [, sign, whole, fraction = '', exponent = '0'] = numeric.exec(text);
    const digits = (whole + fraction).replace(/^0+/, '');
    return {
        sign: digits ? (sign ? -1 : 1) : 0,
        magnitude: BigInt(exponent) + BigInt(digits.length - fraction.length),
        digits: digits.replace(/0+$/, ''),
    };
}

export function compare(left, right) {
    const a = parts(String(left));
    const b = parts(String(right));
    if (a.sign !== b.sign) return a.sign - b.sign;
    if (!a.sign) return 0;
    if (a.magnitude !== b.magnitude) return a.sign * (a.magnitude > b.magnitude ? 1 : -1);
    if (a.digits === b.digits) return 0;
    return a.sign * (a.digits > b.digits ? 1 : -1);
}

export function decode(text) {
    const tokens = /"(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;
    return JSON.parse(text.replace(tokens, token => token.startsWith('"') ? token : JSON.stringify(token)));
}

export function encode(value) {
    if (value instanceof Decimal) return value.text;
    if (Array.isArray(value)) return '[' + value.map(encode).join(',') + ']';
    if (value && typeof value === 'object') {
        return '{' + Object.entries(value).map(([k, v]) => JSON.stringify(k) + ':' + encode(v)).join(',') + '}';
    }
    return JSON.stringify(value);
}
