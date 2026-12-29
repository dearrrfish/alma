#!/usr/bin/env python3
"""preflight.py 的轻量测试：只用标准库，不创建临时文件，不写仓库。

运行：python3 scripts/ask-human/upstream/test_preflight.py
"""

from __future__ import annotations

import io
import json
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
import subprocess
import sys
import unittest

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
sys.path.insert(0, str(HERE))

import preflight  # noqa: E402


def run(*argv: str) -> tuple[int, str, str]:
    out, err = io.StringIO(), io.StringIO()
    with redirect_stdout(out), redirect_stderr(err):
        code = preflight.main(list(argv))
    return code, out.getvalue(), err.getvalue()


def git(*args: str) -> str:
    proc = subprocess.run(['git', '--no-optional-locks', '-C', str(REPO), *args],
                          capture_output=True, text=True, check=True)
    return proc.stdout


def have_refs() -> bool:
    """HEAD 与 upstream/main 都能解析成提交时才跑仓库级测试。"""
    for ref in ('HEAD', 'upstream/main'):
        proc = subprocess.run(
            ['git', '--no-optional-locks', '-C', str(REPO), 'rev-parse',
             '--verify', '--quiet', f'{ref}^{{commit}}'],
            capture_output=True, text=True)
        if proc.returncode != 0:
            return False
    return True


def index_mtime() -> int | None:
    """索引文件的修改时间；问 git 索引在哪，不假设 .git 是目录。

    裸仓库、链接工作区或 gitfile 里 `.git/index` 可能不存在或不在那个位置，
    取不到就返回 None，由调用方跳过这一项。
    """
    try:
        raw = git('rev-parse', '--git-path', 'index').strip()
    except subprocess.CalledProcessError:
        return None
    if not raw:
        return None
    path = Path(raw)
    if not path.is_absolute():
        path = REPO / path
    try:
        return path.stat().st_mtime_ns
    except OSError:
        return None


