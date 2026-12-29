#!/usr/bin/env python3
"""ask_human 上游同步预检：只读、可重复，只看提交。

报告共同基线、两侧版本、提交数、文件重合、冲突预测、被上游改动的敏感接入点
和工作区未提交状态。

只读约定：
- 只调用 git 的读取类子命令（rev-parse / merge-base / rev-list / diff / show / status）。
- 不执行 fetch、rebase、merge、checkout、reset、commit，不写工作区、索引和对象库。
- 所有 git 调用都带 --no-optional-locks 且设置 GIT_OPTIONAL_LOCKS=0，避免顺带刷新索引。
- 不创建、不修改任何仓库外文件，不使用临时文件；同一 refs 下输出完全一致。

只看提交：文件重合与冲突预测都基于 merge-base..ref 之间的提交内容。工作区的未提交
改动和未跟踪文件只单独报告，不参与任何计算。
"""

from __future__ import annotations

import argparse
import fnmatch
import json
import os
from pathlib import Path
import re
import subprocess
import sys

if __name__ == '__main__':
    sys.dont_write_bytecode = True

import replay_commits

HERE = Path(__file__).resolve().parent
DEFAULT_REPO = HERE.parents[2]
SENSITIVE_FILE = HERE / 'sensitive-paths.json'
HUNK_HEADER = re.compile(r'^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@')
GO_DIRECTIVE = re.compile(r'^go\s+(\S+)\s*$', re.M)

EXIT_OK = 0
EXIT_ATTENTION = 1
EXIT_ERROR = 2


class PreflightError(Exception):
    """参数、仓库或引用问题。调用方按退出码 2 处理。"""


class Git:
    """只读的 git 包装。任何非零退出都转成 PreflightError。"""

    def __init__(self, repo: Path) -> None:
        self.repo = repo
        env = dict(os.environ)
        env.update(GIT_OPTIONAL_LOCKS='0', GIT_TERMINAL_PROMPT='0', GIT_NO_LAZY_FETCH='1',
                   GIT_LITERAL_PATHSPECS='1',
                   GIT_PAGER='cat', GIT_ASKPASS='true', LC_ALL='C')
        self.env = env

    def __call__(self, *args: str) -> str:
        proc = subprocess.run(
            ['git', '--no-optional-locks', '-C', str(self.repo),
             '-c', 'core.quotepath=false', '-c', 'core.fsmonitor=false', *args],
            capture_output=True, text=True, env=self.env)
        if proc.returncode != 0:
            detail = (proc.stderr or proc.stdout).strip().splitlines()
            raise PreflightError(
                f"git {' '.join(args)} 失败：{detail[-1] if detail else '无输出'}")
        return proc.stdout

    def lines(self, *args: str) -> list[str]:
        return [line for line in self(*args).splitlines() if line]

    def commit(self, ref: str) -> str:
        try:
            return self('rev-parse', '--verify', '--quiet', '--end-of-options', f'{ref}^{{commit}}').strip()
        except PreflightError:
            raise PreflightError(f'无法解析提交：{ref}') from None

    def exists(self, commit: str, path: str) -> bool:
        try:
            self('cat-file', '-e', f'{commit}:{path}')
        except PreflightError:
            return False
        return True


def resolve_ref(git: Git, name: str, label: str) -> dict:
    if not name or not name.strip():
        raise PreflightError(f'{label} 的 ref 不能为空')
    commit = git.commit(name)
    stamp = git('show', '-s', '--format=%cI', commit).strip()
    return {'ref': name, 'commit': commit, 'date': stamp}


def merge_base(git: Git, left: str, right: str) -> str:
    try:
        out = git('merge-base', left, right).strip()
    except PreflightError:
        raise PreflightError(
            f'{left} 与 {right} 没有共同基线（无关历史或浅克隆）') from None
    if not out:
        raise PreflightError(f'{left} 与 {right} 没有共同基线（无关历史或浅克隆）')
    return out.splitlines()[0]


def read_version(git: Git, commit: str) -> str:
    try:
        text = git('show', f'{commit}:package.json')
        value = json.loads(text).get('version')
    except (PreflightError, ValueError):
        return '未知'
    return value if isinstance(value, str) and value else '未知'


def read_go_version(git: Git, commit: str) -> str:
    try:
        text = git('show', f'{commit}:server-go/go.mod')
    except PreflightError:
        return '未知'
    found = GO_DIRECTIVE.search(text)
    return found.group(1) if found else '未知'


def changed_files(git: Git, base: str, commit: str) -> list[str]:
    return sorted(set(git.lines('diff', '--no-renames', '--name-only', base, commit)))


def parse_hunks(text: str) -> list[tuple[int, int]]:
    """把 -U0 diff 的 hunk 头解析成 base 侧的行区间（含端点）。

    -a,0 表示在第 a 行之后纯插入，按 (a, a+1) 记为紧邻区间，
    与 git 对相邻改动判定冲突的行为保持一致。
    """
    spans: list[tuple[int, int]] = []
    for line in text.splitlines():
        found = HUNK_HEADER.match(line)
        if not found:
            continue
        start = int(found.group(1))
        count = int(found.group(2) or 1)
        spans.append((start, start + count - 1) if count else (start, start + 1))
    return spans


