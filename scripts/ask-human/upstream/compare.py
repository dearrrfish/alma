#!/usr/bin/env python3
"""Compare a same-release merge base with the live checkout, offline."""
import argparse
from collections import Counter
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def git(*args):
    return subprocess.check_output(['git', '--no-optional-locks', *args], cwd=ROOT,
                                   env=dict(os.environ, GIT_OPTIONAL_LOCKS='0', GIT_NO_LAZY_FETCH='1'))


def snapshots(tmp):
    commit = git('merge-base', 'HEAD', 'upstream/main').decode().strip()
    base, work = tmp / 'base', tmp / 'work'
    archive = tmp / 'base.tar'
    git('archive', '--format=tar', f'--output={archive}', commit)
    with tarfile.open(archive) as source:
        source.extractall(base, filter='data')
    archive.unlink()
    # Enumerate before installing anything. Deleted tracked paths are absent on disk.
    paths = git('ls-files', '-z', '--cached', '--others', '--exclude-standard', '--', '.',
                ':(exclude,glob).ah-go-*/**',
                f':(exclude){HERE.relative_to(ROOT)}/.compare-*/**',
                f':(exclude){HERE.relative_to(ROOT)}/.verify-*/**')
    for name in set(paths.split(b'\0')) - {b''}:
        rel = Path(os.fsdecode(name))
        src = ROOT / rel
        if not src.exists() and not src.is_symlink():
            continue
        require(src.is_file() and src.resolve().is_relative_to(ROOT), f'unsupported source: {rel}')
        dst = work / rel
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(src, dst, follow_symlinks=False)
    for tree in (base, work):
        for link in tree.rglob('*'):
            require(not link.is_symlink() or link.resolve().is_relative_to(tree), f'external link: {link}')
    a, b = [json.loads((tree / 'package.json').read_text()) for tree in (base, work)]
    print(f'{commit[:12]} {a["version"]} vs worktree {b["version"]}', flush=True)
    return base, work, same_version(a, b)


def same_version(base, work):
    version = base['version']
    require(re.fullmatch(r'\d+\.\d+\.\d+', version) and version == work['version'], 'version mismatch')
    manager = base['packageManager']
    require(manager == work['packageManager'] and re.fullmatch(r'pnpm@\d+\.\d+\.\d+', manager), 'pnpm mismatch')
    return manager.split('@')[1]


def command(cwd, env, *args, check=False):
    with subprocess.Popen(args, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                          text=True, start_new_session=True) as child:
        try:
            output, _ = child.communicate(timeout=1800)
        except (subprocess.TimeoutExpired, KeyboardInterrupt):
            os.killpg(child.pid, signal.SIGKILL)
            raise
    if check and child.returncode:
        raise ValueError(f'{args[0]} {args[1:]} exit {child.returncode}: {output[-800:]}')
    return child.returncode, output


def install(tmp, tree, env, version):
    data = Path(os.environ.get('XDG_DATA_HOME', Path.home() / '.local/share')) / 'pnpm'
    cached = data.glob(f'package-manager-store/*/links/@pnpm/exe/{version}/*/bin/pnpm')
    pnpm = next(cached, 'pnpm')
    _, actual = command(tree, env, pnpm, '--version', check=True)
    require(actual.strip() == version, f'need pnpm {version}, got {actual.strip()}')
    # Keep even pnpm store metadata writes local. Reuse this private cache across both installs.
    store = tmp / 'store'
    major = 'v' + version.split('.')[0]
    if not store.exists():
        shutil.copytree(data / 'store' / major, store / major, symlinks=True)
    command(tree, env, pnpm, 'install', '--offline', '--frozen-lockfile', '--ignore-scripts',
            '--store-dir', store, '--reporter=append-only', check=True)


