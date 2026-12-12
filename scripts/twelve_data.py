"""Generate .local/seed.sql for psql. Run from the repository root."""

import json
from urllib.request import urlopen
from pathlib import Path
from tempfile import TemporaryDirectory

CATALOGS = {
    'stocks': 'Stock', 'funds': 'Fund', 'etfs': 'ETF', 'indices': 'Index',
    'bonds': 'Bond', 'commodities': 'Commodity', 'forex_pairs': 'Forex',
    'cryptocurrencies': 'Cryptocurrency',
}


SQL_HEADER = r"""-- On an empty migrated database, before starting writers:
-- python3 scripts/twelve_data.py
-- docker compose exec -T postgres psql -X -U migrator -d alert_engine < .local/seed.sql
\set ON_ERROR_STOP on
\encoding UTF8
BEGIN;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '2min';
SET LOCAL transaction_timeout = '5min';
LOCK TABLE alert_engine.t_instrument, alert_engine.t_metric IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT FROM alert_engine.t_instrument)
       OR EXISTS (SELECT FROM alert_engine.t_metric) THEN
        RAISE EXCEPTION 'Catalog seed requires empty instrument and metric tables';
    END IF;
END
$$;

INSERT INTO alert_engine.t_metric (code, name) VALUES
    ('price', 'Price'), ('open', 'Open'), ('high', 'High'),
    ('low', 'Low'), ('close', 'Close'), ('volume', 'Volume');

"""

SQL_FOOTER = """
SELECT (SELECT count(*) FROM alert_engine.t_instrument) AS instruments,
       count(*) AS metrics FROM alert_engine.t_metric;
COMMIT;
"""


def download(endpoint):
    with urlopen('https://api.twelvedata.com/' + endpoint, timeout=180) as response:
        doc = json.load(response)
    if doc.get('status') != 'ok':
        raise ValueError(f'{endpoint}: API error')
    if endpoint == 'technical_indicators':
        if not doc.get('data'):
            raise ValueError('Empty indicator catalog')
        return doc['data']
    result = doc.get('result', doc)
    rows = result.get('list', result.get('data'))
    if not rows or len(rows) != result['count']:
        raise ValueError(f'{endpoint}: incomplete catalog')
    return rows


def instruments(fetch):
    listings = {}
    for endpoint, default_type in CATALOGS.items():
        for row in fetch(endpoint):
            symbol = row['symbol']
            venue = row.get('mic_code') or row.get('exchange') or ''
            if endpoint == 'cryptocurrencies':
                venue = sorted(row['available_exchanges'])[0]
            name = (row.get('name') or '').strip()
            if not name and row.get('currency_base'):
                name = row['currency_base'] + ' / ' + row['currency_quote']
            value = (name or symbol, row.get('type') or default_type)
            # /funds and /etfs overlap. Never silently discard a different listing.
            if listings.setdefault((symbol, venue), value) != value:
                raise ValueError(f'Ambiguous listing: {symbol}:{venue}')

    # Keep common US tickers usable in rules. MIC distinguishes exchanges
    # sharing a name (e.g. BSE in India and Hungary).
    priority = {'XNAS': 0, 'XNGS': 0, 'XNMS': 0, 'XNCM': 0, 'XNYS': 1, 'ARCX': 2, 'XASE': 3}
    seen = set()
    for symbol, venue in sorted(listings, key=lambda k: (k[0], priority.get(k[1], 4), k[1])):
        key = symbol if symbol not in seen else f'{symbol}:{venue}'
        if key in seen:
            raise ValueError(f'Duplicate symbol: {key}')
        seen.add(key)
        yield key, *listings[symbol, venue]


def copy_row(out, *fields):
    # COPY text escapes also prevent provider text from ending the input stream.
    def escape(s):
        return s.replace('\\', '\\\\').replace('\t', '\\t').replace('\n', '\\n').replace('\r', '\\r')
    print(*(escape(s) for s in fields), sep='\t', file=out)


def generate(out, fetch):
    out.write(SQL_HEADER)
    print('COPY alert_engine.t_instrument (symbol, name, type) FROM STDIN;', file=out)
    for row in instruments(fetch):
        copy_row(out, *row)
    print(r'\.', file=out)
    print('COPY alert_engine.t_metric (code, name, parameters, is_active) FROM STDIN;', file=out)
    for code, item in sorted(fetch('technical_indicators').items()):
        copy_row(out, code, item['full_name'], json.dumps(item['parameters']), json.dumps(item['enable']))
    print(r'\.', file=out)
    out.write(SQL_FOOTER)


if __name__ == '__main__':
    target = Path('.local/seed.sql')
    target.parent.mkdir(exist_ok=True)
    with TemporaryDirectory(dir=target.parent) as tmp:
        path = Path(tmp) / 'seed.sql'
        with path.open('w', encoding='utf-8') as output:
            generate(output, download)
        path.replace(target)
    print(target)
