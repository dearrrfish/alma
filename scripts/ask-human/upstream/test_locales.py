import json
from pathlib import Path
import tempfile
import unittest

from check_locales import CATALOGS, REQUIRED, check


class LocaleTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(dir=Path(__file__).resolve().parent)
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for directory in CATALOGS:
            (self.root / directory).mkdir(parents=True)
        self.block = {'notificationBatch': 'New ({{count}})', 'submit': 'Submit'}
        for lang in REQUIRED:
            self.write(lang, self.block)

    def write(self, lang, block, catalogs=CATALOGS):
        for directory in catalogs:
            data = {} if block is None else {'decision': block}
            (self.root / directory / f'{lang}.json').write_text(json.dumps(data), encoding='utf-8')

    def test_translation_and_fallback(self):
        self.write('zh', dict(self.block, notificationBatch='新增 {{ count }}'))
        self.write('it', None, CATALOGS[:1])
        self.write('fr', self.block)
        self.assertEqual(check(self.root), ([], ['it']))

    def test_missing_required(self):
        self.write('ja', None)
        self.assertIn('ja missing decision', check(self.root)[0])

    def test_mirror(self):
        self.write('ru', dict(self.block, submit='Different'), CATALOGS[:1])
        self.assertIn('ru decision mirror mismatch', check(self.root)[0])

    def test_partial_new_translation(self):
        self.write('fr', {'notificationBatch': '{{count}}'})
        self.assertIn('fr decision.submit key mismatch', check(self.root)[0])

    def test_bad_values_in_both_copies(self):
        for value in ('{{other}}', '{{count}}{{count}}', 'none', '{{ count}', '  ', 1):
            with self.subTest(value=value):
                self.write('zh', dict(self.block, notificationBatch=value))
                self.assertTrue(check(self.root)[0])

    def test_missing_count_everywhere(self):
        for lang in REQUIRED:
            self.write(lang, dict(self.block, notificationBatch='New'))
        self.assertTrue(check(self.root)[0])

    def test_duplicate_key(self):
        path = self.root / CATALOGS[0] / 'en.json'
        path.write_text('{"decision":{"submit":"a","submit":"b"}}', encoding='utf-8')
        self.assertIn('duplicate', check(self.root)[0][0])


if __name__ == '__main__':
    unittest.main()