class ReplayTest(unittest.TestCase):
    def test_shift_and_independent_regions(self) -> None:
        from replay_commits import Edit, Region, advance

        regions = [Region(5, 6), Region(30, 31)]
        changes = [Edit(Region(1, 1), Region(1, 4), ()),
                   Edit(Region(5, 6), Region(8, 10), ())]
        regions, risks = advance(regions, changes)
        self.assertEqual(risks, {False})
        self.assertEqual(regions, [Region(8, 10, True), Region(34, 35)])
        self.assertFalse(advance(regions, [Edit(Region(20, 21), Region(20, 21), ())])[1])
        self.assertEqual(advance(regions, [Edit(Region(34, 35), Region(34, 35), ())])[1], {False})
        self.assertEqual(advance(regions, [Edit(Region(9, 10), Region(9, 9), ())])[1], {True})

    def test_different_hunks_in_one_file_and_later_revisit(self) -> None:
        from replay_commits import analyze

        patches = {
            ('base', 'up'): '@@ -3 +3 @@\n-old\n+up\n@@ -20 +20 @@\n-x\n+y\n',
            ('base', 'a'): '@@ -3 +3 @@\n-old\n+local\n',
            ('a', 'b'): '@@ -10,0 +11,2 @@\n+foo\n+bar\n',
            ('b', 'c'): '@@ -22 +22 @@\n-x\n+other\n',
            ('c', 'd'): '@@ -3 +3 @@\n-local\n+again\n',
        }

        class Reader:
            def lines(self, *args):
                return ['a base', 'b a', 'c b', 'd c']

            def __call__(self, *args):
                if '--name-only' in args:
                    return 'same.go\0'
                return patches[args[-4:-2]]

        replay = analyze(Reader(), 'base', 'd', 'up', None, preflight.HUNK_HEADER)
        self.assertEqual([row['count'] for row in replay['rounds']], [1, 0, 1, 1])
        self.assertEqual([row['conditional'] for row in replay['rounds']], [[], [], [], ['same.go']])
        self.assertEqual(replay['repeated_files'], {'same.go': [1, 3, 4]})

    def test_reject_merge_and_wrong_base_in_memory(self) -> None:
        from unittest.mock import Mock
        from replay_commits import linear_history

        reader = Mock()
        for history in (['a base', 'b a other'], ['a other']):
            reader.lines.return_value = history
            with self.assertRaisesRegex(ValueError, '线性历史'):
                linear_history(reader, 'base', 'b', '--local')

    def test_only_added_last_line_lacks_newline(self) -> None:
        from replay_commits import edits

        patch = '@@ -1 +1,2 @@\n-old\n+first\n+last\n\\ No newline at end of file\n'
        change, = edits(lambda *args: patch, 'base', 'tip', 'x', preflight.HUNK_HEADER)
        self.assertEqual(change.added, ('+first\n', '+last'))

    def test_no_newline_markers_in_replay_and_calibration(self) -> None:
        from replay_commits import analyze

        marker = '\\ No newline at end of file\n'
        removed = '@@ -1 +1 @@\n-old\n' + marker
        local = removed + '+local\n' + marker
        for upstream, expected in [(removed + '+other\n' + marker, ['x']),
                                   (removed + '+local\n', ['x']),
                                   (local, [])]:
            with self.subTest(upstream=upstream):
                class Reader:
                    def lines(self, *args):
                        return ['a base'] if args[-1] == 'base..a' else ['resolved up']

                    def __call__(self, *args):
                        if '--name-only' in args:
                            return 'x\0'
                        return local if args[-3] == 'a' else upstream

                replay = analyze(Reader(), 'base', 'a', 'up', 'resolved', preflight.HUNK_HEADER)
                row, = replay['rounds']
                self.assertEqual(row['files'], expected)
                self.assertEqual(row['calibrated_files'], expected)

    def test_no_conflict_and_default_compatibility(self) -> None:
        args = ('--local', 'HEAD', '--upstream', 'HEAD', '--json')
        code, raw, err = run(*args)
        self.assertEqual(code, 0, err)
        default = json.loads(raw)
        self.assertNotIn('replay', default)
        code, raw, err = run(*args, '--replay-commits')
        self.assertEqual(code, 0, err)
        report = json.loads(raw)
        replay = report.pop('replay')
        self.assertEqual(report, default)
        self.assertEqual(replay['rounds'], [])
        self.assertEqual(replay['repeated_files'], {})
        self.assertEqual(replay['suggestions'], [])

    def test_one_clean_round_and_unpaired_history(self) -> None:
        from unittest.mock import patch

        def read(*args):
            if args[0] == 'rev-parse':
                return args[-1].removesuffix('^{commit}')
            if args[0] == 'merge-base':
                return 'base'
            if args[0] == 'rev-list':
                if args[1] == '--count':
                    return '1' if args[-1] == 'base..tip' else '0'
                return 'tip base' if args[-1] == 'base..tip' else ''
            if args[0] == 'diff' and args[-1] == 'tip':
                return 'x\0' if '-z' in args else 'x\n'
            return ''

        with patch.object(preflight.Git, '__call__', side_effect=read):
            args = ('--local', 'tip', '--upstream', 'base', '--json')
            code, raw, err = run(*args)
            self.assertEqual(code, 0, err)
            default = json.loads(raw)
            code, raw, err = run(*args, '--replay-commits')
            self.assertEqual(code, 0, err)
            report = json.loads(raw)
            replay = report.pop('replay')
            self.assertEqual(report, default)
            self.assertEqual([row['files'] for row in replay['rounds']], [[]])
            self.assertEqual(replay['repeated_files'], {})
            self.assertEqual(replay['suggestions'], [])
            for local, resolved in [('tip', 'base'), ('base', 'tip')]:
                code, out, err = run('--local', local, '--upstream', 'base',
                                     '--replay-commits', '--resolved-ref', resolved)
                self.assertEqual(code, 2)
                self.assertEqual(out, '')
                self.assertIn('提交数不一致', err)

    def test_invalid_refs(self) -> None:
        for args in [('--resolved-ref', 'HEAD'),
                     ('--replay-commits', '--local', 'missing-preflight-local'),
                     ('--replay-commits', '--upstream', 'missing-preflight-upstream'),
                     ('--replay-commits', '--upstream', 'HEAD', '--resolved-ref', 'missing-preflight-ref')]:
            with self.subTest(args=args):
                code, out, err = run(*args)
                self.assertEqual(code, 2)
                self.assertEqual(out, '')
                self.assertIn('preflight:', err)

    def test_accepted_history(self) -> None:
        local = 'backup/ask-human-3091-20261228'
        upstream = '2fe822371'
        resolved = 'verify/ask-human-3119'
        for ref in (local, upstream, resolved):
            try:
                git('rev-parse', '--verify', '--quiet', f'{ref}^{{commit}}')
            except subprocess.CalledProcessError:
                self.skipTest(f'缺少历史引用 {ref}')

        def snapshot():
            return (git('count-objects', '-v'), index_mtime(), git('show-ref'),
                    git('status', '--short', '--untracked-files=all'))

        before = snapshot()
        args = ('--local', local, '--upstream', upstream, '--replay-commits')
        code, raw, err = run(*args, '--json')
        self.assertEqual(code, 1, err)
        self.assertEqual(run(*args, '--json')[1], raw)
        report = json.loads(raw)
        self.assertEqual(report['conflicts']['count'], 5)
        replay = report['replay']
        first, second = replay['rounds']
        tray = 'desktop-native/internal/app/menus_tray.go'
        self.assertEqual(first['files'], sorted(report['conflicts']['files'] + [tray]))
        self.assertEqual([first['count'], second['count']], [6, 1])
        self.assertEqual(first['conditional'], [])
        self.assertEqual(second['files'], [tray])
        self.assertEqual(second['conditional'], [tray])
        self.assertEqual(replay['repeated_files'], {tray: [1, 2]})
        self.assertEqual([item['path'] for item in replay['suggestions']], [tray])
        self.assertIn('人工解决', ' '.join(replay['limitations']))
        self.assertNotIn('calibrated_files', second)
        code, raw, err = run(*args, '--resolved-ref', resolved, '--json')
        self.assertEqual(code, 1, err)
        rows = json.loads(raw)['replay']['rounds']
        for row in rows:
            self.assertEqual(row['files'], row['calibrated_files'])
        self.assertEqual(rows[1]['resolved_commit'], git('rev-parse', resolved).strip())
        text = run(*args, '--resolved-ref', resolved)[1]
        for word in ('第 1 轮', '第 2 轮', '条件性风险', '重复文件', '建议合并', '局限', '校准', tray):
            self.assertIn(word, text)
        self.assertEqual(snapshot(), before)


