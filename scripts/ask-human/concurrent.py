#!/usr/bin/env python3
"""Exercise two real ask_human stdio adapters against an isolated instance."""

import argparse
import base64
from contextlib import ExitStack, closing, contextmanager
from datetime import datetime, timezone
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import select
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time


HERE = Path(__file__).resolve().parent
SERVER = HERE.parents[1] / 'server-go'
DISCOVERY = 'ALMA_DECISION_DISCOVERY_FILE'
LOOPBACK = '127.0.0.1'


class Failure(Exception):
    pass


def check(ok, message):
    if not ok:
        raise Failure(message)


def discovery_path(auto):
    raw = os.environ.get(DISCOVERY, '')
    path = Path(raw)
    check(raw and raw == str(path) and path.parent.parent == HERE and
          re.fullmatch(r'\.p5-[a-zA-Z0-9_-]+', path.parent.name) and path.name == 'instance.json',
          f'请显式指定 {DISCOVERY} 为仓库 scripts/ask-human/.p5-<独立名称>/instance.json 的绝对路径')
    if auto:
        check(not os.path.lexists(path.parent), '--auto 需要全新的发现目录，已有路径拒绝使用')
    else:
        read_instance(path)
    return path


def read_instance(path):
    directory = path.parent.lstat()
    check(directory.st_uid == os.geteuid() and directory.st_mode == stat.S_IFDIR | 0o700,
          '发现目录须为本人所有的 0700 目录')
    with open(path, 'rb', opener=lambda name, flags: os.open(name, flags | os.O_NOFOLLOW | os.O_NONBLOCK)) as f:
        info = os.fstat(f.fileno())
        check(info.st_uid == os.geteuid() and info.st_mode == stat.S_IFREG | 0o600 and
              info.st_nlink == 1 and info.st_size <= 4096, '发现文件须为本人所有的 0600 独立普通文件')
        d = json.loads(f.read(4097))
    check(set(d) == {'port', 'pid', 'instance_id', 'ask_token'} and
          type(d['pid']) is int and d['pid'] > 0 and type(d['port']) is int and
          1024 <= d['port'] <= 65535 and d['port'] != 23001 and
          re.fullmatch('ins_[0-9a-f]{24}', d['instance_id']) and
          re.fullmatch('[A-Z2-7]{26}', d['ask_token']), '发现文件无效或端口未隔离')
    return d


@contextmanager
def child(cmd, cwd, env, *, stdio=False, pass_fds=()):
    stream = subprocess.PIPE if stdio else subprocess.DEVNULL
    proc = subprocess.Popen(cmd, cwd=cwd, env=env, stdin=stream, stdout=stream,
                            stderr=subprocess.DEVNULL, pass_fds=pass_fds, start_new_session=True)
    try:
        yield proc
    finally:
        with proc:
            if proc.stdin:
                proc.stdin.close()
            try:
                proc.wait(timeout=2 if stdio else 0)
            except subprocess.TimeoutExpired:
                # Go builds may have compiler children in the same session.
                os.killpg(proc.pid, signal.SIGTERM)
                try:
                    proc.wait(timeout=4)
                except subprocess.TimeoutExpired:
                    os.killpg(proc.pid, signal.SIGKILL)
                    proc.wait()


def build(root, auto):
    commands = ['./cmd/alma-ask-human']
    if auto:
        commands.append('./cmd/alma-server')
    modules = os.getenv('GOMODCACHE') or Path(os.getenv('GOPATH', Path.home() / 'go')) / 'pkg/mod'
    env = dict(PATH=os.environ['PATH'], HOME=str(root), TMPDIR=str(root),
               GOCACHE=str(root / 'cache'), GOMODCACHE=str(modules), GOPROXY='off',
               GOENV='off', GOTOOLCHAIN='local', GOTELEMETRY='off', GOWORK='off')
    print('构建隔离测试进程…', flush=True)
    with child(['go', 'build', '-buildvcs=false', '-mod=readonly', '-o', str(root) + '/', *commands],
               SERVER, env) as proc:
        check(proc.wait(timeout=600) == 0, '构建失败，请检查 Go、C 编译器和本地模块缓存')


