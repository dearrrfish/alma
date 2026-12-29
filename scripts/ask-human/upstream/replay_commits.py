"""只读逐提交预检。每轮把上游的改动区域映射到下一轮的父提交坐标。"""

from __future__ import annotations

from collections import defaultdict
from typing import NamedTuple


class Region(NamedTuple):
    # 从零开始的行边界；插入点的 start == end。相邻编辑也需要复核。
    start: int
    end: int
    conditional: bool = False


class Edit(NamedTuple):
    before: Region
    after: Region
    added: tuple[str, ...]


def edits(git, parent, tip, path, header):
    patch = git('diff', '--no-renames', '--no-color', '--no-ext-diff', '--no-textconv',
                '-U0', '--inter-hunk-context=0', parent, tip, '--', path)
    lines = patch.split('\n')
    changes = []
    for index, line in enumerate(lines):
        match = header.match(line)
        if match:
            old, removed, new, added = (int(n) if n else 1 for n in match.groups())
            # -a,0 / +b,0 表示第 a / b 行之后的空隙。
            start = old - int(removed > 0)
            dest = new - int(added > 0)
            # Git 在缺少末尾换行的行后另写提示，提示不计入 hunk 行数。
            cursor = index + 1 + removed
            if lines[cursor].startswith('\\ '):
                cursor += 1
            content = [text + '\n' for text in lines[cursor:cursor + added]]
            if added and lines[cursor + added].startswith('\\ '):
                content[-1] = content[-1][:-1]
            changes.append(Edit(Region(start, start + removed), Region(dest, dest + added),
                                tuple(content)))
    return changes


def advance(regions: list[Region], changes: list[Edit]) -> tuple[list[Region], set[bool]]:
    """传递未命中区域的行偏移，命中区域在新坐标中保留人工解决的不确定性。"""
    remaining = []
    risks = set()
    for region in regions:
        start, end = region.start, region.end
        touched = False
        for before, after, _ in changes:
            if before.start > region.end:
                break
            delta = (after.end - after.start) - (before.end - before.start)
            end += delta
            if before.end < region.start:
                start += delta
            else:
                risks.add(region.conditional)
                touched = True
                start = min(start, after.start)
                end = max(end, after.end)
        remaining.append(Region(start, end, region.conditional or touched))
    return remaining, risks


def linear_history(git, base, tip, label):
    chain = []
    parent = base
    for line in git.lines('rev-list', '--reverse', '--parents', f'{base}..{tip}'):
        commit, *parents = line.split()
        if parents != [parent]:
            raise ValueError(f'{label} 需要从指定基线开始的线性历史：{commit}')
        chain.append(commit)
        parent = commit
    if parent != tip:
        raise ValueError(f'{label} 未从指定基线开始')
    return chain


def changed(git, parent, commit):
    return set(git('diff', '--name-only', '--no-renames', '-z', parent, commit).split('\0')[:-1])


def analyze(git, base, local, upstream, resolved, header):
    commits = linear_history(git, base, local, '--local')
    calibrated = []
    if resolved is not None:
        calibrated = linear_history(git, upstream, resolved, '--resolved-ref')
        if len(calibrated) != len(commits):
            raise ValueError('--resolved-ref 与本地提交数不一致，无法逐轮对应')

    upstream_paths = changed(git, base, upstream)
    regions = {}
    rounds = []
    occurrences = defaultdict(list)
    parent = base
    actual_parent = upstream
    for number, commit in enumerate(commits, 1):
        paths = changed(git, parent, commit)
        actual_paths = changed(git, parent, actual_parent) if calibrated else set()
        files, conditional, observed = [], [], []
        for path in sorted(paths & (upstream_paths | actual_paths)):
            mine = edits(git, parent, commit, path, header)
            if path not in regions:
                theirs = edits(git, base, upstream, path, header) if path in upstream_paths else []
                regions[path] = [edit.before for edit in theirs if edit not in mine]
            if path in actual_paths:
                actual = edits(git, parent, actual_parent, path, header)
                _, hits = advance([edit.before for edit in actual if edit not in mine], mine)
                if hits:
                    observed.append(path)
            regions[path], risks = advance(regions[path], mine)
            if risks:
                files.append(path)
                occurrences[path].append(number)
                if True in risks:
                    conditional.append(path)
        row = {'round': number, 'commit': commit, 'count': len(files), 'files': files,
               'conditional': conditional}
        if calibrated:
            actual_parent = calibrated[number - 1]
            row['resolved_commit'] = actual_parent
            row['calibrated_files'] = observed
        rounds.append(row)
        parent = commit

    repeated = {path: nums for path, nums in sorted(occurrences.items()) if len(nums) > 1}
    limitations = ['行区间估算可能误报或漏报，不覆盖二进制、重命名或语义冲突。',
                   '后续同一区域的风险取决于前轮人工解决，无法保证再次冲突。']
    if calibrated:
        limitations.append('校准按提交顺序配对，仅核对已解决父树上的重叠，无法还原冲突日志。')
    return {'rounds': rounds, 'repeated_files': repeated,
            'suggestions': [{'path': path, 'rounds': nums, 'action': '考虑合并这些提交中的相关改动'}
                            for path, nums in repeated.items()],
            'limitations': limitations}


def render(replay, width):
    out = ['逐提交重放（只读预测）']
    for row in replay['rounds']:
        out.append(f"第 {row['round']} 轮  {row['commit'][:12]}  预测 {row['count']} 个文件"
                   f"（含条件性风险 {len(row['conditional'])} 个）")
        for path in row['files'][:width]:
            mark = '条件性风险，取决于前轮人工解决' if path in row['conditional'] else '预测重叠'
            out.append(f'  {path}  {mark}')
        if row['count'] > width:
            out.append(f"  … 另有 {row['count'] - width} 个")
        if 'resolved_commit' in row:
            paths = row['calibrated_files']
            out.append(f"  校准 {row['resolved_commit'][:12]}  重叠 {len(paths)} 个  " + '，'.join(paths[:width]))
    out.append(f"重复文件 {len(replay['repeated_files'])} 个，建议合并项 {len(replay['suggestions'])} 个")
    for item in replay['suggestions'][:width]:
        out.append(f"  {item['path']}  第 {', '.join(map(str, item['rounds']))} 轮，{item['action']}")
    out.extend('局限  ' + note for note in replay['limitations'])
    return out