def typescript(code, output):
    # --listFiles proves tsc actually checked project input even on a clean run.
    diagnostics = []
    inputs = False
    for line in output.splitlines():
        match = re.fullmatch(r'(.+)\(\d+,\d+\): error (TS\d+: .+)', line)
        if match:
            diagnostics.append(f'{match[1]} {match[2]}')
        elif line.startswith('  ') and diagnostics and not inputs:
            diagnostics[-1] += '\n' + line.strip()
        elif re.fullmatch(r'[^\s].*\.(?:[cm]?[jt]sx?|json)', line):
            inputs |= line.startswith(('electron/', 'shared/')) and line.endswith('.ts')
        else:
            raise ValueError(f'unparsed tsc output: {line[:250]}')
    # TypeScript returns 1 (outputs skipped) or 2 (outputs generated) for diagnostics.
    require(inputs and code in ((1, 2) if diagnostics else (0,)), f'incomplete tsc (exit {code})')
    return Counter(diagnostics)


# Infrastructure failures can accompany ordinary assertion failures in the same run.
RUNTIME_ERROR = re.compile(r'panic:|fatal error:|\[build failed\]|\[setup failed\]|test timed out|'
                           r'permission denied|no space left on device|connection refused|'
                           r'Unhandled (?:Error|Exception|Rejection)|tests are still running|worker exited|'
                           r'out of memory|ENOSPC|EACCES|ECONNREFUSED|ETIMEDOUT', re.I)


def go_tests(code, output):
    failures = Counter()
    running, active_tests, failed = set(), set(), set()
    errors = {}
    executed = 0
    for line in output.splitlines():
        # Go announces module copies from the offline file proxy on stderr.
        if re.fullmatch(r'go: downloading \S+ v\S+', line):
            continue
        event = json.loads(line)
        action = event['Action']
        require(action not in ('build-fail', 'build-output') and not event.get('FailedBuild'),
                f'Go build error: {line[:300]}')
        package = event['Package']
        test = event.get('Test', '')
        if action == 'output':
            if RUNTIME_ERROR.search(event['Output']) or re.search(
                    r'listen unix .*: bind: (?:invalid argument|file name too long)', event['Output'], re.I):
                errors[package, test] = event['Output'][:300]
        elif action == 'start':
            require(package and package not in running, f'invalid package: {package}')
            running.add(package)
        elif action == 'run':
            require(package in running and test, f'unexpected Go test: {line[:300]}')
            active_tests.add((package, test))
        elif action in ('pass', 'fail', 'skip'):
            require(package in running, f'unexpected Go result: {line[:300]}')
            if action == 'fail' and (package, test) in errors:
                raise ValueError(errors[package, test])
            if test:
                active_tests.remove((package, test))
                if action != 'skip':
                    executed += 1
                if action == 'fail':
                    failures[f'{package} {test}'] += 1
                    failed.add(package)
            else:
                running.remove(package)
                require((action == 'fail') == (package in failed), f'unexplained Go result: {package}')
        else:
            require(action in ('pause', 'cont', 'bench', 'attr'), f'unknown Go event: {line[:300]}')
    require(executed and not running and not active_tests and code == int(bool(failures)),
            f'incomplete Go tests (exit {code}): {output[-400:]}')
    return failures


def vitest(code, report, log, tree):
    require(not RUNTIME_ERROR.search(log) and not report.get('unhandledErrors'),
            f'Vitest runtime error: {log[-400:]}')
    failures = Counter()
    statuses = Counter()
    failed_files = 0
    for file in report['testResults']:
        name = Path(file['name']).relative_to(tree)
        failed = False
        for test in file['assertionResults']:
            status = test['status']
            require(status in ('passed', 'failed', 'pending', 'skipped', 'todo'), f'unknown status: {status}')
            statuses[status] += 1
            if status == 'failed':
                title = test['fullName']
                require(title and title.strip(), f'unnamed failure in {name}')
                for message in test['failureMessages']:
                    require(not RUNTIME_ERROR.search(message), message[:250])
                failures[f'{name} {title}'] += 1
                failed = True
        require(not file['message'] and file['status'] == ('failed' if failed else 'passed'),
                f'Vitest suite error: {name} {file["message"][:250]}')
        failed_files += failed
    require(statuses['passed'] + statuses['failed'] and report['numTotalTests'] == sum(statuses.values())
            and report['numFailedTests'] == statuses['failed'] and report['numPassedTests'] == statuses['passed']
            and (report['numFailedTestSuites'] >= failed_files if failures else report['numFailedTestSuites'] == 0)
            and report['success'] is (not failures) and code == int(bool(failures)),
            f'incomplete Vitest report (exit {code})')
    return failures


