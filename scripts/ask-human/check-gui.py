"""Isolated X11 integration check, launched only by gui-linux.sh."""
import ctypes as C
import json
import os
from pathlib import Path
import re
import runpy
import subprocess as sp
import time
import urllib.request
import fcntl
import select
import socket
import struct
from contextlib import ExitStack

if os.getenv('ALMA_GUI_ISOLATED') != '1' or not os.getenv('NIX_BUILD_TOP') or os.getenv('DISPLAY') or os.getuid() != 0:
    raise SystemExit('requires a fresh isolated test namespace')
if os.getenv('ALMA_GUI_PRIVATE_LOOPBACK') == '1':
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        ifreq = struct.pack('16sH', b'lo\0', 0)
        flags = struct.unpack('16sH', fcntl.ioctl(s, 0x8913, ifreq))[1]
        fcntl.ioctl(s, 0x8914, struct.pack('16sH', b'lo\0', flags | 1))
root = Path(os.environ['NIX_BUILD_TOP'])
package = Path(os.environ['package'])
bundle = package / 'libexec/alma/alma-server'
client = runpy.run_path(os.environ['client'])
port = '36472'
base = 'http://127.0.0.1:' + port
data = root / 'data'
data.mkdir(mode=0o700)
run = root / 'run'
run.mkdir(mode=0o700)
version = os.environ['ALMA_VERSION']
env = dict(os.environ, HOME=str(root), XDG_RUNTIME_DIR=str(run), DISPLAY=':81',
           ALMA_DATA_DIR=str(data), ALMA_PORT=port, ALMA_DAEMON_NO_KEYCHAIN='1',
           ALMA_NATIVE_BUNDLE='1', ALMA_APP_PATH=str(bundle),
           ALMA_RESOURCES_PATH=str(bundle/'resources'), ALMA_NODE_BIN=str(bundle/'runtime/alma-server'),
           ALMA_NODE_SERVER=str(bundle/'lib/server.mjs'))
record = data / 'decisions/instance.json'


def wait(label, check, timeout=14):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            result = check()
            if result:
                print('PASS', label, flush=True)
                return result
        except (OSError, ValueError, sp.CalledProcessError):
            pass
        if any(p.poll() not in (None, -9) for p in children.values()):
            break
        time.sleep(.12)
    raise RuntimeError(label)


def query(path, headers=None):
    request = urllib.request.Request(base + path, headers=headers or {})
    with urllib.request.urlopen(request, timeout=1) as res:
        return json.load(res)


def online():
    d = json.loads(record.read_text())
    assert d['daemon'] and d['pid'] == daemon.pid and d['port'] == int(port)
    info = query('/api/decisions/capabilities', {'Authorization': 'Bearer ' + d['ask_token'],
                 'X-Alma-Decision-Instance': d['instance_id']})
    return info['desktop_online'] and info['instance_id'] == d['instance_id'] and d['instance_id']


def windows():
    return sp.check_output(['xwininfo', '-root', '-tree'], env=env, stderr=sp.DEVNULL, text=True)


def panel():
    for wid in re.findall(r'(0x[0-9a-f]+) "Quick Chat"', windows()):
        info = sp.check_output(['xwininfo', '-id', wid], env=env, text=True)
        if 'IsViewable' in info:
            return int(wid, 16)


def start(name, args):
    log = stack.enter_context((root / (name+'.log')).open('wb'))
    proc = sp.Popen(args, env=env, stdout=log, stderr=sp.STDOUT)
    def close():
        if proc.poll() is None:
            proc.kill()
        proc.wait()
    stack.callback(close)
    children[name] = proc
    return proc


children = {}
if os.getenv('ALMA_GUI_MODE', '').startswith('wayland'):
    from check_wayland import exercise
    with ExitStack() as stack:
        env.pop('DISPLAY')
        env.update(GDK_BACKEND='wayland', XDG_SESSION_TYPE='wayland', WLR_BACKENDS='headless',
                   WLR_RENDERER='pixman', LIBGL_ALWAYS_SOFTWARE='1')
        daemon = start('daemon', [bundle/'go/alma-server','serve','--daemon','--port',port,'--data-dir',data])
        wait('daemon health', lambda: query('/api/health').get('daemon'))
        exercise(env, start, wait, online, package, lambda: client['Adapter'](stack, bundle/'go', env), record)
    raise SystemExit(0)