class HunkParsingTest(unittest.TestCase):
    def test_single_line_change(self) -> None:
        self.assertEqual(preflight.parse_hunks('@@ -5 +5 @@\n-a\n+b\n'), [(5, 5)])

    def test_multi_line_range(self) -> None:
        self.assertEqual(preflight.parse_hunks('@@ -10,4 +10,5 @@\n'), [(10, 13)])

    def test_pure_insertion_is_adjacent(self) -> None:
        # -7,0 表示在第 7 行之后插入，按紧邻区间处理，与 git 的相邻改动冲突一致。
        self.assertEqual(preflight.parse_hunks('@@ -7,0 +8 @@\n+a\n'), [(7, 8)])

    def test_multiple_hunks_keep_order(self) -> None:
        text = '@@ -1,2 +1,2 @@\n@@ -30,0 +31 @@\n@@ -40 +40 @@\n'
        self.assertEqual(preflight.parse_hunks(text), [(1, 2), (30, 31), (40, 40)])

    def test_non_hunk_lines_ignored(self) -> None:
        text = 'diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -3,2 +3,2 @@\n ctx\n'
        self.assertEqual(preflight.parse_hunks(text), [(3, 4)])

    def test_empty_diff_has_no_hunks(self) -> None:
        self.assertEqual(preflight.parse_hunks(''), [])


