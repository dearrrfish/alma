#!/usr/bin/env python3
"""Small reports only. Never run the host's Go or Vitest suites."""
from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
import json
import os
import tempfile
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

import compare


INPUTS = 'node_modules/typescript/lib/lib.es5.d.ts\nshared/a.json\nelectron/a.ts\n'
ERROR = 'electron/a.ts(1,2): error TS2322: wrong type\n  details\n'


def go_report(test='TestA', action='fail', text='assertion'):
    events = [{'Action': 'start'}, {'Action': 'run', 'Test': test},
              {'Action': 'output', 'Test': test, 'Output': text},
              {'Action': action, 'Test': test}, {'Action': action}]
    return '\n'.join(json.dumps(dict(event, Package='pkg')) for event in events)


def report(test='suite A', failed=True):
    status = 'failed' if failed else 'passed'
    return dict(numTotalTests=1, numPassedTests=int(not failed), numFailedTests=int(failed),
                numFailedTestSuites=int(failed), success=not failed,
                testResults=[dict(name='/repo/a.test.ts', message='', status=status, assertionResults=[
                    dict(fullName=test, status=status, failureMessages=['assertion'] if failed else [])])])


class Comparison(unittest.TestCase):
    def test_versions(self):
        base = dict(version='0.4.1', packageManager='pnpm@10.14.0')
        self.assertEqual(compare.same_version(base, base), '10.14.0')
        for change in [dict(version='0.4.2'), dict(packageManager='pnpm@10.14.1')]:
            with self.assertRaises(ValueError):
                compare.same_version(base, dict(base, **change))
        with self.assertRaises(ValueError):
            compare.same_version(dict(base, version=''), dict(base, version=''))

    def test_typecheck(self):
        old = compare.typescript(2, ERROR + INPUTS)
        moved = compare.typescript(1, ERROR.replace('1,2', '50,4') + INPUTS)
        self.assertEqual(old, moved)
        self.assertFalse(compare.typescript(0, INPUTS))
        self.assertEqual(sum((compare.typescript(2, ERROR * 2 + INPUTS) - old).values()), 1)
        for change in ('details', 'TS2322', 'electron/a.ts'):
            self.assertTrue(compare.typescript(2, ERROR.replace(change, 'other.ts' if '/' in change else
                            'TS1234') + INPUTS) - old)
        for code, text in [(0, ''), (1, INPUTS), (2, ERROR), (0, ERROR + INPUTS), (1, 'error TS5058: config'),
                           (137, ERROR + INPUTS), (1, ERROR + 'OOM\n' + INPUTS)]:
            with self.subTest(code=code, text=text), self.assertRaises(ValueError):
                compare.typescript(code, text)

    def test_go(self):
        self.assertFalse(compare.go_tests(0, go_report(action='pass')))
        old = compare.go_tests(1, go_report())
        self.assertEqual(old, {'pkg TestA': 1})
        self.assertTrue(compare.go_tests(1, go_report('TestB')) - old)
        for text in ['', 'FAIL', '{"Action":"build-fail"}', go_report(text='panic: test timed out'),
                     go_report(text='listen unix /long/002/peer: bind: invalid argument'),
                     go_report(text='permission denied'), go_report().rsplit('\n', 1)[0],
                     go_report(test=''), go_report(action='pass')]:
            with self.subTest(text=text), self.assertRaises((ValueError, KeyError)):
                compare.go_tests(1, text)

    def test_vitest(self):
        def parse(data, code=1, log=''):
            return compare.vitest(code, data, log, Path('/repo'))

        self.assertFalse(parse(report(failed=False), 0))
        old = parse(report())
        self.assertEqual(old, {'a.test.ts suite A': 1})
        self.assertTrue(parse(report('suite B')) - old)
        broken = report()
        broken['testResults'][0]['message'] = 'Failed to load module'
        for obj, code, log in [(broken, 1, ''), (report(), 1, 'Unhandled Rejection'),
                               (report(), 0, ''), (report(), 1, 'ECONNREFUSED'),
                               (dict(report(), numFailedTests=2), 1, ''), (dict(testResults=[]), 0, '')]:
            with self.subTest(obj=obj, log=log), self.assertRaises((ValueError, KeyError)):
                parse(obj, code, log)

    def test_full_go_temp_cleanup_on_error(self):
        with tempfile.TemporaryDirectory(dir=compare.HERE, prefix='.compare-') as folder:
            deep = Path(folder) / ('deep' * 32)
            deep.mkdir()
            with patch.object(compare, 'command', side_effect=OSError('go failed')) as command, \
                    self.assertRaisesRegex(OSError, 'go failed'):
                compare.suites(deep, dict(HOME=str(deep), TMPDIR=str(deep)))
            scratch = Path(command.call_args.args[1]['TMPDIR'])
            self.assertEqual(scratch.parent, compare.ROOT)
            self.assertFalse(scratch.exists())
            self.assertTrue(deep.exists())
            with patch.object(compare, 'ROOT', deep), patch.object(compare, 'command') as command, \
                    self.assertRaisesRegex(ValueError, 'shorter checkout'):
                compare.suites(deep, dict(HOME=str(deep)))
            command.assert_not_called()
            self.assertEqual(list(deep.iterdir()), [])

    def test_full_reports_every_new_failure(self):
        with patch.object(sys, 'argv', ['compare.py', '--full']), \
                patch.object(compare, 'snapshots', side_effect=lambda tmp: (tmp / 'base', tmp / 'work', '10.14.0')), \
                patch.object(compare, 'install'), patch.object(compare, 'command') as command, \
                redirect_stdout(StringIO()) as out:
            scratch = set()

            def fixture(cwd, env, program, *args):
                title = 'old' if 'base' in cwd.parts else 'new'
                if 'tsc' in str(program):
                    return 0, INPUTS
                if 'test' in args:
                    path = Path(env['TMPDIR'])
                    self.assertEqual(path.parent, compare.ROOT)
                    self.assertEqual(env['GOTMPDIR'], str(path))
                    self.assertEqual(path.stat().st_mode & 0o777, 0o700)
                    peer = path / 'TestDecisionDaemonStopDuringHandshake4294967295/002/peer'
                    self.assertLessEqual(len(os.fsencode(peer)), 107)
                    scratch.add(path)
                    return 1, 'go: downloading example.org/lib v1.0.0\n' + go_report('Test/' + title)
                data = report(title)
                data['testResults'][0]['name'] = str(cwd / 'a.test.ts')
                (Path(env['HOME']) / 'vitest.json').write_text(json.dumps(data))
                return 1, ''

            command.side_effect = fixture
            self.assertEqual(compare.main(), 1)
            self.assertEqual(command.call_count, 8)
            self.assertEqual(len(scratch), 2)
            self.assertFalse(any(path.exists() for path in scratch))
            for suite in ('server-go', 'desktop-native', 'vitest'):
                self.assertIn(f'{suite}: base=1 work=1 new=1 removed=1', out.getvalue())

    def test_exit_codes_and_cleanup(self):
        def snapshot(tmp):
            self.assertEqual(tmp.parent, compare.HERE)
            return tmp / 'base', tmp / 'work', '10.14.0'

        def result(text):
            return {'typecheck': compare.typescript(2, text + INPUTS)}

        for after, expected in [(result(ERROR), 0), (result(ERROR.replace('wrong', 'new')), 1),
                                (FileNotFoundError('pnpm'), 2), (subprocess.TimeoutExpired('go', 1), 2)]:
            with self.subTest(expected=expected), patch.object(sys, 'argv', ['compare.py']), \
                    patch.object(compare, 'snapshots', side_effect=snapshot) as create, \
                    patch.object(compare, 'run', side_effect=[result(ERROR), after]), \
                    redirect_stdout(StringIO()) as out, redirect_stderr(StringIO()) as err:
                self.assertEqual(compare.main(), expected)
                self.assertFalse(create.call_args.args[0].exists())
                if expected == 1:
                    self.assertIn('new=1 removed=1', out.getvalue())
                if expected == 2:
                    self.assertIn('INCOMPLETE', err.getvalue())


if __name__ == '__main__':
    unittest.main()