def hunks(git: Git, base: str, commit: str, path: str) -> list[tuple[int, int]]:
    """返回该文件在 base..commit 之间的改动行区间。"""
    text = git('diff', '--no-renames', '--no-color', '-U0', base, commit, '--', path)
    return parse_hunks(text)


def overlaps(left: list[tuple[int, int]], right: list[tuple[int, int]]) -> bool:
    return any(a1 <= b2 and b1 <= a2 for a1, a2 in left for b1, b2 in right)


def predict_conflicts(git: Git, base: str, local: str, upstream: str,
                      shared: list[str]) -> list[str]:
    """只在两侧都改过的文件上做行区间相交判断，不写入任何对象。"""
    hits = []
    for path in shared:
        mine = hunks(git, base, local, path)
        theirs = hunks(git, base, upstream, path)
        if overlaps(mine, theirs):
            hits.append(path)
    return hits


def parse_sensitive(text: str) -> list[dict]:
    try:
        data = json.loads(text)
    except ValueError as err:
        raise PreflightError(f'敏感接入点清单不是合法 JSON：{err}') from None
    if not isinstance(data, dict):
        raise PreflightError('敏感接入点清单必须是 JSON 对象')
    entries = data.get('entries')
    if not isinstance(entries, list) or not entries:
        raise PreflightError('敏感接入点清单缺少 entries')
    for entry in entries:
        if not isinstance(entry, dict) or not entry.get('pattern'):
            raise PreflightError('敏感接入点清单存在缺少 pattern 的条目')
    return entries


def load_sensitive(path: Path) -> list[dict]:
    try:
        text = path.read_text(encoding='utf-8')
    except OSError as err:
        raise PreflightError(f'无法读取敏感接入点清单 {path}：{err.strerror}') from None
    return parse_sensitive(text)


def sensitive_hits(entries: list[dict], upstream_files: list[str],
                   local_files: list[str]) -> list[dict]:
    """上游改动命中的接入点；both 表示两侧都改过。两侧都改的排在前面。"""
    mine = set(local_files)
    hits = []
    for path in upstream_files:
        for entry in entries:
            if fnmatch.fnmatchcase(path, entry['pattern']):
                hits.append({'path': path, 'area': entry.get('area', ''),
                             'reason': entry.get('reason', ''),
                             'both': path in mine})
                break
    return sorted(hits, key=lambda hit: (not hit['both'], hit['path']))


def uncommitted(git: Git) -> list[str]:
    return git.lines('status', '--short', '--untracked-files=all')


def build_report(git: Git, local_ref: str, upstream_ref: str,
                 sensitive: list[dict]) -> dict:
    local = resolve_ref(git, local_ref, '本地')
    upstream = resolve_ref(git, upstream_ref, '上游')
    base_commit = merge_base(git, local['commit'], upstream['commit'])
    base = {'commit': base_commit,
            'date': git('show', '-s', '--format=%cI', base_commit).strip()}

    local_files = changed_files(git, base_commit, local['commit'])
    upstream_files = changed_files(git, base_commit, upstream['commit'])
    shared = sorted(set(local_files) & set(upstream_files))
    conflicts = predict_conflicts(git, base_commit, local['commit'],
                                  upstream['commit'], shared)
    hits = sensitive_hits(sensitive, upstream_files, local_files)

    for side, info, files in (('local', local, local_files),
                              ('upstream', upstream, upstream_files)):
        info['version'] = read_version(git, info['commit'])
        info['go'] = read_go_version(git, info['commit'])
        info['commits'] = int(git('rev-list', '--count', f'{base_commit}..{info["commit"]}').strip())
        info['files'] = len(files)

    return {
        'committed_only': True,
        'base': base,
        'local': local,
        'upstream': upstream,
        'overlap': {'count': len(shared), 'files': shared},
        'conflicts': {'count': len(conflicts), 'files': conflicts},
        'sensitive': {'count': len(hits),
                      'both': sum(1 for hit in hits if hit['both']),
                      'hits': hits},
        'uncommitted': uncommitted(git),
    }