class OverlapTest(unittest.TestCase):
    def test_disjoint_ranges(self) -> None:
        self.assertFalse(preflight.overlaps([(1, 3)], [(5, 8)]))

    def test_shared_line(self) -> None:
        self.assertTrue(preflight.overlaps([(1, 5)], [(5, 8)]))

    def test_adjacent_ranges_do_not_overlap(self) -> None:
        self.assertFalse(preflight.overlaps([(1, 4)], [(5, 8)]))

    def test_empty_side_never_conflicts(self) -> None:
        self.assertFalse(preflight.overlaps([], [(1, 99)]))

    def test_any_pair_matches(self) -> None:
        self.assertTrue(preflight.overlaps([(1, 2), (40, 44)], [(43, 50)]))


class SensitiveListTest(unittest.TestCase):
    def test_shipped_list_is_usable(self) -> None:
        entries = preflight.load_sensitive(preflight.SENSITIVE_FILE)
        self.assertGreater(len(entries), 0)
        for entry in entries:
            self.assertTrue(entry['pattern'])
            self.assertTrue(entry['area'])
            self.assertTrue(entry['reason'])

    def test_broken_json_is_rejected(self) -> None:
        with self.assertRaises(preflight.PreflightError):
            preflight.parse_sensitive('{')

    def test_missing_entries_is_rejected(self) -> None:
        with self.assertRaises(preflight.PreflightError):
            preflight.parse_sensitive('{"entries": []}')

    def test_entry_without_pattern_is_rejected(self) -> None:
        with self.assertRaises(preflight.PreflightError):
            preflight.parse_sensitive('{"entries": [{"area": "x"}]}')

    def test_glob_crosses_directories(self) -> None:
        entries = [{'pattern': 'server-go/internal/mobilerelay/*',
                    'area': 'Go 主服务', 'reason': 'r'}]
        hits = preflight.sensitive_hits(
            entries, ['server-go/internal/mobilerelay/client.go',
                      'server-go/internal/mobilerelay/sub/x.go', 'other.go'], [])
        self.assertEqual([hit['path'] for hit in hits],
                         ['server-go/internal/mobilerelay/client.go',
                          'server-go/internal/mobilerelay/sub/x.go'])

    def test_first_matching_entry_wins_and_both_is_marked(self) -> None:
        entries = [{'pattern': 'a/*', 'area': 'A', 'reason': 'r'},
                   {'pattern': 'a/b.go', 'area': 'B', 'reason': 'r'}]
        hits = preflight.sensitive_hits(entries, ['a/b.go', 'a/c.go'], ['a/b.go'])
        self.assertEqual([(hit['path'], hit['area'], hit['both']) for hit in hits],
                         [('a/b.go', 'A', True), ('a/c.go', 'A', False)])

    def test_both_entries_sort_first(self) -> None:
        entries = [{'pattern': '*', 'area': 'A', 'reason': 'r'}]
        hits = preflight.sensitive_hits(entries, ['z.go', 'b.go', 'm.go'], ['m.go'])
        self.assertEqual([hit['path'] for hit in hits], ['m.go', 'b.go', 'z.go'])

    def test_no_match_is_empty(self) -> None:
        entries = [{'pattern': 'a/*', 'area': 'A', 'reason': 'r'}]
        self.assertEqual(preflight.sensitive_hits(entries, ['b/c.go'], []), [])


