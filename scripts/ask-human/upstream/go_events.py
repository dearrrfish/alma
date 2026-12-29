"""Check go test -json against the requested packages and top-level -run filter."""
import json
import re
import sys
from pathlib import Path


def check(module, log, pattern, targets):
    prefix = next(line.split()[1] for line in (Path(module) / 'go.mod').read_text().splitlines()
                  if line.startswith('module '))
    packages = {prefix + '/' + target.removeprefix('./') for target in targets}
    passed = {pkg: set() for pkg in packages}
    complete = set()
    match = re.compile(pattern)
    with open(log, encoding='utf-8') as events:
        for line in events:
            # An offline file proxy can announce module copies on stderr.
            if re.fullmatch(r'go: downloading \S+ v\S+\n?', line):
                continue
            event = json.loads(line)
            action, pkg, name = event['Action'], event.get('Package'), event.get('Test')
            if action in ('fail', 'build-fail'):
                raise ValueError(f'{pkg} {name or ""} {action}')
            if action != 'pass' or pkg not in packages:
                continue
            if name is None:
                complete.add(pkg)
            elif name.startswith('Test') and '/' not in name and match.search(name):
                passed[pkg].add(name)

    for pkg, tests in sorted(passed.items()):
        print(f'{pkg}: {len(tests)} passed for -run {pattern}', *sorted(tests))
    missing = sorted(pkg for pkg in packages if not passed[pkg] or pkg not in complete)
    if missing:
        raise ValueError(f'no matching test pass or incomplete package for -run {pattern}: {", ".join(missing)}')


if __name__ == '__main__':
    try:
        check(*sys.argv[1:4], sys.argv[4:])
    except (OSError, ValueError, KeyError, TypeError, AttributeError, StopIteration) as exc:
        sys.exit(f'go test -json: {exc}')