def wait_for(probe, message, seconds=8):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = probe()
        if result is not None:
            return result
        time.sleep(0.03)
    raise Failure(message)


class Desktop:
    def __init__(self, instance, token):
        self.instance = instance
        self.token = token

    def headers(self, token):
        return {'Authorization': 'Bearer ' + token,
                'X-Alma-Decision-Instance': self.instance['instance_id']}

    def connection(self):
        return http.client.HTTPConnection(LOOPBACK, self.instance['port'], timeout=3)

    def subscribe(self, stack):
        # The authenticated socket holds the desktop lease. Read state via FIFO snapshots.
        conn = stack.enter_context(closing(self.connection()))
        key = base64.b64encode(os.urandom(16)).decode()
        conn.request('GET', '/ws/decisions', headers={**self.headers(self.token),
                     'Connection': 'Upgrade', 'Upgrade': 'websocket',
                     'Sec-WebSocket-Version': '13', 'Sec-WebSocket-Key': key})
        response = stack.enter_context(conn.getresponse())
        magic = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11'
        accept = base64.b64encode(hashlib.sha1((key + magic).encode()).digest()).decode()
        check(response.status == 101 and response.getheader('Sec-WebSocket-Accept') == accept,
              '桌面 WebSocket 握手失败')

    def call(self, route, body=None, expected=200):
        token = self.instance['ask_token'] if route == 'capabilities' else self.token
        with closing(self.connection()) as conn:
            conn.request('GET' if body is None else 'POST', '/api/decisions/' + route,
                         None if body is None else json.dumps(body),
                         {**self.headers(token), 'Content-Type': 'application/json'})
            with conn.getresponse() as response:
                check(response.status == expected, f'决策接口期望 {expected}，收到 {response.status}')
                if expected == 200:
                    result = json.load(response)
                    check(result['instance_id'] == self.instance['instance_id'], '实例发生变化')
                    return result

    def pending(self, *labels):
        def snapshot():
            items = self.call('pending')['pending']
            if [item['title'] for item in items] == list(labels):
                ids = [item['request_id'] for item in items]
                check(all(ids) and len(set(ids)) == len(items), '队列 ID 为空或重复')
                return ids
        return wait_for(snapshot, '实际队列与预期不符')

    def submit(self, request, label, expected=204):
        self.call(request + '/answer', {'selected_option_ids': [label]}, expected)


def start_server(stack, root, env, path):
    token = secrets.token_hex(32)
    reader, writer = os.pipe()
    lease = stack.enter_context(os.fdopen(writer, 'wb', buffering=0))
    with os.fdopen(reader, 'rb'), socket.socket() as sock:
        sock.bind((LOOPBACK, 0))
        port = sock.getsockname()[1]
        check(23001 not in range(port, port + 101), '请重试以避开宿主端口')
        lease.write(hashlib.sha256(token.encode()).hexdigest().encode() + b'\n')
        server = stack.enter_context(child([root / 'alma-server', 'serve', '--port', str(port),
                                            '--data-dir', root], root,
                                           dict(env, ALMA_DECISION_FD=str(reader), ALMA_PORT=str(port)),
                                           pass_fds=(reader,)))

    def published():
        check(server.poll() is None, '隔离 Go 服务提前退出')
        if path.exists():
            d = read_instance(path)
            check(d['pid'] == server.pid and port <= d['port'] <= port + 100, '发现信息与自建服务不符')
            return d

    def revoke():
        lease.close()
        if path.exists() and server.poll() is None:
            wait_for(lambda: True if not path.exists() else None, '服务未撤销发现文件', 4)

    stack.callback(revoke)
    instance = wait_for(published, '等待发现文件超时', 20)
    desktop = Desktop(instance, token)
    desktop.subscribe(stack)

    def ready():
        capabilities = desktop.call('capabilities')
        check(capabilities['version'] == 1, '决策协议版本错误')
        with closing(desktop.connection()) as conn:
            conn.request('GET', '/api/health')
            with conn.getresponse() as response:
                if response.status == 200 and capabilities['desktop_online']:
                    return True

    wait_for(ready, '等待服务和模拟桌面就绪超时', 20)
    desktop.pending()
    return desktop