def render(report: dict, width: int) -> str:
    def short(sha: str) -> str:
        return sha[:12]

    out: list[str] = []
    out.append('ask_human 上游同步预检（只读，只看提交）')
    out.append('分析仅基于提交内容：共同基线到各 ref 的差异。')
    out.append('工作区未提交改动与未跟踪文件只单独列出，不计入重合与冲突预测。')
    out.append('')

    base = report['base']
    out.append(f"共同基线  {short(base['commit'])}  {base['date']}")
    for label, side in (('本地 ref', report['local']), ('上游 ref', report['upstream'])):
        out.append(f"{label}  {side['ref']} -> {short(side['commit'])}  {side['date']}")
    out.append('')

    local, upstream = report['local'], report['upstream']
    out.append(f"版本      本地 {local['version']} / 上游 {upstream['version']}"
               f"；Go 工具链 {local['go']} / {upstream['go']}")
    out.append(f"提交数    本地领先 {local['commits']} 个提交，上游领先 {upstream['commits']} 个提交")
    out.append(f"文件重合  {report['overlap']['count']} 个"
               f"（本地改动 {local['files']}，上游改动 {upstream['files']}）")

    conflicts = report['conflicts']
    out.append(f"冲突预测  {conflicts['count']} 个文件（两侧改动行区间相交，未执行合并）")
    for path in conflicts['files'][:width]:
        out.append(f"  ! {path}")
    if len(conflicts['files']) > width:
        out.append(f"  … 另有 {len(conflicts['files']) - width} 个")

    if 'replay' in report:
        out.extend(replay_commits.render(report['replay'], width))

    hits = report['sensitive']['hits']
    out.append(f"上游敏感  {report['sensitive']['count']} 个接入点被上游改动"
               f"（其中 {report['sensitive']['both']} 个也在本地改动中）")
    areas: dict[str, int] = {}
    for hit in hits:
        areas[hit['area']] = areas.get(hit['area'], 0) + 1
    if areas:
        out.append('  分区  ' + '，'.join(f'{name} {count}' for name, count in areas.items()))
    for hit in hits[:width]:
        mark = '（两侧都改）' if hit['both'] else ''
        out.append(f"  * {hit['path']}  [{hit['area']}]{mark}")
    if len(hits) > width:
        out.append(f"  … 另有 {len(hits) - width} 个")

    dirty = report['uncommitted']
    out.append(f"未提交    {len(dirty)} 项（仅报告，不参与以上分析）")
    for line in dirty[:width]:
        out.append(f"  {line}")
    if len(dirty) > width:
        out.append(f"  … 另有 {len(dirty) - width} 项")
    out.append('')

    if needs_attention(report):
        out.append('结论：合并或变基前需人工复核上述预测冲突与敏感接入点。')
    else:
        out.append('结论：未发现预测冲突，上游也未改动敏感接入点。')
    return '\n'.join(out)


def needs_attention(report: dict) -> bool:
    rounds = report.get('replay', {}).get('rounds', [])
    return bool(report['conflicts']['count'] or report['sensitive']['count'] or
                any(row['files'] or row.get('calibrated_files') for row in rounds))


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog='preflight.py',
        description='ask_human 上游同步只读预检：只看提交，不写仓库。')
    parser.add_argument('--local', default='HEAD',
                        help='本地 ref，默认 HEAD')
    parser.add_argument('--upstream', default='upstream/main',
                        help='上游 ref，默认 upstream/main')
    parser.add_argument('--repo', default=str(DEFAULT_REPO),
                        help='git 仓库路径，默认本脚本所在仓库')
    parser.add_argument('--sensitive', default=str(SENSITIVE_FILE),
                        help='敏感接入点清单，默认同目录 sensitive-paths.json')
    parser.add_argument('--width', type=int, default=12,
                        help='每段最多列出的条目数，默认 12')
    parser.add_argument('--json', action='store_true', help='输出机器可读 JSON')
    parser.add_argument('--replay-commits', action='store_true', help='按线性本地提交逐轮预测冲突')
    parser.add_argument('--resolved-ref', help='用上游之上已解决的等长线性历史校准逐轮预测')
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(sys.argv[1:] if argv is None else argv)
    if args.width < 0:
        print('preflight: --width 不能为负', file=sys.stderr)
        return EXIT_ERROR
    try:
        git = Git(Path(args.repo))
        git('rev-parse', '--git-dir')
        sensitive = load_sensitive(Path(args.sensitive))
        if args.resolved_ref is not None and not args.replay_commits:
            raise PreflightError('--resolved-ref 需要 --replay-commits')
        report = build_report(git, args.local, args.upstream, sensitive)
        if args.replay_commits:
            resolved = git.commit(args.resolved_ref) if args.resolved_ref is not None else None
            try:
                report['replay'] = replay_commits.analyze(
                    git, report['base']['commit'], report['local']['commit'],
                    report['upstream']['commit'], resolved, HUNK_HEADER)
            except ValueError as err:
                raise PreflightError(str(err)) from None
    except PreflightError as err:
        print(f'preflight: {err}', file=sys.stderr)
        return EXIT_ERROR
    except OSError as err:
        print(f'preflight: 无法运行 git：{err}', file=sys.stderr)
        return EXIT_ERROR

    if args.json:
        print(json.dumps(report, ensure_ascii=False, indent=2, sort_keys=True))
    else:
        print(render(report, args.width))
    return EXIT_ATTENTION if needs_attention(report) else EXIT_OK


if __name__ == '__main__':
    sys.exit(main())