a = b = None
with ExitStack() as stack:
    try:
        start('display', ['Xvfb', ':81', '-screen', '0', '1280x800x24', '-nolisten', 'tcp', '-ac'])
        wait('isolated display', windows)
        x = C.CDLL(os.environ['X11'])
        xt = C.CDLL(os.environ['Xtst'])
        x.XOpenDisplay.restype = C.c_void_p
        display = C.c_void_p(x.XOpenDisplay(b':81'))
        assert display.value
        x.XDefaultRootWindow.restype = C.c_ulong
        root_window = x.XDefaultRootWindow(display)
        x.XCreateSimpleWindow.argtypes = [C.c_void_p, C.c_ulong, C.c_int, C.c_int, C.c_uint, C.c_uint, C.c_uint, C.c_ulong, C.c_ulong]
        x.XCreateSimpleWindow.restype = C.c_ulong
        other = x.XCreateSimpleWindow(display, root_window, 0, 0, 64, 64, 0, 0, 0)
        x.XMapWindow(display, other)
        x.XFlush(display)
        time.sleep(.25)
        def key(code, down=True, up=True):
            kc = x.XKeysymToKeycode(display, code)
            assert kc
            for state in ([1] if down else []) + ([0] if up else []):
                xt.XTestFakeKeyEvent(display, kc, state, 0)
                x.XSync(display, 0)
                time.sleep(.09)
        def focus(wid):
            x.XSetInputFocus(display, wid, 1, 0)
            x.XSync(display, 0)
            time.sleep(.35)
        daemon = start('daemon', [bundle/'go/alma-server','serve','--daemon','--port',port,'--data-dir',data])
        wait('daemon health', lambda: query('/api/health').get('daemon'))
        gui = start('desktop', [package/'bin/alma-desktop'])
        first = wait('desktop authenticated', online, 25)
        focus(other)  # foreground application is not Alma
        a, b = [client['Adapter'](stack, bundle/'go', env) for _ in range(2)]
        a.ask(2, 'A', 40)
        wid = wait('decision window', panel)
        focus(wid)
        b.ask(2, 'B', 40)
        time.sleep(.8)
        assert panel() == wid
        key(0xffe3, up=False)
        key(0xff53)
        key(0xffe3, down=False)
        key(ord('1'))
        key(0xff0d)
        b.expect(2, 'answered', ['B'], 5)
        a.send('ping', {}, 3)
        a.receive(3)
        print('PASS B answered first, A pending', flush=True)
        key(ord('1'))
        key(0xff0d)
        a.expect(2, 'answered', ['A'], 5)
        wait('queue hidden', lambda: not panel())
        focus(other)
        c = client['Adapter'](stack, bundle / 'go', env)
        a.send(
            'tools/call',
            {
                'name': 'ask_human',
                'arguments': {
                    'title': 'Draft',
                    'question': 'Type',
                    'allow_free_text': True,
                    'timeout_sec': 45,
                },
            },
            5,
        )
        wid = wait('free text panel', panel)
        focus(wid)
        for ch in 'abc123':
            key(ord(ch))

        def width():
            info = sp.check_output(['xwininfo', '-id', hex(wid)], env=env, text=True)
            return re.search(r'Width: (\d+)', info)[1]

        original = width()
        for caller, label in [(b, 'Second'), (c, 'Third')]:
            caller.ask(5, label, 45)
            time.sleep(0.7)
            current = C.c_ulong()
            x.XGetInputFocus(display, C.byref(current), C.byref(C.c_int()))
            assert current.value == wid and panel() == wid and original == width()
        print('PASS three callers, same focused panel and width', flush=True)

        def ctrl(code):
            key(0xFFE3, up=False)
            key(code)
            key(0xFFE3, down=False)

        key(0xFF09)
        ctrl(0xFF53)
        ctrl(ord('l'))
        time.sleep(0.3)
        ctrl(ord('l'))
        time.sleep(0.3)
        assert panel() == wid
        key(ord('1'))
        key(0xFF0D, up=False)
        time.sleep(1.3)
        key(0xFF0D, down=False)
        b.expect(5, 'answered', ['Second'], 5)
        # A valid draft must stay pending through B's auto-repeat and release.
        assert (
            not a.buffer and not select.select([a.proc.stdout], [], [], 0.5)[0]
        ), 'held Enter submitted the draft'
        print('PASS no held Enter bleed', flush=True)
        key(0xFF0D)
        response = a.receive(5, 4)
        d = response['structuredContent']
        assert (
            d == json.loads(response['content'][0]['text'])
            and d['status'] == 'answered'
            and d['free_text'] == 'abc123'
        ), d
        print('PASS initial text focus, digits and draft restored', flush=True)
        key(ord('1'))
        key(0xFF0D)
        c.expect(5, 'answered', ['Third'], 5)
        wait('cleared three requests',lambda:not panel())
        gui.kill()
        gui.wait()
        wait('desktop exit revoked lease', lambda: not record.exists())
        gui = start('reopened', [package/'bin/alma-desktop'])
        second = wait('reopened desktop authenticated', online, 25)
        assert second != first
        Path(os.environ['out']).write_text('PASS X11 daemon, reverse answers, desktop exit and new instance\n')
    except Exception:
        try:
            print('window tree', windows()[:1600], flush=True)
        except Exception:
            pass
        print('adapter state', [(x.proc.poll(), len(x.buffer)) for x in (a, b) if x is not None], flush=True)
        print('process exit codes', {n: p.poll() for n,p in children.items()})
        for name in children:
            text = (root/(name+'.log')).read_text(errors='replace')
            if name == 'desktop':
                print([line[:160] for line in text.splitlines() if not re.search('auth|secret|token|key|pass|bearer|cookie',line,re.I)][:8])
            print(name, 'diagnostics', [m for m in ('panic:', 'fatal error', 'attaching to background daemon', 'stale', 'unverified', 'permission denied', 'not found', 'cannot open', 'XKB', 'display', 'unavailable', 'failed', 'error while loading') if m in text])
        raise