class Adapter:
    def __init__(self, stack, root, env):
        self.proc = stack.enter_context(child([root / 'alma-ask-human'], root, env, stdio=True))
        self.buffer = b''
        self.send('initialize', {'protocolVersion': '2025-06-18', 'capabilities': {},
                                 'clientInfo': {'name': 'p5', 'version': '1'}}, 1)
        check('tools' in self.receive(1)['capabilities'], 'MCP 缺少工具能力')
        self.send('notifications/initialized', {})

    def send(self, method, params, number=None):
        message = {'jsonrpc': '2.0', 'method': method, 'params': params}
        if number is not None:
            message['id'] = number
        self.proc.stdin.write(json.dumps(message).encode() + b'\n')
        self.proc.stdin.flush()

    def receive(self, number, seconds=10, cancelled=None):
        deadline = time.monotonic() + seconds
        while True:
            while b'\n' not in self.buffer:
                out = self.proc.stdout
                check(select.select([out], [], [], max(0, deadline - time.monotonic()))[0], 'MCP 等待超时')
                chunk = os.read(out.fileno(), 65536)
                check(chunk, 'MCP 提前断开')
                self.buffer += chunk
            line, self.buffer = self.buffer.split(b'\n', 1)
            msg = json.loads(line)
            check(msg['jsonrpc'] == '2.0', '无效 JSON-RPC')
            if 'id' not in msg and 'method' in msg:
                continue
            if cancelled is not None and msg.get('id') == cancelled:
                check('error' in msg and 'result' not in msg, 'MCP 取消返回了业务结果')
                continue
            check(msg.get('id') == number and 'error' not in msg, 'MCP 返回错误或请求提前结束')
            return msg['result']

    def ask(self, number, label, timeout=120):
        self.started = int(time.time())
        args = {'title': label, 'question': f'P5 请选 {label}', 'timeout_sec': timeout,
                'options': [{'id': label, 'label': label}], 'allow_free_text': False}
        if label == 'expiry':
            args['default_option_id'] = label
        self.send('tools/call', {'name': 'ask_human', 'arguments': args}, number)

    def expect(self, number, status, selected, seconds=10):
        result = self.receive(number, seconds)
        content = result['content']
        data = result['structuredContent']
        check(not result.get('isError') and len(content) == 1 and content[0]['type'] == 'text'
              and json.loads(content[0]['text']) == data, 'MCP 文本 JSON 与结构化结果不一致')
        stamp = data['responded_at']
        check(data == dict(status=status, selected_option_ids=selected, free_text='', responded_at=stamp),
              '状态、选项、文本或字段不符合预期')
        ended = datetime.strptime(stamp, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=timezone.utc)
        check(self.started <= ended.timestamp() <= time.time(), '响应时间超出调用区间')
        return ended

    def ping(self, number, cancelled=None):
        self.send('ping', {}, number)
        self.receive(number, cancelled=cancelled)


def concurrent(a, b, desktop):
    a.ask(2, 'A')
    if desktop:
        first, = desktop.pending('A')
    else:
        input('在隔离桌面确认 A 已入队，保留待答，按回车继续。')
    b.ask(2, 'B')
    if desktop:
        aid, bid = desktop.pending('A', 'B')
        check(aid == first, 'A 已被替换')
        desktop.submit(bid, 'B')
    else:
        input('确认列表依次为 A、B，按回车后只选 B 并提交，等待下一条提示。')
    before = b.expect(2, 'answered', ['B'], 125)
    a.ping(3)
    if desktop:
        desktop.submit(bid, 'B', 409)
        check(desktop.pending('A') == [aid], 'B 返回后 A 未保持等待')
        desktop.submit(aid, 'A')
    else:
        print('B 已返回，确认只剩 A，再选 A 并提交。', flush=True)
    after = a.expect(2, 'answered', ['A'], 125)
    check(before <= after, '响应时间逆序')
    if desktop:
        desktop.pending()
    else:
        input('确认隔离桌面待办已清空后按回车。')
    print('PASS B 先返回，A 仍阻塞，随后 A 返回，双方 JSON 和时间正确', flush=True)