def suites(tree, env):
    go = os.environ.get('ALMA_VERIFY_GO') or shutil.which('go') or next(
        Path('/nix/store').glob('*-go-1.27.3/bin/go'), 'go')
    cache = Path(os.getenv('GOMODCACHE', Path.home() / 'go/pkg/mod'))
    env.update(GOPROXY=(cache / 'cache/download').as_uri(), GOTOOLCHAIN='local', GOVCS='*:off',
               CGO_ENABLED=os.getenv('CGO_ENABLED', '0'), GOMODCACHE=str(tree.parent / 'gomod'),
               GOCACHE=str(tree.parent / 'gocache'))
    results = {}
    with tempfile.TemporaryDirectory(dir=ROOT, prefix='.ah-go-') as scratch:
        # Go 1.27 t.TempDir uses GOTMPDIR before TMPDIR and appends up to ten random digits.
        socket = f'{scratch}/TestDecisionDaemonStopDuringHandshake4294967295/001/peer'
        require(len(os.fsencode(socket)) <= 107,
                'Repository path too long for Go sidecar Unix socket. Use a shorter checkout path.')
        go_env = dict(env, TMPDIR=scratch, GOTMPDIR=scratch)
        for module in ('server-go', 'desktop-native'):
            code, output = command(tree / module, go_env, go, 'test', '-json', '-count=1', '-mod=mod', './...')
            results[module] = go_tests(code, output)
    report = Path(env['HOME']) / 'vitest.json'
    code, log = command(tree, env, 'node_modules/.bin/vitest', 'run', '--silent', '--reporter=default',
                        '--reporter=json', f'--outputFile.json={report}')
    results['vitest'] = vitest(code, json.loads(report.read_text()), log, tree)
    return results


def compare(name, base, work):
    added = work - base
    print(f'{name}: base={sum(base.values())} work={sum(work.values())} '
          f'new={sum(added.values())} removed={sum((base - work).values())}')
    for key, count in sorted(added.items()):
        print(f'  +{count} {key}')
    return bool(added)


def run(tree, version, full):
    tmp = tree.parent
    home = tmp / (tree.name + '-home')
    home.mkdir()
    env = dict(PATH=os.environ['PATH'], HOME=str(home), TMPDIR=str(home), CI='1', NO_COLOR='1',
               GIT_CEILING_DIRECTORIES=str(tmp), GIT_OPTIONAL_LOCKS='0', COREPACK_ENABLE_NETWORK='0',
               npm_config_offline='true', npm_config_manage_package_manager_versions='false')
    install(tmp, tree, env, version)
    code, output = command(tree, env, 'node_modules/.bin/tsc', '--noEmit', '--pretty', 'false', '--listFiles')
    results = {'typecheck': typescript(code, output.replace(str(tree) + '/', ''))}
    if full:
        results.update(suites(tree, env))
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--full', action='store_true', help='also run both Go modules and Vitest in an isolated runner')
    args = parser.parse_args()
    try:
        with tempfile.TemporaryDirectory(dir=HERE, prefix='.compare-') as folder:
            base, work, version = snapshots(Path(folder))
            before = run(base, version, args.full)
            after = run(work, version, args.full)
            return int(any([compare(name, before[name], after[name]) for name in before]))
    except (OSError, ValueError, KeyError, TypeError, AttributeError, tarfile.TarError,
            subprocess.SubprocessError, KeyboardInterrupt) as exc:
        print(f'INCOMPLETE: {exc}', file=sys.stderr)
        return 2


if __name__ == '__main__':
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    signal.signal(signal.SIGHUP, signal.default_int_handler)
    sys.exit(main())