class RenderTest(unittest.TestCase):
    REPORT = {
        'committed_only': True,
        'base': {'commit': '0' * 40, 'date': '2026-12-26T17:36:00+08:00'},
        'local': {'ref': 'HEAD', 'commit': '1' * 40, 'date': 'd', 'version': '0.4.3091',
                  'go': '1.26.0', 'commits': 1, 'files': 134},
        'upstream': {'ref': 'upstream/main', 'commit': '2' * 40, 'date': 'd',
                     'version': '0.4.3119', 'go': '1.26.0', 'commits': 354, 'files': 1465},
        'overlap': {'count': 1, 'files': ['a.go']},
        'conflicts': {'count': 1, 'files': ['a.go']},
        'sensitive': {'count': 1, 'both': 1,
                      'hits': [{'path': 'a.go', 'area': 'A', 'reason': 'r', 'both': True}]},
        'uncommitted': [' M x'],
    }

    def test_all_sections_present(self) -> None:
        text = preflight.render(self.REPORT, 12)
        for label in ('共同基线', '本地 ref', '上游 ref', '版本', '提交数',
                      '文件重合', '冲突预测', '上游敏感', '未提交'):
            self.assertIn(label, text, label)

    def test_declares_committed_only(self) -> None:
        self.assertIn('只看提交', preflight.render(self.REPORT, 12))

    def test_width_truncates_with_remainder(self) -> None:
        report = json.loads(json.dumps(self.REPORT))
        report['conflicts']['files'] = ['a.go', 'b.go', 'c.go']
        text = preflight.render(report, 1)
        self.assertIn('a.go', text)
        self.assertNotIn('b.go', text)
        self.assertIn('另有 2 个', text)

    def test_clean_report_has_positive_conclusion(self) -> None:
        report = json.loads(json.dumps(self.REPORT))
        report['conflicts'] = {'count': 0, 'files': []}
        report['sensitive'] = {'count': 0, 'both': 0, 'hits': []}
        self.assertIn('未发现预测冲突', preflight.render(report, 12))


class ErrorHandlingTest(unittest.TestCase):
    def test_unknown_upstream_ref(self) -> None:
        code, out, err = run('--upstream', 'no-such-ref-for-preflight')
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertIn('无法解析提交', err)
        self.assertEqual(out, '')

    def test_unknown_local_ref(self) -> None:
        code, _, err = run('--local', 'no-such-ref-for-preflight')
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertIn('无法解析提交', err)

    def test_empty_ref(self) -> None:
        code, _, err = run('--upstream', '')
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertIn('不能为空', err)

    def test_missing_repository(self) -> None:
        code, _, err = run('--repo', '/nonexistent-alma-preflight-repo')
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertTrue(err.strip())

    def test_repository_path_is_a_file(self) -> None:
        code, _, err = run('--repo', str(Path(__file__).resolve()))
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertTrue(err.strip())

    def test_missing_sensitive_file(self) -> None:
        code, _, err = run('--sensitive', '/nonexistent-alma-preflight.json')
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertIn('无法读取敏感接入点清单', err)

    def test_negative_width(self) -> None:
        code, _, err = run('--width', '-1')
        self.assertEqual(code, preflight.EXIT_ERROR)
        self.assertIn('--width', err)