def edge_cases(a, b, desktop):
    started = time.monotonic()
    a.ask(4, 'expiry', 2)
    desktop.pending('expiry')
    a.expect(4, 'timeout', ['expiry'])
    check(time.monotonic() - started >= 2, '请求提前超时')
    desktop.pending()
    print('PASS 超时返回默认建议')

    a.ask(5, 'keep')
    keep, = desktop.pending('keep')
    b.ask(6, 'drop')
    desktop.pending('keep', 'drop')
    b.send('notifications/cancelled', {'requestId': 6})
    check(desktop.pending('keep') == [keep], 'MCP 取消影响其他请求')
    b.ping(7, cancelled=6)
    unknown = secrets.token_urlsafe(18)
    desktop.submit(unknown, 'keep', 404)
    desktop.call(unknown + '/cancel', {}, 404)
    check(desktop.pending('keep') == [keep], '未知 ID 影响其他请求')
    desktop.call(keep + '/cancel', {}, 204)
    a.expect(5, 'cancelled', [])
    desktop.pending()
    print('PASS MCP 单项取消、未知 ID、桌面显式取消')

    a.ask(8, 'EOF')
    desktop.pending('EOF')
    b.ask(8, 'disconnect')
    _, remaining = desktop.pending('EOF', 'disconnect')
    a.proc.stdin.close()
    check(desktop.pending('disconnect') == [remaining], 'EOF 影响另一客户端')
    check(a.proc.wait(timeout=5) == 0, 'EOF 后子进程异常退出')
    b.ping(9)
    b.proc.kill()
    b.proc.wait(timeout=5)
    desktop.pending()
    print('PASS stdin EOF、进程断连、队列清空')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--auto', action='store_true', help='启动隔离服务和模拟桌面')
    args = parser.parse_args()
    path = discovery_path(args.auto)
    os.umask(0o077)
    with ExitStack() as stack:
        root = Path(stack.enter_context(tempfile.TemporaryDirectory(dir=HERE, prefix='.run-')))
        env = dict(HOME=str(root), XDG_CONFIG_HOME=str(root), XDG_CACHE_HOME=str(root),
                   XDG_DATA_HOME=str(root), PATH=str(root), TMPDIR=str(root),
                   ALMA_DATA_DIR=str(root), ALMA_DECISION_DISCOVERY_FILE=str(path))
        build(root, args.auto)
        desktop = None
        if args.auto:
            # Reserve the whole directory exclusively just before the Go publisher starts.
            path.parent.mkdir(mode=0o700)
            stack.callback(path.parent.rmdir)
            desktop = start_server(stack, root, env, path)
        instance = read_instance(path)
        if desktop:
            check(instance == desktop.instance, '自建服务发现文件已变化')
        a = Adapter(stack, root, env)
        b = Adapter(stack, root, env)
        check(read_instance(path) == instance, '实例已切换')
        concurrent(a, b, desktop)
        if desktop:
            edge_cases(a, b, desktop)


if __name__ == '__main__':
    def interrupt(*_):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupt)
    signal.signal(signal.SIGHUP, interrupt)
    try:
        main()
    except Failure as exc:
        sys.exit(str(exc))
    except (KeyboardInterrupt, EOFError):
        sys.exit('测试中止')
    except Exception as exc:
        sys.exit(f'测试失败 ({type(exc).__name__})，已隐藏进程输出和协议内容')
