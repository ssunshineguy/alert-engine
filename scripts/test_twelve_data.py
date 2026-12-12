import io
import unittest
from unittest.mock import patch

import twelve_data as seed


class SeedTest(unittest.TestCase):
    def test_stream(self):
        etf = dict(symbol='ETF1', name='A\tB\n\\.', mic_code='ARCX', type='ETF')
        data = {
            'stocks': [dict(symbol='AAPL', name='Other', mic_code='IEXG'),
                       dict(symbol='AAPL', name='Apple', mic_code='XNGS')],
            'funds': [etf], 'etfs': [etf],
            'forex_pairs': [dict(symbol='EUR/USD', currency_base='Euro', currency_quote='Dollar')],
            'technical_indicators': {'acos': dict(full_name='Arccosine', parameters={}, enable=False)},
        }
        output = io.StringIO()
        seed.generate(output, lambda key: data.get(key, []))
        sql = output.getvalue()
        self.assertIn('AAPL\tApple\tStock\n', sql)
        self.assertIn('AAPL:IEXG\tOther\tStock\n', sql)
        self.assertEqual(sql.count('ETF1'), 1)
        self.assertIn(r'A\tB\n\\.', sql)
        self.assertIn('EUR/USD\tEuro / Dollar\tForex', sql)
        self.assertIn('acos\tArccosine\t{}\tfalse', sql)
        self.assertTrue(sql.endswith('COMMIT;\n'))

    @patch('twelve_data.urlopen')
    def test_incomplete(self, request):
        request.return_value = io.BytesIO(b'{"status":"ok","result":{"count":2,"list":[{}]}}')
        with self.assertRaises(ValueError):
            seed.download('funds')


if __name__ == '__main__':
    unittest.main()