@unittest.skipUnless(have_refs(), '需要 HEAD 与 upstream/main 两个本地 ref')
class LocalRepositoryTest(unittest.TestCase):
    """在真实仓库上核对只读、可重复与报告不变量。

    断言只依赖报告自身的定义，不绑定任何具体提交：仓库前进、上游换到新的
    merge-base 或工作区变脏时都应继续通过。
    """

    def test_exit_code_follows_the_report(self) -> None:
        code, out, _ = run('--json')
        report = json.loads(out)
        attention = report['conflicts']['count'] or report['sensitive']['count']
        self.assertEqual(
            code, preflight.EXIT_ATTENTION if attention else preflight.EXIT_OK)

    def test_conflicts_are_a_subset_of_overlap(self) -> None:
        _, out, _ = run('--json')
        report = json.loads(out)
        self.assertTrue(set(report['conflicts']['files']) <= set(report['overlap']['files']))

    def test_counts_match_recomputed_diff(self) -> None:
        _, out, _ = run('--json')
        report = json.loads(out)
        base = report['base']['commit']
        changed = {}
        for side in ('local', 'upstream'):
            listed = git('diff', '--no-renames', '--name-only', base,
                         report[side]['commit']).split()
            changed[side] = set(listed)
            self.assertEqual(report[side]['files'], len(changed[side]), side)
            self.assertEqual(report[side]['commits'],
                             int(git('rev-list', '--count',
                                     f'{base}..{report[side]["commit"]}').strip()), side)
        # 文件重合就是两侧提交改动集合的交集。
        self.assertEqual(set(report['overlap']['files']),
                         changed['local'] & changed['upstream'])
        self.assertEqual(report['overlap']['count'], len(report['overlap']['files']))

    def test_report_is_repeatable(self) -> None:
        first = run()[1]
        second = run()[1]
        self.assertEqual(first, second)
        self.assertEqual(run('--json')[1], run('--json')[1])

    def test_uncommitted_state_is_reported_apart(self) -> None:
        """工作区脏文件只单独列出，不参与重合与冲突的计算。

        一个文件完全可以既未提交又在两侧提交里改过，因此重合集合与脏文件集合
        允许相交；要断言的是重合只来自两侧提交，且未提交状态照实列出。
        """
        _, out, _ = run('--json')
        report = json.loads(out)
        self.assertTrue(report['committed_only'])
        self.assertEqual(
            report['uncommitted'],
            git('-c', 'core.quotepath=false', 'status', '--short',
                '--untracked-files=all').splitlines())
        base = report['base']['commit']
        local = set(git('diff', '--no-renames', '--name-only', base,
                        report['local']['commit']).split())
        upstream = set(git('diff', '--no-renames', '--name-only', base,
                           report['upstream']['commit']).split())
        self.assertEqual(set(report['overlap']['files']), local & upstream)
        self.assertTrue(set(report['conflicts']['files']) <= local & upstream)

    def test_working_tree_is_not_modified(self) -> None:
        before_objects = git('count-objects', '-v')
        before_index = index_mtime()
        before_status = git('status', '--short', '--untracked-files=all')
        run()
        run('--json')
        self.assertEqual(git('count-objects', '-v'), before_objects)
        after_index = index_mtime()
        if before_index is not None and after_index is not None:
            self.assertEqual(after_index, before_index)
        self.assertEqual(git('status', '--short', '--untracked-files=all'), before_status)

    def test_explicit_refs_are_honoured(self) -> None:
        base = json.loads(run('--json')[1])['base']['commit']
        code, out, _ = run('--local', base, '--upstream', 'upstream/main', '--json')
        report = json.loads(out)
        self.assertEqual(report['base']['commit'], base)
        self.assertEqual(report['local']['commits'], 0)
        self.assertEqual(report['overlap']['count'], 0)
        self.assertEqual(report['conflicts']['count'], 0)
        self.assertEqual(code, preflight.EXIT_ATTENTION if report['sensitive']['count'] else 0)

    def test_json_output_is_stable_and_sorted(self) -> None:
        _, out, _ = run('--json')
        report = json.loads(out)
        self.assertEqual(report['overlap']['files'], sorted(report['overlap']['files']))
        self.assertEqual(report['conflicts']['files'], sorted(report['conflicts']['files']))
        self.assertNotIn('timestamp', out)

    def test_script_runs_as_a_process(self) -> None:
        proc = subprocess.run([sys.executable, str(HERE / 'preflight.py'), '--json'],
                              capture_output=True, text=True)
        self.assertIn(proc.returncode, (preflight.EXIT_OK, preflight.EXIT_ATTENTION))
        json.loads(proc.stdout)


if __name__ == '__main__':
    unittest.main(verbosity=2)
